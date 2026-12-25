// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package output writes progress lines. A failed write to the terminal is
// not worth failing a command over, so it is dropped here, in one place.
package output

import (
	"fmt"
	"io"
)

// Progress writes one line to w.
func Progress(w io.Writer, format string, a ...any) {
	if _, err := fmt.Fprintf(w, format+"\n", a...); err != nil {
		return
	}
}
