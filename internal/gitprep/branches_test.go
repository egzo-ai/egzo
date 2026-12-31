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

func TestDiscardDeletesTheBranchesAndForgetsTheWorktreesOfTheInstancesNamed(t *testing.T) {
	url := origin(t)
	root, base := layout(t)
	for _, agent := range []string{"gone", "other"} {
		if _, err := worktree(t, url, "", base, root, agent); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, "gone")); err != nil {
		t.Fatal(err)
	}
	deleted, err := Discard(base, []string{"gone", "never-was"})
	if err != nil || len(deleted) != 1 || deleted[0].Name != "egzo/gone" || len(deleted[0].Commit) != 40 {
		t.Fatalf("deleted = %+v, %v", deleted, err)
	}
	left, err := Branches(base)
	if err != nil || len(left) != 1 || left[0].Name != "egzo/other" {
		t.Errorf("left = %+v, %v", left, err)
	}
	if again, err := Discard(base, []string{"gone"}); err != nil || len(again) != 0 {
		t.Errorf("a second time: %+v, %v", again, err)
	}
	if _, err := worktree(t, url, "", base, root, "gone"); err != nil {
		t.Errorf("the name is not free: %v", err)
	}
}

func TestDiscardKeepsABranchAnotherInstanceHasCheckedOut(t *testing.T) {
	url := origin(t)
	root, base := layout(t)
	if _, err := worktree(t, url, "", base, root, "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(filepath.Join(root, "other"), "checkout", "-q", "-b", "egzo/gone"); err != nil {
		t.Fatal(err)
	}
	if deleted, err := Discard(base, []string{"gone"}); err == nil || len(deleted) != 0 {
		t.Errorf("deleted = %+v, %v", deleted, err)
	}
}

func TestADamagedBranchIsListedAndDiscarded(t *testing.T) {
	url := origin(t)
	root, base := layout(t)
	for _, agent := range []string{"empty", "packed", "whole"} {
		if _, err := worktree(t, url, "", base, root, agent); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Git(base, "pack-refs", "--all"); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(base, "branch", "-m", "egzo/empty", "egzo/away"); err != nil { // no packed one of that name
		t.Fatal(err)
	}
	heads := filepath.Join(base, ".git", "refs", "heads", "egzo")
	for name, content := range map[string]string{"empty": "", "packed": "garbage\n"} {
		if err := os.WriteFile(filepath.Join(heads, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	names := func() string {
		branches, err := Branches(base)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, b := range branches {
			names = append(names, strings.TrimPrefix(b.Name, "egzo/"))
			if damaged := b.Name == "egzo/empty" || b.Name == "egzo/packed"; damaged != (b.Commit == "" && b.Unpushed == nil && b.Committed == nil) {
				t.Errorf("%+v", b)
			}
		}
		return strings.Join(names, " ")
	}
	if got := names(); got != "away whole empty packed" {
		t.Errorf("branches = %s", got)
	}
	for _, agent := range []string{"empty", "packed"} {
		if err := os.RemoveAll(filepath.Join(root, agent)); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := Discard(base, []string{"empty", "packed"})
	if err != nil || len(deleted) != 2 || deleted[0].Commit != "" || deleted[1].Name != "egzo/packed" || deleted[1].Commit == "" {
		t.Errorf("deleted = %+v, %v; want the packed one as git still had it", deleted, err)
	}
	if got := names(); got != "away whole" {
		t.Errorf("left = %s", got)
	}
	if _, err := worktree(t, url, "", base, root, "empty"); err != nil {
		t.Errorf("the name is not free: %v", err)
	}
}
