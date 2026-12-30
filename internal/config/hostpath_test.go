// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAVolumeIsAPathByItsFirstCharacterAndIsMadeAbsolute(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	for value, want := range map[string]string{
		".": "/work/shop", "./notes": "/work/shop/notes", "../notes/": "/work/notes", ".hidden": "/work/shop/.hidden",
		"/srv//data/../media": "/srv/media", "~": "/home/me", "~/notes": "/home/me/notes", "./a b,c": "/work/shop/a b,c",
	} {
		resolved, _ := mustResolve(t, "/work/shop", "workspaces:\n  w: { volume: '"+value+"' }\n")
		if got := resolved.Workspaces["w"]; got.Volume != want || got.HostDirectory() != want {
			t.Errorf("%q = %+v, want %s", value, got, want)
		}
	}
	resolved, _ := mustResolve(t, "/work/shop", "workspaces:\n  w: { volume: notes }\n  d: {}\n")
	if got := resolved.Workspaces["w"]; got.Volume != "notes" || got.HostDirectory() != "" {
		t.Errorf("notes = %+v, want a volume name", got)
	}
	if got := resolved.Workspaces["d"].HostDirectory(); got != "" {
		t.Errorf("a directory workspace is at %q on the host", got)
	}
}

func TestAPathThatCannotBeMountedIsRefused(t *testing.T) {
	for value, want := range map[string]string{
		"./notes:ro": "cannot say :ro", "/a:b": "holds a ':'", "~bob/x": "another user's home", `./a\nb`: "control character",
	} {
		wantProblems(t, "/work/shop", "workspaces:\n  w: { volume: \""+value+"\" }\n", `workspace "w"`, want)
	}
	t.Setenv("HOME", "")
	wantProblems(t, "/work/shop", "workspaces:\n  w: { volume: ~/x }\n", "your home, which is not known")
}

func TestAWorkspaceThatHoldsTheProjectDirectoryIsWarnedAbout(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "shop")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(parent, "link")); err != nil {
		t.Fatal(err)
	}
	for value, warned := range map[string]bool{
		".": true, "..": true, "/": true, "../link": true, "./notes": false, "../shop-data": false, "..data": false, "name": false,
	} {
		if value == "..data" {
			value = "../..data"
		}
		resolved, _ := mustResolve(t, dir, "workspaces:\n  w: { volume: "+value+" }\n")
		got := resolved.HostDirectoryWarnings(dir)
		if (len(got) == 1) != warned || warned && !strings.Contains(got[0], `workspace "w"`) {
			t.Errorf("%q: warnings %q, want one: %v", value, got, warned)
		}
	}
}

func TestAHostDirectoryInsideOneAnAgentCanWriteIsWarnedAbout(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	// alias is another way to data; data/swapped is what an agent left in place of a directory
	for name, target := range map[string]string{"alias": filepath.Join(dir, "data"), "data/swapped": "/etc"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		outer, inner, listed string
		warned               bool
	}{
		{"./data", "./data/out", "w", true},
		{"./data", "./data/out", "w:ro", false},
		{"./data", "./data/out", "v", false}, // nobody can write the outer one
		{"./data", "./data", "w", false},     // the same directory: an agent cannot replace the root of its mount
		{"./data", "./database", "w", false},
		{"./data", "./alias/new/out", "w", true},
		{"./alias", "./data/out", "w", true},
		{"./data", "./data/swapped", "w", true},
		{"./data", "name", "w", false},
	} {
		resolved, _ := mustResolve(t, dir, "workspaces:\n  w: { volume: "+c.outer+" }\n  v: { volume: "+c.inner+" }\n"+
			"agents:\n  a: { harness: custom, image: x, workspaces: ['"+c.listed+"'] }\n")
		got := resolved.HostDirectoryWarnings(dir)
		if (len(got) == 1) != c.warned || c.warned && !strings.Contains(got[0], `workspace "v"`) {
			t.Errorf("%+v: warnings %q", c, got)
		}
	}
}

func TestAVolumeWithNoValueIsRefused(t *testing.T) {
	for _, value := range []string{"~", "", "null", "''"} {
		_, err := Parse([]byte("workspaces:\n  w:\n    volume: " + value + "\n"))
		if err == nil || !strings.Contains(err.Error(), "egzo.yaml:3:") || !strings.Contains(err.Error(), "workspaces.w: volume has no value") {
			t.Errorf("%q: err = %v", value, err)
		}
	}
	if _, err := Parse([]byte("workspaces:\n  w: { volume: '~' }\n")); err != nil {
		t.Errorf("a quoted ~ is refused: %v", err)
	}
}
