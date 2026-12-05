// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package gitprep is what the prep container runs: the git work behind git workspaces. The CLI
// decides where checkouts go and which agent needs which; this package only does the git.
package gitprep

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Git runs git in dir with a clean environment: no terminal prompts, no user or system
// configuration, so the result depends on nothing but its arguments.
func Git(dir string, args ...string) (string, error) {
	// Whatever a repository carries in its own configuration is not trusted: a hook or a file-system
	// monitor there would run as whoever prepares or inspects it. A checkout an agent could write is
	// exactly such a repository.
	args = append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=egzo", "GIT_AUTHOR_EMAIL=egzo@localhost",
		"GIT_COMMITTER_NAME=egzo", "GIT_COMMITTER_EMAIL=egzo@localhost",
	)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if err != nil {
		return text, fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, text)
	}
	return text, nil
}

// Clone clones url into dir (which must be empty or not exist), at branch when one is given. Nothing is
// checked out: the base clone holds no working files, so no branch is checked out in it and every worktree
// is free to take any branch.
func Clone(url, branch, dir string) error {
	if err := requireEmpty(dir); err != nil {
		return err
	}
	args := []string{"clone", "--quiet", "--no-checkout"}
	if branch != "" {
		args = append(args, "--branch", branch)
	}
	args = append(args, "--", url, dir)
	_, err := Git("", args...)
	return err
}

// Fetch brings the configured branch into the base under a ref of its own (see Worktree), leaving the base's own
// branches and remote as they are.
func Fetch(url, branch, base string) error {
	refspec := "+HEAD:" + fetched
	if branch != "" {
		refspec = "+refs/heads/" + branch + ":" + fetched
	}
	_, err := Git(base, "fetch", "--quiet", "--no-tags", "--", url, refspec)
	return err
}

// fetched is where Worktree keeps what it fetched: a ref of its own, so a base that is somebody's own
// clone keeps its branches and its remote as they are.
const fetched = "refs/egzo/fetched"

// WorktreeOptions says what Worktree makes.
type WorktreeOptions struct {
	URL, Branch string
	Base, Dir   string
	Agent       string
	NoFetch     bool // skip the fetch: the worktree starts from the base as it is
	Reuse       bool // continue an existing branch or an existing worktree instead of refusing it
}

// Branch is the branch of a worktree: one per instance, never checked out in two places.
func Branch(agent string) string { return "egzo/" + agent }

// Worktree makes Dir a worktree of the base clone in Base, on a branch of its own that starts at the head of
// the configured branch. It clones the base first when it is not there, and fetches first unless told not
// to; a fetch that fails is a warning, and the worktree starts from the base as it is. The links between the
// worktree and the base are relative, so they resolve wherever the two sit side by side.
func Worktree(o WorktreeOptions) (warnings []string, err error) {
	warnings, err = ReadyBase(o, "worktree")
	if err != nil {
		return warnings, err
	}

	branch := Branch(o.Agent)
	if _, statErr := os.Stat(filepath.Join(o.Dir, ".git")); statErr == nil {
		if gitdir, ok := orphaned(o.Dir); ok {
			return warnings, fmt.Errorf("%s %s: its git directory %s is not there; the base clone was deleted and made again", o.Dir, Orphaned, gitdir)
		}
		if !o.Reuse {
			return warnings, fmt.Errorf("%s is a worktree already: use --reuse to continue with it", o.Dir)
		}
		return warnings, nil
	}
	if err := requireEmpty(o.Dir); err != nil {
		return warnings, err
	}
	_, existsErr := Git(o.Base, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	switch {
	case existsErr == nil && !o.Reuse:
		return warnings, fmt.Errorf("the branch %s already exists in the base clone: use --reuse to continue it", branch)
	case existsErr == nil:
		// --force: the base may still have this worktree registered at a path that is gone
		_, err = Git(o.Base, "worktree", "add", "--relative-paths", "--force", "--quiet", o.Dir, branch)
	default:
		_, err = Git(o.Base, "worktree", "add", "--relative-paths", "--quiet", "-b", branch, o.Dir, o.startPoint())
	}
	return warnings, err
}

// ReadyBase clones the base in o.Base when it is not there, and fetches the configured branch into it unless told not to. A fetch that
// fails is a warning: what is made from the base (made: the worktree, or an agent's clone) starts from it as it is.
func ReadyBase(o WorktreeOptions, made string) (warnings []string, err error) {
	if _, statErr := os.Stat(filepath.Join(o.Base, ".git")); errors.Is(statErr, os.ErrNotExist) {
		return nil, Clone(o.URL, o.Branch, o.Base)
	}
	if o.NoFetch {
		return nil, nil
	}
	refspec := "+HEAD:" + fetched
	if o.Branch != "" {
		refspec = "+refs/heads/" + o.Branch + ":" + fetched
	}
	// The URL of the file, not the remote of the base: the base may be someone's own clone, whose
	// remote may be one the proxy cannot serve.
	if _, fetchErr := Git(o.Base, "fetch", "--quiet", "--no-tags", "--", o.URL, refspec); fetchErr != nil {
		warnings = append(warnings, fmt.Sprintf("could not fetch %s: %s; the %s starts from the base as it is", o.URL, firstLine(fetchErr.Error()), made))
	}
	return warnings, nil
}

// BaseName is where the base clone of a git workspace is, under /workspace/<name>: next to the worktrees in worktree mode, and inside the
// agent's own clone, read only, in clone mode.
const BaseName = ".base"

// partialClone is where MakeClone builds a clone's git directory, inside the clone's own directory, before it becomes .git.
const partialClone = ".git.egzo-partial"

// MakeClone is what an agent in clone mode runs when it starts: it makes dir a full clone of its own of the base mounted, read only, at
// dir/.base, on a new branch egzo/<agent> that starts at the head of the configured branch as the base has it (what `spawn` fetched), with
// origin set to url, the remote's, so a fetch or a push goes to the remote. A dir that holds a valid repository is the agent's clone
// already (a restart, a reuse) and is left as it is; anything else in it is what a clone cut short left, and is removed first. The git
// directory is built under another name and renamed .git last, so a clone is valid only once it is whole. It says whether it cloned.
func MakeClone(dir, url, branch, agent string) (bool, error) {
	if ValidRepository(dir) {
		return false, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Name() == BaseName {
			continue // the base's mount point
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return false, err
		}
	}
	base := filepath.Join(dir, BaseName)
	gitDir := filepath.Join(dir, partialClone)
	start := WorktreeOptions{Base: base, Branch: branch}.startPoint()
	own := "refs/heads/" + Branch(agent)
	in := func(args ...string) error {
		_, err := Git(dir, append([]string{"--git-dir=" + gitDir, "--work-tree=" + dir}, args...)...)
		return err
	}
	steps := [][]string{
		{"init", "--quiet", "--bare", gitDir},
		{"config", "core.bare", "false"},
		// the base's view of the remote, its tags, and the agent's branch at the start point; not the base's own branches, nor egzo's refs
		{"fetch", "--quiet", "--no-tags", "--", base, "+refs/remotes/origin/*:refs/remotes/origin/*", "+refs/tags/*:refs/tags/*",
			"+" + start + ":" + own},
		// copied as a plain ref: made symbolic again below, as the base has it
		{"update-ref", "-d", "--no-deref", "refs/remotes/origin/HEAD"},
		{"config", "remote.origin.url", url},
		{"config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
		{"symbolic-ref", "HEAD", own},
	}
	for i, step := range steps {
		if i == 0 {
			_, err = Git(dir, step...)
		} else {
			err = in(step...)
		}
		if err != nil {
			return false, err
		}
	}
	// the base is mounted, read only, where the repository would have a .base of its own
	if tracked, err := Git(dir, "--git-dir="+gitDir, "ls-tree", "--name-only", own, "--", BaseName); err != nil {
		return false, err
	} else if tracked != "" {
		return false, fmt.Errorf("the repository has a path %s at its root, where clone mode mounts the base: clone mode cannot hold it; "+
			"use worktree mode for this repository", BaseName)
	}
	if err := in("reset", "--hard", "--quiet"); err != nil {
		return false, err
	}
	if head, err := Git(base, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		if err := in("symbolic-ref", "refs/remotes/origin/HEAD", head); err != nil {
			return false, err
		}
	}
	// the base under the clone is not the agent's to commit
	if err := os.WriteFile(filepath.Join(gitDir, "info", "exclude"), []byte("/"+BaseName+"\n"), 0o644); err != nil {
		return false, err
	}
	return true, os.Rename(gitDir, filepath.Join(dir, ".git"))
}

// ValidRepository says whether dir holds a repository of its own: a .git directory that git takes for one.
func ValidRepository(dir string) bool {
	if info, err := os.Stat(filepath.Join(dir, ".git")); err != nil || !info.IsDir() {
		return false
	}
	gitDir, err := Git(dir, "rev-parse", "--absolute-git-dir")
	return err == nil && gitDir == filepath.Join(dir, ".git")
}

// Orphaned is what Worktree says of a worktree whose base clone is gone: the base was deleted while the worktree
// volume stayed, and a new base does not know it. Git cannot repair it; the worktree volume has to go.
const Orphaned = "is a worktree of a base clone that is gone"

// orphaned says whether dir is a worktree whose git directory, in the base, does not exist, and names it.
func orphaned(dir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil { // a directory: a repository of its own, not a worktree
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return "", false
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	if _, err := os.Stat(gitdir); errors.Is(err, os.ErrNotExist) {
		return gitdir, true
	}
	return "", false
}

// startPoint is the commit a new branch starts from: what was fetched, else what the clone saw.
func (o WorktreeOptions) startPoint() string {
	if _, err := Git(o.Base, "rev-parse", "--verify", "--quiet", fetched); err == nil {
		return fetched
	}
	if o.Branch != "" {
		return "refs/remotes/origin/" + o.Branch
	}
	return "refs/remotes/origin/HEAD"
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

func requireEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty", dir)
	}
	return nil
}

// BaseInfo is what a base clone says about itself, for the CLI to decide with: the CLI cannot look inside the
// volume that holds it.
type BaseInfo struct {
	// Cloned is whether the directory holds a clone at all.
	Cloned bool `json:"cloned"`
	// URL is the url of the clone's origin, "" when it has none.
	URL string `json:"url"`
	// Branches are the branches egzo made in it, one per instance that was ever made (egzo/<instance>).
	Branches []string `json:"branches"`
}

// Info reads the base clone in base. A directory with no clone is not an error: it says so.
func Info(base string) (BaseInfo, error) {
	info := BaseInfo{Branches: []string{}}
	if _, err := os.Stat(filepath.Join(base, ".git")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return info, nil
		}
		return info, err
	}
	info.Cloned = true
	if url, err := Git(base, "config", "--get", "remote.origin.url"); err == nil {
		info.URL = url
	}
	listed, err := Git(base, "for-each-ref", "--format=%(refname)", "refs/heads/egzo/")
	if err != nil {
		return info, err
	}
	for _, ref := range strings.Split(listed, "\n") {
		if name := strings.TrimPrefix(strings.TrimSpace(ref), "refs/heads/"); name != "" {
			info.Branches = append(info.Branches, name)
		}
	}
	return info, nil
}

// Forget removes what the base keeps about the worktrees of the given instances, which sit next to it and are
// gone: git would refuse to make a worktree of the same name while it remembers one. Only those worktrees are
// forgotten: the base cannot see the others (each is in a volume of its own) and a prune would take them for gone.
func Forget(base string, instances []string) error {
	entries, err := os.ReadDir(filepath.Join(base, ".git", "worktrees"))
	if err != nil {
		return nil // nothing is remembered
	}
	gone := map[string]bool{}
	for _, instance := range instances {
		gone[filepath.Join(filepath.Dir(base), instance, ".git")] = true
	}
	var failed []error
	for _, entry := range entries {
		meta := filepath.Join(base, ".git", "worktrees", entry.Name())
		data, err := os.ReadFile(filepath.Join(meta, "gitdir"))
		if err != nil {
			continue
		}
		target := strings.TrimSpace(string(data))
		if !filepath.IsAbs(target) {
			target = filepath.Join(meta, target)
		}
		if gone[filepath.Clean(target)] {
			if err := os.RemoveAll(meta); err != nil {
				failed = append(failed, err)
			}
		}
	}
	return errors.Join(failed...)
}
