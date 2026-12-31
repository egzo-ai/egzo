// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package gitprep

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BranchInfo is a branch egzo/<instance> of a base clone.
type BranchInfo struct {
	Name string `json:"name"`
	// Committed is when its last commit was made.
	Committed time.Time `json:"committed"`
	// Unpushed is how many of its commits are on no branch of the remote that the base knows of.
	Unpushed int `json:"unpushed"`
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
	listed, err := Git(base, "for-each-ref", "--format=%(refname) %(committerdate:unix)", "refs/heads/egzo/")
	if err != nil || listed == "" {
		return branches, err
	}
	for _, line := range strings.Split(listed, "\n") {
		ref, date, _ := strings.Cut(line, " ")
		seconds, err := strconv.ParseInt(date, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the date of %s: %w", ref, err)
		}
		// what the base knows of the remote: what it cloned and what agents pushed or fetched, and what egzo fetched (fetched)
		counted, err := Git(base, "rev-list", "--count", ref, "--not", "--remotes", "--glob=refs/egzo/*")
		if err != nil {
			return nil, err
		}
		unpushed, err := strconv.Atoi(counted)
		if err != nil {
			return nil, fmt.Errorf("the unpushed commits of %s: %w", ref, err)
		}
		branches = append(branches, BranchInfo{Name: strings.TrimPrefix(ref, "refs/heads/"), Committed: time.Unix(seconds, 0).UTC(), Unpushed: unpushed})
	}
	return branches, nil
}
