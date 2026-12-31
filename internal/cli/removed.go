// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/gitprep"
	"github.com/egzo-ai/egzo/internal/stack"
)

// listRemoved is `egzo agent ls --removed`.
func listRemoved(ctx context.Context, s *session, asJSON bool, out io.Writer) error {
	removed, err := stack.FindRemoved(ctx, s.engine, s.ownPrepEnv(ctx), s.observed, s.Resolved.Name, s.Dir)
	if err != nil {
		return err
	}
	if asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(removed)
	}
	stack.WriteRemoved(removed, time.Now(), out)
	return nil
}

func newAgentPruneCommand(opts *options) *cobra.Command {
	var force, dryRun, asJSON bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Delete the data of every removed instance",
		Long: "Delete what instances that are gone left in the project, as `egzo agent ls --removed` lists it: homes, disk images,\n" +
			"worktrees and branches, with the work in them that was not pushed. It lists them and asks first (--force does not).\n" +
			"An instance that exists is never touched, stopped or not: `egzo agent rm --stopped` removes those.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := commandContext(cmd)
			defer stop()
			s, err := openSession(ctx, opts)
			if err != nil {
				return err
			}
			defer s.close()
			found, err := stack.FindRemoved(ctx, s.engine, s.ownPrepEnv(ctx), s.observed, s.Resolved.Name, s.Dir)
			if err != nil {
				return err
			}
			if len(found) == 0 || dryRun {
				if len(found) == 0 {
					fmt.Fprintln(cmd.ErrOrStderr(), "nothing to delete")
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "would delete:")
					stack.WriteRemoved(found, time.Now(), cmd.OutOrStdout())
				}
				if asJSON {
					printRemoved(cmd, nil)
				}
				return nil
			}
			if !force {
				stack.WriteRemoved(found, time.Now(), cmd.ErrOrStderr())
				if !confirmed(cmd, "Delete all of this?") {
					return fmt.Errorf("aborted: nothing was deleted")
				}
			}
			removed, err := pruneFound(ctx, cmd, s, found)
			if asJSON {
				printRemoved(cmd, removed)
			}
			return err
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask before deleting")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list what would be deleted and change nothing")
	cmd.Flags().BoolVar(&asJSON, "json", false, `print {"removed": [names]}`)
	return cmd
}

// pruneFound deletes the data of the names listed and agreed to that still have no instance, under the project's lock: one can have been
// spawned again meanwhile, or its data deleted.
func pruneFound(ctx context.Context, cmd *cobra.Command, s *session, found []stack.RemovedAgent) ([]string, error) {
	release, err := lockOrWait(ctx, s, cmd)
	if err != nil {
		return nil, err
	}
	defer releaseLock(cmd, release)
	observed, err := stack.Observe(ctx, s.engine, s.Resolved.Name)
	if err != nil {
		return nil, err
	}
	env := s.ownPrepEnv(ctx)
	now, err := stack.FindRemoved(ctx, s.engine, env, observed, s.Resolved.Name, s.Dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range now {
		if slices.ContainsFunc(found, func(f stack.RemovedAgent) bool { return f.Name == r.Name }) {
			names = append(names, r.Name)
		}
	}
	return stack.RemoveInstances(ctx, s.engine, observed, env, s.Resolved.Name, s.Dir, names, stack.RemoveOptions{}, cmd.ErrOrStderr())
}

// newPrepContentsCommand is the contents helper: it reads the base clones of the workspaces named and the disk images, and prints
// stack.VolumeContents.
func newPrepContentsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "contents [WORKSPACE...]",
		Short: "Print as JSON the branches egzo made in base clones, and the disk images",
		RunE: func(cmd *cobra.Command, args []string) error {
			contents, err := volumeContents(stack.PrepBases, stack.DiskImages, args)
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
