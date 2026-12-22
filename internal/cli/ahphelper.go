// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/ahphelper"
	"github.com/egzo-ai/egzo/internal/harness"
	sess "github.com/egzo-ai/egzo/internal/session"
	"github.com/egzo-ai/egzo/internal/version"
)

// newAHPHelperCommand is the harness-agnostic AHP helper, inside an agent's container in AHP mode: `serve` is the AHP server egzo
// starts next to a harness's TUI (harness.Plan.Background); the harness's extension, inside the TUI, reaches it on its Unix socket.
func newAHPHelperCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "ahp-helper",
		Short:  "The AHP helper (inside an agent's container in AHP mode)",
		Hidden: true,
	}
	serve := &cobra.Command{
		Use:   "serve",
		Short: "Serve the chat of the agent's main session over AHP, on the address egzo described in ~/.egzo/ahp.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			home := agentHome()
			endpoint, err := harness.ReadAHPEndpoint(home)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(endpoint.MainSession)
			if err != nil {
				return fmt.Errorf("the main session is not named: %w", err)
			}
			u, err := url.Parse(endpoint.URL)
			if err != nil {
				return err
			}
			return ahphelper.Run(cmd.Context(), ahphelper.Options{
				Session:         strings.TrimSpace(string(data)),
				Listen:          u.Host,
				Path:            u.Path,
				Token:           endpoint.Token,
				ExtensionSocket: harness.AHPExtensionSocket(home),
				Socket:          sess.SocketPath(),
				Version:         version.Version,
				StatePath:       harness.AHPStatePath(home),
			})
		},
	}
	cmd.AddCommand(serve)
	return cmd
}

func agentHome() string {
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	return "/home/agent"
}
