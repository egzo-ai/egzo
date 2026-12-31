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
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/gitprep"
	"github.com/egzo-ai/egzo/internal/stack"
)

// listRemoved is `egzo agent ls --removed`.
func listRemoved(ctx context.Context, s *session, asJSON bool, out io.Writer) error {
	// this egzo's own image, not the one `up` ran with: an older one has no contents helper
	env := stack.PrepEnv{Image: imageRef(), User: stack.AgentUser(s.engine)}
	removed, err := stack.FindRemoved(ctx, s.engine, env, s.observed, s.Resolved.Name, s.Dir)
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
