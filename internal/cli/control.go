// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/control"
)

// newControlCommand is the control sidecar role. It runs inside the egzo image, not on the user's machine.
func newControlCommand() *cobra.Command {
	var healthcheck bool
	cmd := &cobra.Command{
		Use:    "control",
		Short:  "Run the control sidecar (runs inside a container)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if healthcheck {
				return control.Healthcheck()
			}
			return control.Run()
		},
	}
	cmd.Flags().BoolVar(&healthcheck, "healthcheck", false, "exit 0 when the sidecar is healthy")
	cmd.AddCommand(&cobra.Command{
		Use:   "request METHOD PATH [LENGTH]",
		Short: "Send one request to the operator API, with stdin as the body",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := requestBody(cmd, args)
			if err != nil {
				return err
			}
			reply, err := control.Request(args[0], args[1], body)
			if _, werr := os.Stdout.Write(reply); err == nil {
				err = werr
			}
			return err
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "stream METHOD PATH",
		Short: "Send one request to the operator API and print the response as it arrives",
		Args:  cobra.ExactArgs(2),
		RunE:  func(cmd *cobra.Command, args []string) error { return control.Stream(args[0], args[1], os.Stdout) },
	})
	return cmd
}

// requestBody reads the body of a sidecar's `request` command. With a byte count (LENGTH) it reads exactly that
// many bytes and does not wait for stdin to close; without one it reads stdin to its end. The body is handed to
// HTTP with its length known, so an exec that never sees stdin's EOF cannot make the request hang.
func requestBody(cmd *cobra.Command, args []string) (io.Reader, error) {
	in := cmd.InOrStdin()
	if len(args) < 3 {
		body, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		if len(body) == 0 {
			return nil, nil
		}
		return bytes.NewReader(body), nil
	}
	n, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("the body length must be a count of bytes, not %q", args[2])
	}
	if n == 0 {
		return nil, nil
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(in, body); err != nil {
		return nil, fmt.Errorf("read the %d-byte body: %w", n, err)
	}
	return bytes.NewReader(body), nil
}
