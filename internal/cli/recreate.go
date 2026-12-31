// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/stack"
)

func newAgentRecreateCommand(opts *options) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "recreate INSTANCE...",
		Short: "Make the containers of instances again, on the data they have",
		Long: "Make the container of an instance again from the template `egzo project up` published. The instance stays the same: its home,\n" +
			"disk image, worktrees and branches, its messages, and who started it. What else was in the container goes: running\n" +
			"processes, /tmp, and files outside its home and its workspaces. A stopped instance stays stopped. When the new\n" +
			"container does not come up, the old one is put back.\n" +
			"\n" +
			"It is refused for a running instance, and for one that would not see all its files any more: a worktree its template no longer\n" +
			"uses, or a disk image under another runtime. Nothing is changed then. --force recreates those too; the worktree and the image stay.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			release, err := lockOrWait(ctx, s, cmd)
			if err != nil {
				return err
			}
			defer releaseLock(cmd, release)
			if !force {
				if err := stack.CheckRecreate(ctx, s.engine, s.ownPrepEnv(ctx), s.Resolved.Name, s.Dir, args); err != nil {
					return err
				}
			}
			for _, name := range args {
				if err := stack.RecreateInstance(ctx, s.engine, s.Resolved.Name, s.Dir, name, cmd.OutOrStdout()); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "recreate a running instance too, and one that would not see all its files any more")
	return cmd
}
