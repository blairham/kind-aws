// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package podidentity

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DefaultCredentialLifetime is how long a pod's credentials last, as EKS
// Pod Identity's do; the SDKs refresh them through the agent before their
// Expiration, as they do against EKS.
const DefaultCredentialLifetime = 6 * time.Hour

// podNameExtra is the TokenReview extra a bound service account token
// carries its pod's name in.
const podNameExtra = "authentication.kubernetes.io/pod-name"

// Agent answers the EKS Pod Identity credentials API.
type Agent struct {
	Log        *log.Logger
	CS         kubernetes.Interface
	ConfigPath string
	// Lifetime is how long issued credentials last: DefaultCredentialLifetime
	// when zero.
	Lifetime time.Duration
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
	ns, sa, pod, err := a.review(r.Context(), token)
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
	lifetime := a.Lifetime
	if lifetime <= 0 {
		lifetime = DefaultCredentialLifetime
	}
	creds, err := cfg.Session(as, pod, time.Now(), lifetime)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerException", err.Error())
		return
	}
	a.Log.Printf("credentials for %s/%s pod %s: %s (%s, until %s)", ns, sa, pod, as.RoleARN, creds.AccessKeyID,
		creds.Expiration)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(a.Log, w, creds)
}

// review validates the token for EKS Pod Identity's audience and returns
// the service account it was issued to, and its pod: the service account's
// name when the token is not bound to a pod.
func (a *Agent) review(ctx context.Context, token string) (ns, sa, pod string, err error) {
	tr, err := a.CS.AuthenticationV1().TokenReviews().Create(ctx, &authnv1.TokenReview{
		Spec: authnv1.TokenReviewSpec{Token: token, Audiences: []string{Audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", "", "", err
	}
	if !tr.Status.Authenticated {
		return "", "", "", tokenError("token not authenticated: " + tr.Status.Error)
	}
	parts := strings.Split(tr.Status.User.Username, ":")
	if len(parts) != 4 || parts[0] != "system" || parts[1] != "serviceaccount" {
		return "", "", "", tokenError("not a service account: " + tr.Status.User.Username)
	}
	pod = parts[3]
	if names := tr.Status.User.Extra[podNameExtra]; len(names) == 1 && names[0] != "" {
		pod = names[0]
	}
	return parts[2], parts[3], pod, nil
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

// accountID is the account in a role ARN (arn:aws:iam::<account>:role/x).
func accountID(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) >= 5 {
		return parts[4]
	}
	return ""
}
