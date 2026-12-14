// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// credentialLifetime is how long issued credentials say they last; the SDKs
// refresh before Expiration, as they do against EKS.
const credentialLifetime = 6 * time.Hour

// Agent answers the EKS Pod Identity credentials API.
type Agent struct {
	Log        *log.Logger
	CS         kubernetes.Interface
	ConfigPath string
}

// Credentials is the response body the SDKs parse.
type Credentials struct {
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
	Token           string `json:"Token"`
	AccountID       string `json:"AccountId,omitempty"`
	Expiration      string `json:"Expiration"`
}

// ServeHTTP handles GET /v1/credentials with the pod's projected token as
// the Authorization header.
func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/credentials" {
		http.NotFound(w, r)
		return
	}
	token := strings.TrimSpace(r.Header.Get("Authorization"))
	if token == "" {
		writeError(w, http.StatusBadRequest, "InvalidTokenException", "no Authorization header")
		return
	}
	ns, sa, err := a.review(r.Context(), token)
	if err != nil {
		a.Log.Printf("token refused: %v", err)
		writeError(w, http.StatusForbidden, "AccessDeniedException", err.Error())
		return
	}
	cfg, err := LoadConfig(a.ConfigPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerException", err.Error())
		return
	}
	as, ok := cfg.Find(ns, sa)
	if !ok {
		writeError(w, http.StatusBadRequest, "ResourceNotFoundException",
			"no pod identity association for "+ns+"/"+sa)
		return
	}
	a.Log.Printf("credentials for %s/%s: %s", ns, sa, as.RoleARN)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(a.Log, w, Credentials{
		AccessKeyID:     as.AccessKeyID,
		SecretAccessKey: as.SecretAccessKey,
		Token:           sessionToken(),
		AccountID:       accountID(as.RoleARN),
		Expiration:      time.Now().Add(credentialLifetime).UTC().Format(time.RFC3339),
	})
}

// review validates the token for EKS Pod Identity's audience and returns
// the service account it was issued to.
func (a *Agent) review(ctx context.Context, token string) (string, string, error) {
	tr, err := a.CS.AuthenticationV1().TokenReviews().Create(ctx, &authnv1.TokenReview{
		Spec: authnv1.TokenReviewSpec{Token: token, Audiences: []string{Audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", "", err
	}
	if !tr.Status.Authenticated {
		return "", "", tokenError("token not authenticated: " + tr.Status.Error)
	}
	parts := strings.Split(tr.Status.User.Username, ":")
	if len(parts) != 4 || parts[0] != "system" || parts[1] != "serviceaccount" {
		return "", "", tokenError("not a service account: " + tr.Status.User.Username)
	}
	return parts[2], parts[3], nil
}

// tokenError is a token the agent refuses.
type tokenError string

func (e tokenError) Error() string { return string(e) }

func writeError(w http.ResponseWriter, code int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	writeJSON(nil, w, map[string]string{"code": kind, "message": msg})
}

// writeJSON writes v; a client that went away is logged, not answered.
func writeJSON(logger *log.Logger, w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil && logger != nil {
		logger.Printf("writing the response: %v", err)
	}
}

// sessionToken is a fresh opaque session token: the S3 stand-in accepts any,
// and clients that send it exercise the same path as with STS credentials.
func sessionToken() string {
	b := make([]byte, 48)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// accountID is the account in a role ARN (arn:aws:iam::<account>:role/x).
func accountID(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) >= 5 {
		return parts[4]
	}
	return ""
}
