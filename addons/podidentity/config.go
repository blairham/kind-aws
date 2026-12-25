// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package podidentity stands in for EKS Pod Identity: a mutating webhook
// that gives pods running as an associated service account the same
// environment and token EKS gives them, and an agent on every node, at EKS's
// link-local address, that exchanges that token for the role's credentials.
//
// It is public only because kind-aws's own CLI and image use it: it is not
// the add-on bundle's API, and may change in any release.
package podidentity

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/kind-aws/addons/config"
)

// The EKS Pod Identity contract, as the AWS SDKs read it.
//
// The agent answers pods on AgentPort, not EKS's port 80: a host port 80 on
// the node (k3s's Traefik through its ServiceLB, an ingress controller on
// kind) is published by a NAT rule that takes port 80 on every local
// address, the agent's included, so a pod's request would reach that
// instead. The SDKs restrict the URI's host, not its port. LegacyAgentPort
// still answers pods admitted before the move.
const (
	AgentAddress    = "169.254.170.23"
	AgentPort       = 2703
	LegacyAgentPort = 80
	// CredentialsURI is http://AgentAddress:AgentPort/v1/credentials
	// (TestCredentialsURIIsTheAgents).
	CredentialsURI = "http://169.254.170.23:2703/v1/credentials"
	Audience       = "pods.eks.amazonaws.com"
	TokenDir       = "/var/run/secrets/pods.eks.amazonaws.com/serviceaccount"
	TokenFile      = "eks-pod-identity-token"
	TokenVolume    = "eks-pod-identity-token"
)

// Config is what the webhook and the agent share: the associations, the key
// their sessions are signed with, and the S3 endpoint. It is kept in a Secret, which both
// read per request (SecretConfig).
type Config struct {
	Region string `json:"region"`
	// ClusterName is the cluster's name, which every pod's role session
	// carries (eks-<cluster>-<pod>-<uuid>).
	ClusterName string `json:"clusterName,omitempty"`
	// SessionKey signs the per-pod session tokens the agent issues, and is
	// what every verifier checks them with (session.go). Base64; kept across
	// installs.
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
	// also in Associations, with its id, like a declared one.
	Runtime []config.Association `json:"runtime,omitempty"`
}

// Keys are an S3 identity's access key pair.
type Keys struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

// Association is one service account's role. It has no keys: every pod gets
// its own credentials (Config.Session), and a config an older kind-aws wrote
// loses its associations' static ones the next time it is (kind-aws#65).
type Association struct {
	// ID is the association's id, as EKS gives one (a-...): kept across
	// installs for as long as the association exists.
	ID             string `json:"associationId,omitempty"`
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"serviceAccount"`
	RoleARN        string `json:"roleArn"`
	// Runtime is set for an association made with kind-aws pod-identity
	// create rather than declared in kind-aws.yml.
	Runtime bool `json:"runtime,omitempty"`
	// S3Endpoint, when set, is given to its pods in place of Config.S3Endpoint.
	S3Endpoint string `json:"s3Endpoint,omitempty"`
	// STSEndpoint, when set, is given to its pods in place of Config.STSEndpoint.
	STSEndpoint string `json:"stsEndpoint,omitempty"`
	// S3 is what the role may do in the S3 stand-in, which each session
	// carries as its session policy (SessionPolicy).
	S3 *config.S3Access `json:"s3,omitempty"`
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

// ConfigKey is the config's key in its Secret.
const ConfigKey = "config.json"

// ConfigSource returns the config as it is now.
type ConfigSource func(context.Context) (*Config, error)

// SecretConfig reads the config from its Secret through the API server on
// every call. The webhook and the agent call it per request, so an
// association change is theirs the moment the Secret is written: no restart,
// no kubelet volume sync to wait for, and so nothing for a change to wait on
// before a pod created after it is matched (kind-aws#61, #64).
func SecretConfig(cs kubernetes.Interface, namespace, name string) ConfigSource {
	return func(ctx context.Context) (*Config, error) {
		s, err := cs.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return parseConfig(namespace+"/"+name, s.Data[ConfigKey])
	}
}

// FileConfig reads the config from a file on every call.
func FileConfig(path string) ConfigSource {
	return func(context.Context) (*Config, error) {
		b, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			return nil, err
		}
		return parseConfig(path, b)
	}
}

func parseConfig(from string, b []byte) (*Config, error) {
	if len(b) == 0 {
		return nil, fmt.Errorf("%s: no %s", from, ConfigKey)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", from, err)
	}
	return &c, nil
}
