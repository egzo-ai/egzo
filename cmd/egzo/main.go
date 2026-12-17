// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Command egzo orchestrates sandboxed AI coding agents on Docker or Podman.
package main

import (
	"fmt"
	"os"

	"github.com/egzo-ai/egzo/internal/cli"
)

func main() {
	err := cli.New().Execute()
	if cli.StoppedBySIGQUIT() {
		os.Exit(2) // the goroutine dump is printed; deferred functions have run
	}
	if err != nil {
		if code, ok := cli.IsExitError(err); ok {
			os.Exit(code) // the command ran in a container and said what it had to say
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
