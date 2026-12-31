// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/gitprep"
	"github.com/egzo-ai/egzo/internal/stack"
)

func newLeftoversCommand(opts *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "leftovers",
		Short: "List what removed instances left in the project",
		Long: "List what instances that are gone left in the project, by name: worktrees and the branches egzo/NAME, which\n" +
			"`egzo agent rm` keeps, and homes and disk images, which it deletes but a removal that failed leaves. A spawn of\n" +
			"such a name can be refused, or continue with what is there. UNPUSHED counts the commits of a branch that are on no\n" +
			"branch of the remote, as far as the project's clone knows. Nothing is changed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			// this egzo's own image, not the one `up` ran with: an older one has no such helper
			env := stack.PrepEnv{Image: imageRef(), User: stack.AgentUser(s.engine)}
			left, err := stack.FindLeftovers(ctx, s.engine, env, s.observed, s.Resolved.Name, s.Dir)
			if err != nil {
				return err
			}
			if asJSON {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(left)
			}
			stack.WriteLeftovers(left, time.Now(), cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the leftovers as a JSON array")
	return cmd
}

// newPrepLeftoversCommand is the leftovers helper: it reads the base clones of the workspaces named and the disk images, and prints
// stack.VolumeContents.
func newPrepLeftoversCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "leftovers [WORKSPACE...]",
		Short: "Print as JSON the branches egzo made in base clones, and the disk images",
		RunE: func(cmd *cobra.Command, args []string) error {
			contents, err := volumeContents(stack.LeftoverBases, stack.DiskImages, args)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(contents)
		},
	}
}

func volumeContents(bases, images string, workspaces []string) (stack.VolumeContents, error) {
	contents := stack.VolumeContents{Branches: map[string][]gitprep.BranchInfo{}, Images: map[string]int64{}}
	for _, workspace := range workspaces {
		branches, err := gitprep.Branches(filepath.Join(bases, workspace))
		if err != nil {
			return contents, fmt.Errorf("workspace %s: %w", workspace, err)
		}
		contents.Branches[workspace] = branches
	}
	files, err := filepath.Glob(filepath.Join(images, "*.img"))
	if err != nil {
		return contents, err
	}
	for _, file := range files {
		info, err := os.Lstat(file)
		if err != nil {
			return contents, err
		}
		taken := info.Size()
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			taken = stat.Blocks * 512 // the image is sparse
		}
		contents.Images[filepath.Base(file)] = taken
	}
	return contents, nil
}
