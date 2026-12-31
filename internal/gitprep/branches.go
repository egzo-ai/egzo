// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package gitprep

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// BranchInfo is a branch egzo/<instance> of a base clone.
type BranchInfo struct {
	Name string `json:"name"`
	// Commit is its last commit, "" when its file is damaged: empty, or no commit id.
	Commit string `json:"commit"`
	// Committed is when its last commit was made. It and Unpushed are nil for a branch git cannot read: agents write the base clone, and one
	// broken branch must not hide the others.
	Committed *time.Time `json:"committed"`
	// Unpushed is how many of its commits are on no branch of the remote that the base knows of.
	Unpushed *int `json:"unpushed"`
}

// Branches reads the branches egzo made in the base clone in base. A directory with no clone has none.
func Branches(base string) ([]BranchInfo, error) {
	branches := []BranchInfo{}
	if _, err := os.Stat(filepath.Join(base, ".git")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return branches, nil
		}
		return nil, err
	}
	// the names and commits alone: git gives up on the whole list when one of the commits it needs for more is missing
	listed, err := Git(base, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/egzo/")
	if err != nil {
		return branches, err
	}
	for _, line := range strings.Split(listed, "\n") {
		ref, commit, _ := strings.Cut(line, " ")
		if !strings.HasPrefix(ref, "refs/heads/egzo/") {
			continue // no branch, or a warning about a damaged one
		}
		branch := BranchInfo{Name: strings.TrimPrefix(ref, "refs/heads/"), Commit: commit}
		if seconds, ok := gitNumber(base, "for-each-ref", "--format=%(committerdate:unix)", ref); ok {
			committed := time.Unix(int64(seconds), 0).UTC()
			branch.Committed = &committed
		}
		// what the base knows of the remote: what it cloned and what agents pushed or fetched, and what egzo fetched
		if unpushed, ok := gitNumber(base, "rev-list", "--count", ref, "--not", "--remotes", "--glob="+fetched); ok {
			branch.Unpushed = &unpushed
		}
		branches = append(branches, branch)
	}
	// git skips a branch whose file is damaged, as a crash can leave it, and then makes none of that name
	files, err := os.ReadDir(filepath.Join(base, ".git", "refs", "heads", "egzo"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, file := range files {
		name := Branch(file.Name())
		if !file.IsDir() && !strings.HasSuffix(name, ".lock") && !slices.ContainsFunc(branches, func(b BranchInfo) bool { return b.Name == name }) {
			branches = append(branches, BranchInfo{Name: name})
		}
	}
	return branches, nil
}

// Discard makes the base clone in base forget the worktrees of instances, whose volumes are gone (Forget), and deletes their branches. It
// returns the branches it deleted, as they were, with an error too when others could not be. Git refuses to delete a branch that a worktree
// of another instance has checked out.
func Discard(base string, instances []string) ([]BranchInfo, error) {
	deleted := []BranchInfo{}
	if err := Forget(base, instances); err != nil {
		return deleted, err
	}
	ofInstances := func() ([]BranchInfo, error) {
		branches, err := Branches(base)
		return slices.DeleteFunc(branches, func(b BranchInfo) bool {
			return !slices.ContainsFunc(instances, func(name string) bool { return Branch(name) == b.Name })
		}), err
	}
	branches, err := ofInstances()
	if err != nil {
		return deleted, err
	}
	var failed []error
	for _, branch := range branches {
		if branch.Commit != "" {
			continue
		}
		if err := os.Remove(filepath.Join(base, ".git", "refs", "heads", filepath.FromSlash(branch.Name))); err != nil {
			failed = append(failed, err)
			continue
		}
		deleted = append(deleted, branch)
	}
	if len(deleted) > 0 { // without its file, a branch can be back as git last packed it
		if branches, err = ofInstances(); err != nil {
			return deleted, err
		}
	}
	for _, branch := range branches {
		if branch.Commit == "" {
			continue
		}
		if _, err := Git(base, "branch", "-D", "--", branch.Name); err != nil {
			failed = append(failed, err)
			continue
		}
		deleted = append(slices.DeleteFunc(deleted, func(b BranchInfo) bool { return b.Name == branch.Name }), branch)
	}
	return deleted, errors.Join(failed...)
}

// gitNumber is the number a git command prints, if it prints one.
func gitNumber(dir string, args ...string) (int, bool) {
	out, err := Git(dir, args...)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(out)
	return n, err == nil
}
