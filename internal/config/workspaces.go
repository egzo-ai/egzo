// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/egzo-ai/egzo/internal/names"
)

// WorkspaceRoot is where an agent finds its workspaces: under its home, so that a Kata `disk:` (one ext4 image, mounted at
// /home/agent) holds the harness state and the workspaces together, and none of them needs a volume of its own.
const WorkspaceRoot = homeDir + "/workspace"

// homeDir is where every harness image keeps the agent's home: a volume, and under Kata with `disk:` the instance's disk.
const homeDir = "/home/agent"

// ResolvedWorkspace is a declared workspace: an engine volume egzo makes, an empty directory without Git or with Git a base clone and
// one worktree per instance, each in a volume of its own; or what Volume says, an existing engine volume by its name or a directory of
// the host by its absolute path (HostDirectory).
type ResolvedWorkspace struct {
	Git    *Git   `yaml:"git,omitempty"`
	Volume string `yaml:"volume,omitempty" json:",omitempty"`
}

// Mount is one workspace as an agent sees it.
type Mount struct {
	Name  string `yaml:"name"`
	Mount string `yaml:"mount"`
	Mode  string `yaml:"mode"`
}

// volumeName is the engine's form of a volume name: Docker's rule, letters, digits, '_', '.' and '-', starting with a letter
// or digit, at least two characters. A path, with a slash or starting with a dot, is not one.
var volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

// ValidVolumeName says whether s is the engine's form of an existing volume name.
func ValidVolumeName(s string) bool { return volumeName.MatchString(s) }

func resolveWorkspaces(file *File, dir string, p *problems) map[string]ResolvedWorkspace {
	resolved := map[string]ResolvedWorkspace{}
	for _, name := range sortedWorkspaceNames(file) {
		workspace := file.Workspaces[name]
		if !names.Identifier(name) {
			continue // checkNames reports it
		}
		if workspace.Git != nil {
			checkGit(name, workspace.Git, p)
			if workspace.Git.Layout == LayoutWorktree {
				// the default, written out: the same workspace as none, so writing it changes no template
				git := *workspace.Git
				git.Layout = ""
				workspace.Git = &git
			}
		}
		if workspace.Volume != "" {
			switch {
			case workspace.Git != nil:
				p.addf("workspace %q: volume cannot be combined with git: volume is an existing engine volume or a directory, git a repository to clone", name)
			case isPath(workspace.Volume):
				path, problem := hostPath(dir, workspace.Volume)
				if problem != "" {
					p.addf("workspace %q: the path %q %s", name, workspace.Volume, problem)
				}
				workspace.Volume = path
			case !ValidVolumeName(workspace.Volume):
				p.addf("workspace %q: volume %q is not an engine volume name: use letters, digits, '_', '.' and '-', starting with a letter or digit (a directory is a path that starts with '.', '/' or '~': ./%s)", name, workspace.Volume, workspace.Volume)
			}
		}
		resolved[name] = ResolvedWorkspace(workspace)
	}
	return resolved
}

func sortedWorkspaceNames(file *File) []string {
	names := make([]string, 0, len(file.Workspaces))
	for name := range file.Workspaces {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ref is a parsed entry of an agent's workspaces list: name[:ro].
type ref struct {
	raw      string
	target   string
	readOnly bool
}

func parseRef(raw string) (ref, bool) {
	parsed := ref{raw: raw}
	rest := raw
	switch {
	case strings.HasSuffix(rest, ":ro"):
		parsed.readOnly = true
		rest = strings.TrimSuffix(rest, ":ro")
	case strings.HasSuffix(rest, ":rw"):
		rest = strings.TrimSuffix(rest, ":rw")
	}
	if rest == "" || strings.ContainsAny(rest, ":/") {
		return parsed, false
	}
	parsed.target = rest
	return parsed, true
}

// agentRefs parses every agent's workspaces list once.
func agentRefs(file *File, p *problems) map[string][]ref {
	refs := map[string][]ref{}
	for name, agent := range file.Agents {
		for _, raw := range agent.Workspaces {
			parsed, ok := parseRef(raw)
			if !ok {
				if isPath(raw) {
					p.addf("agent %q: workspace %q is a path, and an agent lists only declared workspaces: declare it once under workspaces: "+
						"(for example `docs: {volume: %s}`) and list its name", name, raw, strings.TrimSuffix(strings.TrimSuffix(raw, ":ro"), ":rw"))
				} else {
					p.addf("agent %q: unsupported workspace reference %q (use name or name:ro; a template cannot mount another agent's worktree)", name, raw)
				}
				continue
			}
			refs[name] = append(refs[name], parsed)
		}
	}
	return refs
}

// resolveMounts turns an agent's references into mounts and its working directory. A directory workspace is one
// volume; a git workspace is mounted per instance (its worktree and the base), which is decided when the
// instance is made.
func resolveMounts(
	name string, agent Agent, workspaces map[string]ResolvedWorkspace, refs map[string][]ref, p *problems,
) ([]Mount, string) {
	mounts := []Mount{}
	seen := map[string]bool{}
	for _, r := range refs[name] {
		mode := "rw"
		if r.readOnly {
			mode = "ro"
		}
		declared, ok := workspaces[r.target]
		if !ok {
			p.addf("agent %q: workspace %q is not declared under workspaces:", name, r.target)
			continue
		}
		mount := Mount{Name: r.target, Mount: WorkspaceRoot + "/" + r.target, Mode: mode}
		if declared.Git != nil {
			if r.readOnly {
				p.addf("agent %q: workspace %q is a git workspace and cannot be read-only because git needs write access; "+
					"declare a directory workspace (no git:) and list it as :ro for read access", name, r.target)
				continue
			}
		}
		if seen[mount.Mount] {
			p.addf("agent %q: two workspaces mount at %s", name, mount.Mount)
			continue
		}
		seen[mount.Mount] = true
		mounts = append(mounts, mount)
	}
	return mounts, workdir(name, agent, mounts, p)
}

// oldWorkspaceRoot is where workspaces were mounted before they moved under the home. An absolute workdir there is a
// project file that a move of the root left behind, and its agent would start in a directory that holds nothing.
const oldWorkspaceRoot = "/workspace"

// workdir applies the rule: an explicit workdir wins, a single workspace is the working
// directory, otherwise it is the workspace root.
func workdir(name string, agent Agent, mounts []Mount, p *problems) string {
	if agent.Workdir != "" {
		if strings.HasPrefix(agent.Workdir, "/") {
			path := filepath.Clean(agent.Workdir)
			if path == oldWorkspaceRoot || strings.HasPrefix(path, oldWorkspaceRoot+"/") {
				p.addf("agent %q: workdir %q is under %s, where workspaces are not any more: they are at %s/<name>",
					name, agent.Workdir, oldWorkspaceRoot, WorkspaceRoot)
			}
			return path
		}
		path := filepath.Clean(WorkspaceRoot + "/" + strings.Trim(agent.Workdir, "/"))
		for _, m := range mounts {
			if m.Mount == path || strings.HasPrefix(path, m.Mount+"/") {
				return path
			}
		}
		known := make([]string, 0, len(mounts))
		for _, m := range mounts {
			known = append(known, strings.TrimPrefix(m.Mount, WorkspaceRoot+"/"))
		}
		sort.Strings(known)
		p.addf("agent %q: workdir %q is not one of its workspaces (%s)", name, agent.Workdir, strings.Join(known, ", "))
		return WorkspaceRoot
	}
	if len(mounts) == 1 {
		return mounts[0].Mount
	}
	return WorkspaceRoot
}
