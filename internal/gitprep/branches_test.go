// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package gitprep

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBranchesCountsTheCommitsNoRemoteBranchHas(t *testing.T) {
	url := origin(t)
	root, base := layout(t)
	for _, agent := range []string{"idle", "pushed", "unpushed"} {
		if _, err := worktree(t, url, "", base, root, agent); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{"pushed", "unpushed"} {
		if _, err := Git(filepath.Join(root, agent), "commit", "-q", "--allow-empty", "-m", "work of "+agent); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Git(filepath.Join(root, "pushed"), "push", "-q", "origin", "HEAD:refs/heads/topic"); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(filepath.Join(root, "unpushed"), "update-ref", "refs/egzo/other", "HEAD"); err != nil { // not what egzo fetched
		t.Fatal(err)
	}
	broken := filepath.Join(base, ".git", "refs", "heads", "egzo", "broken")
	if err := os.WriteFile(broken, []byte(strings.Repeat("ab", 20)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	branches, err := Branches(base)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, b := range branches {
		if b.Name == "egzo/broken" {
			if b.Unpushed != nil || b.Committed != nil {
				t.Errorf("a branch with no commit = %+v", b)
			}
			got[b.Name] = -1
			continue
		}
		if b.Unpushed == nil || b.Committed == nil || time.Since(*b.Committed) > time.Hour {
			t.Fatalf("%+v", b)
		}
		got[b.Name] = *b.Unpushed
	}
	if len(got) != 4 || got["egzo/broken"] != -1 || got["egzo/idle"] != 0 || got["egzo/pushed"] != 0 || got["egzo/unpushed"] != 1 {
		t.Errorf("unpushed = %v", got)
	}
}

func TestADirectoryWithoutACloneHasNoBranches(t *testing.T) {
	if branches, err := Branches(t.TempDir()); err != nil || len(branches) != 0 {
		t.Errorf("branches = %v, %v", branches, err)
	}
}
