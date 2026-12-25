// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kindstack-io/kind-aws/addons/config"
)

// Per-pod credentials, as EKS's AssumeRoleForPodIdentity issues them: each
// pod the agent TokenReviews gets its own temporary key, secret and session
// token, an expiration, and the role session eks-<cluster>-<pod>-<uuid>.
//
// Nothing is registered anywhere. The session token is SeaweedFS's stateless
// STS session (weed/iam/sts, 4.57): an HS256 JWT signed with the cluster's
// session key, from whose session id the access key and secret are derived.
// So every verifier given the key checks a credential on its own, from its
// first request: the S3 stand-in (SeaweedFS's own STS verification, with
// -s3.iam.config) and localiam (the STS stand-in and RDS IAM, with
// -session-key-file). No verifier can be asked before it has learned a key,
// and a restarted one has forgotten nothing.
//
//	access key  "ASIA" + hex(sha256("access-key:" + sid))[:16]
//	secret      base64(HMAC-SHA256(key, "secret-key:" + sid))
//
// The secret is never in the token. These formulas are SeaweedFS's, measured
// against its 4.57 image on kind-aws#63, and localiam pins the same against a
// session SeaweedFS minted.

// SessionIssuer is the iss every session token names, and the issuer the
// verifiers are configured with.
const SessionIssuer = "kind-aws"

// sessionKeyBytes is the session key's length: SeaweedFS and localiam
// refuse a shorter one.
const sessionKeyBytes = 32

// NewSessionKey is a fresh session key, base64 as SeaweedFS's IAM config and
// localiam's -session-key-file hold it.
func NewSessionKey() string {
	b := make([]byte, sessionKeyBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.StdEncoding.EncodeToString(b)
}

// BasePolicy is the one policy in SeaweedFS's IAM config, which every session
// names in its pol claim: every S3 action on every bucket. What a session may
// actually do is its session policy (spol), the association's grants, which
// SeaweedFS requires to allow as well, as STS does with a session policy
// passed to AssumeRole. Nothing per association is configured in SeaweedFS, so
// creating or deleting one changes nothing there (kind-aws#61). Every session
// carries a session policy: one without would be granted all of BasePolicy.
const BasePolicy = "kind-aws-pod-identity"

// SessionPolicy is the IAM policy document a session of an association with
// these S3 grants carries: read lets it get and list, write also put and
// delete, each on the buckets named. No grants is an explicit deny.
func SessionPolicy(grants *config.S3Access) (string, error) {
	var stmts []policyStatement
	if grants != nil {
		if read := slices.Concat(grants.Read, grants.Write); len(read) > 0 {
			stmts = append(stmts, policyStatement{
				Effect: "Allow", Action: []string{"s3:GetObject*", "s3:ListBucket*"}, Resource: bucketARNs(read, true),
			})
		}
		if len(grants.Write) > 0 {
			stmts = append(stmts, policyStatement{
				Effect:   "Allow",
				Action:   []string{"s3:PutObject*", "s3:DeleteObject*", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"},
				Resource: bucketARNs(grants.Write, false),
			})
		}
	}
	if len(stmts) == 0 {
		stmts = []policyStatement{{Effect: "Deny", Action: []string{"s3:*"}, Resource: []string{"*"}}}
	}
	b, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": stmts})
	return string(b), err
}

// policyStatement is one statement of an IAM policy document.
type policyStatement struct {
	Effect   string   `json:"Effect"`
	Action   []string `json:"Action"`
	Resource []string `json:"Resource"`
}

// bucketARNs are the buckets' object ARNs, and the buckets' own when
// withBuckets (listing is a bucket action).
func bucketARNs(buckets []string, withBuckets bool) []string {
	var out []string
	for _, b := range slices.Compact(slices.Sorted(slices.Values(buckets))) {
		if withBuckets {
			out = append(out, "arn:aws:s3:::"+b)
		}
		out = append(out, "arn:aws:s3:::"+b+"/*")
	}
	return out
}

// maxSessionName is STS's limit on a role session name.
const maxSessionName = 64

// SessionName is a pod's role session, eks-<cluster>-<pod>-<uuid> as
// AssumeRoleForPodIdentity names it. Over STS's 64 characters the cluster and
// pod part is cut, never eks- or the UUID, which is what makes it unique.
func SessionName(cluster, pod, uuid string) string {
	mid := cluster + "-" + pod
	if room := maxSessionName - len("eks-") - len("-") - len(uuid); len(mid) > room {
		mid = mid[:max(room, 0)]
	}
	return "eks-" + mid + "-" + uuid
}

// sessionCredentials are the access key and secret a session id stands for
// under key.
func sessionCredentials(key []byte, sid string) (accessKeyID, secret string) {
	sum := sha256.Sum256([]byte("access-key:" + sid))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("secret-key:" + sid))
	return "ASIA" + hex.EncodeToString(sum[:8]), base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// sessionClaims are the token's claims: SeaweedFS's (role, principal, pol and
// spol are what it authorizes with), plus svc, localiam's service for the
// association (its RDS spec's name).
type sessionClaims struct {
	Issuer      string   `json:"iss"`
	Subject     string   `json:"sub"`
	ID          string   `json:"jti"`
	SessionID   string   `json:"sid"`
	SessionName string   `json:"snam"`
	Type        string   `json:"typ"`
	Role        string   `json:"role"`
	Assumed     string   `json:"assumed"`
	Principal   string   `json:"principal"`
	IDP         string   `json:"idp"`
	Service     string   `json:"svc"`
	Policies    []string `json:"pol"`
	// SessionPolicy is the association's S3 grants (SessionPolicy).
	SessionPolicy string `json:"spol"`
	IssuedAt      int64  `json:"iat"`
	Expires       int64  `json:"exp"`
}

// Session mints a pod's credentials for an association, valid for lifetime.
func (c *Config) Session(a *Association, pod string, now time.Time, lifetime time.Duration) (Credentials, error) {
	key, err := base64.StdEncoding.DecodeString(c.SessionKey)
	if err != nil || len(key) < sessionKeyBytes {
		return Credentials{}, errors.New("the pod identity config has no usable session key")
	}
	id := make([]byte, 16)
	if _, rerr := rand.Read(id); rerr != nil {
		return Credentials{}, rerr
	}
	sid := hex.EncodeToString(id)
	name := SessionName(c.ClusterName, pod, uuid(id))
	assumed := assumedRoleARN(a.RoleARN, name)
	exp := now.Add(lifetime)
	spol, err := SessionPolicy(a.S3)
	if err != nil {
		return Credentials{}, err
	}
	token, err := signSession(key, sessionClaims{
		Issuer: SessionIssuer, Subject: sid, ID: sid, SessionID: sid, SessionName: name, Type: "session",
		Role: a.RoleARN, Assumed: assumed, Principal: assumed, IDP: SessionIssuer,
		Service: a.Namespace + "." + a.ServiceAccount, Policies: []string{BasePolicy},
		SessionPolicy: spol,
		IssuedAt:      now.Unix(), Expires: exp.Unix(),
	})
	if err != nil {
		return Credentials{}, err
	}
	ak, secret := sessionCredentials(key, sid)
	return Credentials{
		AccessKeyID: ak, SecretAccessKey: secret, Token: token,
		AccountID: accountID(a.RoleARN), Expiration: exp.UTC().Format(time.RFC3339),
	}, nil
}

// signSession is claims as an HS256 JWT.
func signSession(key []byte, claims sessionClaims) (string, error) {
	c, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc.EncodeToString(c)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signing))
	return signing + "." + enc.EncodeToString(mac.Sum(nil)), nil
}

// uuid formats 16 bytes as a version 4 UUID's text, as the session names it.
func uuid(b []byte) string {
	u := make([]byte, 16)
	copy(u, b)
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// assumedRoleARN is the session's ARN, as STS writes it: the role's path is
// dropped (arn:aws:iam::1:role/team/app -> arn:aws:sts::1:assumed-role/app/s).
func assumedRoleARN(roleARN, session string) string {
	parts := strings.SplitN(roleARN, ":", 6)
	if len(parts) != 6 {
		return roleARN
	}
	name := parts[5][strings.LastIndex(parts[5], "/")+1:]
	return fmt.Sprintf("arn:%s:sts::%s:assumed-role/%s/%s", parts[1], parts[4], name, session)
}
