// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package podidentity

import "errors"

// AddAgentAddress is Linux only: the agent runs on kind's Linux nodes.
func AddAgentAddress() error { return errors.New("the pod identity agent runs only on Linux") }
