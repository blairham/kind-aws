// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Exit codes. They are part of the CLI's interface: scripts and the tools
// that drive kind-aws read them, so a code's meaning never changes and a new
// kind of failure gets a new code.
const (
	// ExitOK: the command did what it was asked.
	ExitOK = 0
	// ExitError: the command failed, for any reason below that has no code
	// of its own.
	ExitError = 1
	// ExitUsage: the command line is wrong (an unknown command or option, a
	// missing argument, options that do not go together). Nothing was done.
	ExitUsage = 2
	// ExitConfig: kind-aws.yml is missing or invalid. Nothing was done.
	ExitConfig = 3
	// ExitNotFound: the cluster the command works on does not exist.
	ExitNotFound = 4
	// ExitUnhealthy: a check ran and found a problem (status: a port does
	// not reach the cluster; services status: a stand-in is not ready).
	ExitUnhealthy = 5
)

// Error kinds, as -json reports them beside the code.
const (
	kindError     = "error"
	kindUsage     = "usage"
	kindConfig    = "config"
	kindNotFound  = "not_found"
	kindUnhealthy = "unhealthy"
)

// exitError gives an error its exit code.
type exitError struct {
	err  error
	kind string
	code int
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func usageError(err error) error  { return &exitError{err: err, kind: kindUsage, code: ExitUsage} }
func configError(err error) error { return &exitError{err: err, kind: kindConfig, code: ExitConfig} }

func notFoundError(err error) error {
	return &exitError{err: err, kind: kindNotFound, code: ExitNotFound}
}

func unhealthyError(err error) error {
	return &exitError{err: err, kind: kindUnhealthy, code: ExitUnhealthy}
}

// exitCodeOf is err's exit code and kind: the outermost exitError's, else
// ExitError.
func exitCodeOf(err error) (int, string) {
	if err == nil {
		return ExitOK, ""
	}
	var e *exitError
	if errors.As(err, &e) {
		return e.code, e.kind
	}
	return ExitError, kindError
}

// errorJSON is a failure as -json prints it on stdout.
type errorJSON struct {
	Error struct {
		Kind     string `json:"kind"`
		Message  string `json:"message"`
		ExitCode int    `json:"exitCode"`
	} `json:"error"`
}

func newErrorJSON(err error) errorJSON {
	var e errorJSON
	e.Error.ExitCode, e.Error.Kind = exitCodeOf(err)
	e.Error.Message = err.Error()
	return e
}

// clusterExists is what requireCluster needs of a cluster.
type clusterExists interface {
	Exists() (bool, error)
	Name() string
}

// requireCluster fails with ExitNotFound when the cluster does not exist.
func (m *Meta) requireCluster(cl clusterExists) error {
	ok, err := cl.Exists()
	if err != nil {
		return err
	}
	if !ok {
		return notFoundError(fmt.Errorf("kind cluster %s does not exist: run %s create", cl.Name(), m.appName()))
	}
	return nil
}

// printJSON prints v as indented JSON on stdout.
func (m *Meta) printJSON(v any) int {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return m.result(err)
	}
	m.UI.Output(string(b))
	return ExitOK
}
