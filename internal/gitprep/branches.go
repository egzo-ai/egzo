// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package gitprep

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BranchInfo is a branch egzo/<instance> of a base clone.
type BranchInfo struct {
	Name string `json:"name"`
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
	// the names alone: git gives up on the whole list when one of the commits it needs for more is missing
	listed, err := Git(base, "for-each-ref", "--format=%(refname)", "refs/heads/egzo/")
	if err != nil || listed == "" {
		return branches, err
	}
	for _, ref := range strings.Split(listed, "\n") {
		branch := BranchInfo{Name: strings.TrimPrefix(ref, "refs/heads/")}
		if seconds, ok := gitNumber(base, "for-each-ref", "--format=%(committerdate:unix)", ref); ok {
			committed := time.Unix(seconds, 0).UTC()
			branch.Committed = &committed
		}
		// what the base knows of the remote: what it cloned and what agents pushed or fetched, and what egzo fetched
		if count, ok := gitNumber(base, "rev-list", "--count", ref, "--not", "--remotes", "--glob="+fetched); ok {
			unpushed := int(count)
			branch.Unpushed = &unpushed
		}
		branches = append(branches, branch)
	}
	return branches, nil
}

// gitNumber is the number a git command prints, if it prints one.
func gitNumber(dir string, args ...string) (int64, bool) {
	out, err := Git(dir, args...)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(out, 10, 64)
	return n, err == nil
}
