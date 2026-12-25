// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command kind-aws makes a kind cluster shaped like EKS. Started by
// kind-compose as a target provider (go-plugin's cookie in its environment),
// it serves that contract instead of the CLI.
package main

import (
	"os"

	kcplugin "github.com/blairham/kind-compose/pkg/plugin"

	"github.com/kindstack-io/kind-aws/command"
)

func main() {
	if kcplugin.Launched() {
		kcplugin.Serve(&command.Provider{})
		return
	}
	os.Exit(command.Run(os.Args[1:]))
}
