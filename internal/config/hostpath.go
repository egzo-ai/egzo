// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// isPath tells a path from a volume name in volume:, by Docker Compose's rule: a value that starts with '.', '/' or '~'.
func isPath(volume string) bool {
	return volume != "" && strings.IndexByte("./~", volume[0]) >= 0
}

// hostPath makes the path of a volume: absolute: a relative one is relative to dir, the project directory, and ~ is the home of the
// user who runs egzo. problem says why it cannot be used.
func hostPath(dir, value string) (path, problem string) {
	path = value
	switch {
	case strings.ContainsFunc(value, unicode.IsControl):
		return "", "cannot hold a control character"
	case strings.HasSuffix(value, ":ro"):
		return "", "cannot say :ro: an agent does, on its reference to the workspace"
	case value == "~" || strings.HasPrefix(value, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Sprintf("starts at your home, which is not known: %v", err)
		}
		path = filepath.Join(home, value[1:])
	case value[0] == '~':
		return "", "names another user's home: ~ is your own home only (~/...)"
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	path = filepath.Clean(path)
	if strings.Contains(path, ":") {
		return "", fmt.Sprintf("is %s, and the engine cannot mount a path that holds a ':'", path)
	}
	return path, ""
}

// HostDirectory is the absolute path of the host directory the workspace is, or "" for one that lives in an engine volume. The engine
// looks the path up on its own machine.
func (w ResolvedWorkspace) HostDirectory() string {
	if filepath.IsAbs(w.Volume) {
		return w.Volume
	}
	return ""
}

// ExposedProjectDirectory are the warnings `project check` gives about the workspaces that hold dir, the project directory: their
// agents reach the project file and .env. Like UnusedVaults, they are not warnings of Resolve.
func (r *Resolved) ExposedProjectDirectory(dir string) []string {
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(r.Workspaces)) {
		path := r.Workspaces[name].HostDirectory()
		if path == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		if relative, err := filepath.Rel(path, dir); err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("warning: workspace %q: %s holds the project directory: the agents that list it can read "+
			"egzo.yaml and .env and, without :ro, change the configuration of their own sandbox for the next `egzo project up`", name, path))
	}
	return warnings
}
