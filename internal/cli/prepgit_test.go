// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/gitprep"
)

func TestDiscardSaysWhatItDeletedWhenAnotherWorkspaceFails(t *testing.T) {
	root := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		if _, err := gitprep.Git(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, workspace := range []string{"one", "two"} {
		base := filepath.Join(root, workspace, gitprep.BaseName)
		git(root, "init", "-q", base)
		git(base, "commit", "-q", "--allow-empty", "-m", "first")
		git(base, "branch", "egzo/gone")
	}
	git(filepath.Join(root, "two", gitprep.BaseName), "worktree", "add", "-q", filepath.Join(root, "two", "other"), "egzo/gone")
	got := discard(root, []string{"two", "one"}, []string{"gone"})
	if len(got.Deleted["one"]) != 1 || len(got.Deleted["two"]) != 0 || len(got.Failed) != 1 || !strings.Contains(got.Failed["two"], "egzo/gone") {
		t.Errorf("discarded = %+v", got)
	}
}
