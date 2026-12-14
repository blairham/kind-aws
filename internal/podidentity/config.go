// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package podidentity stands in for EKS Pod Identity: a mutating webhook
// that gives pods running as an associated service account the same
// environment and token EKS gives them, and an agent on every node, at EKS's
// link-local address, that exchanges that token for the role's credentials.
package podidentity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	Region       string        `json:"region"`
	S3Endpoint   string        `json:"s3Endpoint,omitempty"`
	Admin        *Keys         `json:"admin,omitempty"`
	Buckets      []string      `json:"buckets,omitempty"`
	Associations []Association `json:"associations"`
}

// Keys are an S3 identity's access key pair.
type Keys struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

// Association is one service account's role and the keys it is given.
type Association struct {
	Keys
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"serviceAccount"`
	RoleARN        string `json:"roleArn"`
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
