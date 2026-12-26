// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultAPIPort is the AWS API gateway's port on this machine: LocalStack's
// edge port, so an AWS_ENDPOINT_URL written for it keeps working.
const DefaultAPIPort = 4566

// DefaultAccountID is the account the gateway answers as when api.accountId
// is not set: LocalStack's, and the one AWS's own examples use.
const DefaultAccountID = "000000000000"

// API is the AWS API gateway (api:): one endpoint, published on this
// machine, that answers the AWS APIs of the stand-ins (aws --endpoint-url,
// AWS_ENDPOINT_URL). Without the section there is no gateway.
type API struct {
	// AccountID (accountId:) is the 12-digit account the gateway's ARNs name;
	// default DefaultAccountID.
	AccountID string `json:"accountId,omitempty"`
	// Port (port:) is the port it is published on; default DefaultAPIPort.
	Port int32 `json:"port,omitempty"`
}

var accountID = regexp.MustCompile(`^\d{12}$`)

func (a *API) defaults() {
	if a.Port == 0 {
		a.Port = DefaultAPIPort
	}
	if a.AccountID == "" {
		a.AccountID = DefaultAccountID
	}
}

// validateAPI checks the api: section: a port, not one another stand-in
// publishes, and a 12-digit account.
func (f *File) validateAPI() []error {
	a := f.API
	if a == nil {
		return nil
	}
	var errs []error
	if a.Port < 1 || a.Port > 65535 {
		errs = append(errs, fmt.Errorf("api.port: %d is not a port", a.Port))
	}
	if f.S3 != nil && f.S3.Port == a.Port {
		errs = append(errs, fmt.Errorf("api.port: %d is s3.port too", a.Port))
	}
	if f.ECR != nil && f.ECR.Port == a.Port {
		errs = append(errs, fmt.Errorf("api.port: %d is ecr.port too", a.Port))
	}
	if !accountID.MatchString(a.AccountID) {
		errs = append(errs, fmt.Errorf("api.accountId: %q must be 12 digits", a.AccountID))
	}
	return errs
}

// AccountID is the account the cluster's AWS resources are in: api.accountId,
// else DefaultAccountID.
func (f *File) AccountID() string {
	if f.API != nil && f.API.AccountID != "" {
		return f.API.AccountID
	}
	return DefaultAccountID
}

// Partition is the AWS partition a region is in, the second field of its
// ARNs.
func Partition(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	case strings.HasPrefix(region, "us-iso-"):
		return "aws-iso"
	case strings.HasPrefix(region, "us-isob-"):
		return "aws-iso-b"
	}
	return "aws"
}
