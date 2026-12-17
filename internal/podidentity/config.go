// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package podidentity stands in for EKS Pod Identity: a mutating webhook
// that gives pods running as an associated service account the same
// environment and token EKS gives them, and an agent on every node, at EKS's
// link-local address, that exchanges that token for the role's credentials.
package podidentity

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"

	"github.com/blairham/kind-aws/internal/config"
)

// The EKS Pod Identity contract, as the AWS SDKs read it.
const (
	AgentAddress   = "169.254.170.23"
	CredentialsURI = "http://" + AgentAddress + "/v1/credentials"
	Audience       = "pods.eks.amazonaws.com"
	TokenDir       = "/var/run/secrets/pods.eks.amazonaws.com/serviceaccount"
	TokenFile      = "eks-pod-identity-token"
	TokenVolume    = "eks-pod-identity-token"
)

// Config is what the webhook and the agent share: the associations with
// their credentials, and the S3 endpoint. It is mounted from a Secret.
type Config struct {
	Region string `json:"region"`
	// ClusterName is the cluster's name, which every pod's role session
	// carries (eks-<cluster>-<pod>-<uuid>).
	ClusterName string `json:"clusterName,omitempty"`
	// SessionKey signs the per-pod session tokens the agent issues, and is
	// what every verifier checks them with (session.go). Base64; kept across
	// installs like the keys.
	SessionKey string `json:"sessionKey,omitempty"`
	S3Endpoint string `json:"s3Endpoint,omitempty"`
	// STSEndpoint is the STS stand-in's URL, which the webhook gives pods as
	// AWS_ENDPOINT_URL_STS.
	STSEndpoint  string        `json:"stsEndpoint,omitempty"`
	Admin        *Keys         `json:"admin,omitempty"`
	Buckets      []string      `json:"buckets,omitempty"`
	Associations []Association `json:"associations"`
	// Runtime are the associations made with kind-aws pod-identity create,
	// as declared (their grants); kind-aws.yml's are in the file. Each is
	// also in Associations, with its keys and id, like a declared one.
	Runtime []config.Association `json:"runtime,omitempty"`
}

// Keys are an S3 identity's access key pair.
type Keys struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

// Association is one service account's role and the keys it is given.
type Association struct {
	Keys
	// ID is the association's id, as EKS gives one (a-...): kept across
	// installs for as long as the association exists.
	ID             string `json:"associationId,omitempty"`
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"serviceAccount"`
	RoleARN        string `json:"roleArn"`
	// Runtime is set for an association made with kind-aws pod-identity
	// create rather than declared in kind-aws.yml.
	Runtime bool `json:"runtime,omitempty"`
}

// idAlphabet and idLength are EKS's association ids: a- and 17 lowercase
// letters and digits (a-abcdefghijk012345).
const (
	idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	idLength   = 17
)

// NewAssociationID is a fresh association id, shaped as EKS's are.
func NewAssociationID() string {
	b := make([]byte, idLength)
	n := big.NewInt(int64(len(idAlphabet)))
	for i := range b {
		k, err := rand.Int(rand.Reader, n)
		if err != nil {
			panic(err) // crypto/rand never fails on supported platforms
		}
		b[i] = idAlphabet[k.Int64()]
	}
	return "a-" + string(b)
}

// FindID returns the association with an id.
func (c *Config) FindID(id string) (*Association, bool) {
	for i := range c.Associations {
		if c.Associations[i].ID == id {
			return &c.Associations[i], true
		}
	}
	return nil, false
}

// Find returns the association for a service account.
func (c *Config) Find(namespace, serviceAccount string) (*Association, bool) {
	for i := range c.Associations {
		a := &c.Associations[i]
		if a.Namespace == namespace && a.ServiceAccount == serviceAccount {
			return a, true
		}
	}
	return nil, false
}

// LoadConfig reads the mounted config. It is read per request, so an
// install's changes apply without a restart once the kubelet syncs the mount.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}
