// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/job"
)

// newJobCommand is the role egzo's binary plays inside a job's container (#366): it fetches the approved secrets, writes them,
// and becomes the bundle's main command. It is hidden: the link puts the binary in the container, and no person runs it.
func newJobCommand() *cobra.Command {
	cmd := group(&cobra.Command{
		Use:    "job",
		Short:  "The role egzo plays inside a job's container",
		Hidden: true,
	})
	cmd.AddCommand(&cobra.Command{
		Use:    "run -- COMMAND...",
		Short:  "Fetch the job's secrets and run its main command",
		Hidden: true,
		Args:   cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return job.Run(args)
		},
	})
	return cmd
}
