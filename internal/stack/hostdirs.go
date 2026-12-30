// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"syscall"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
)

// A workspace can be a directory of the host (volume: with a path). `up` looks at it, and makes it when it is missing, only with an
// engine on this machine: a remote engine looks the path up on its own. Where `up` cannot make it, or it is deleted later, the engine
// does when an agent that lists it is created (MountSpec.Create). egzo never changes one that is there.

// missingHostDirectories lists the host directories of the workspaces that are not there, with the workspace that names each, and refuses
// a path that is something else.
func missingHostDirectories(c *engine.Client, workspaces map[string]config.ResolvedWorkspace) (missing []hostDirectory, err error) {
	if !c.IsLocal() {
		return nil, nil
	}
	for _, name := range sortedKeys(workspaces) {
		path := workspaces[name].HostDirectory()
		if path == "" || slices.ContainsFunc(missing, func(d hostDirectory) bool { return d.path == path }) {
			continue
		}
		info, err := os.Stat(path)
		switch {
		case err == nil && !info.IsDir(), errors.Is(err, syscall.ENOTDIR):
			return nil, fmt.Errorf("workspace %q: %s is not a directory", name, path)
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, hostDirectory{workspace: name, path: path})
		}
		// any other error: this user may not look there, and the engine may
	}
	return missing, nil
}

type hostDirectory struct{ workspace, path string }

// makeHostDirectories makes the missing ones as the user who runs egzo, who is who agents run as. Root's agents run as another user
// (agentUser), who is given the directory. One this user may not make is left to the engine, with a warning.
func makeHostDirectories(missing []hostDirectory, user string, dryRun bool, out, warnings io.Writer) error {
	for _, d := range missing {
		if dryRun {
			fmt.Fprintf(out, "create directory %s\n", d.path)
			continue
		}
		err := os.MkdirAll(d.path, 0o755)
		if errors.Is(err, fs.ErrPermission) {
			fmt.Fprintf(warnings, "warning: workspace %q: cannot create the directory: %v. The engine creates it when an agent starts, and agents "+
				"cannot write in it if it is then root's\n", d.workspace, err)
			continue
		}
		if err != nil {
			return fmt.Errorf("workspace %q: create the directory: %w", d.workspace, err)
		}
		fmt.Fprintf(out, "create directory %s\n", d.path)
		var uid, gid int
		if _, err := fmt.Sscanf(user, "%d:%d", &uid, &gid); err == nil && os.Geteuid() == 0 && uid != 0 {
			if err := os.Chown(d.path, uid, gid); err != nil {
				return fmt.Errorf("workspace %q: give the directory to the agents' user: %w", d.workspace, err)
			}
		}
	}
	return nil
}
