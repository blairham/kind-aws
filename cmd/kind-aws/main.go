// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command kind-aws makes a kind cluster shaped like EKS.
package main

import (
	"os"

	"github.com/blairham/kind-aws/command"
)

func main() {
	os.Exit(command.Run(os.Args[1:]))
}
