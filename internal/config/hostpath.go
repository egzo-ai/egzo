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

// spellings are the forms of an absolute path to compare: as it is written, and with its symbolic links resolved as far as it exists.
// Both count: a link an agent left in place of a directory must not hide where the path is written to be.
func spellings(path string) []string {
	for existing, rest := path, ""; ; existing, rest = filepath.Dir(existing), filepath.Join(filepath.Base(existing), rest) {
		if real, err := filepath.EvalSymlinks(existing); err == nil {
			if real = filepath.Join(real, rest); real != path {
				return []string{path, real}
			}
			return []string{path}
		}
		if existing == filepath.Dir(existing) {
			return []string{path}
		}
	}
}

// holds says whether path is dir, or under it, in any of their spellings; strictly leaves out the same directory.
func holds(dir, path string, strictly bool) bool {
	for _, d := range spellings(dir) {
		for _, p := range spellings(path) {
			relative, err := filepath.Rel(d, p)
			if err == nil && relative != ".." && !strings.HasPrefix(relative, "../") && !(strictly && relative == ".") {
				return true
			}
		}
	}
	return false
}

// HostDirectoryWarnings are the warnings `project check` gives about the workspaces that are directories of the host: one that holds
// dir, the project directory, whose agents reach the project file and .env; and one inside another that an agent can write, which can
// put a symbolic link in its place for the engine to follow at the next spawn. Like UnusedVaults, they are not warnings of Resolve.
func (r *Resolved) HostDirectoryWarnings(dir string) []string {
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(r.Workspaces)) {
		path := r.Workspaces[name].HostDirectory()
		if path == "" {
			continue
		}
		if holds(path, dir, false) {
			warnings = append(warnings, fmt.Sprintf("warning: workspace %q: %s holds the project directory: the agents that list it can read "+
				"egzo.yaml and .env and, without :ro, change the configuration of their own sandbox for the next `egzo project up`", name, path))
		}
		if !r.writable(name) {
			continue
		}
		for _, inner := range slices.Sorted(maps.Keys(r.Workspaces)) {
			if within := r.Workspaces[inner].HostDirectory(); within != "" && inner != name && holds(path, within, true) {
				warnings = append(warnings, fmt.Sprintf("warning: workspace %q: %s is inside workspace %q, which an agent can write: it can put a "+
					"symbolic link in its place, and the next agent that lists %q gets the directory of the host the link names", inner, within, name, inner))
			}
		}
	}
	return warnings
}

// writable says whether an agent template lists the workspace without :ro.
func (r *Resolved) writable(workspace string) bool {
	for _, agent := range r.Agents {
		if slices.ContainsFunc(agent.Workspaces, func(m Mount) bool { return m.Name == workspace && m.Mode != "ro" }) {
			return true
		}
	}
	return false
}
