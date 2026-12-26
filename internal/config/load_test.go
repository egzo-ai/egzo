// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	t.Run("reads egzo.yaml from the directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte("version: 1\nname: demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		file, err := Load(dir)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if file.Version != 1 || file.Name == nil || *file.Name != "demo" {
			t.Errorf("Load = %+v", file)
		}
	})

	t.Run("a missing file names the directory", func(t *testing.T) {
		dir := t.TempDir()
		_, err := Load(dir)
		if err == nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("Load error = %v, want it to mention %s", err, dir)
		}
	})
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name, yaml, wantInError string
	}{
		{"unknown top-level key", "nonsense: 1\n", "nonsense"},
		{"unknown agent key", "agents:\n  a:\n    harness: custom\n    bogus: 1\n", "bogus"},
		{"top-level users", "users:\n  alice: {}\n", `unknown key "users"`},
		{"nested users", "agents:\n  a:\n    harness: custom\n    users: [x]\n", `unknown key "users"`},
		{"users as a profile setting", "egress:\n  x:\n    users: [a]\n", `unknown key "users"`},
		{"users as a workspace setting", "workspaces:\n  w:\n    users: [a]\n", `unknown key "users"`},
		{"malformed yaml", "agents: [\n", "egzo.yaml"},
		{"numeric service", "egress:\n  default:\n    services:\n      anthropic: 42\n", "secret reference"},
		{"list service", "egress:\n  default:\n    services:\n      anthropic: [a]\n", "secret reference"},
		{"unknown workspace key", "workspaces:\n  w: { mode: shared }\n", `workspaces.w: unknown key "mode" (valid keys: git, volume)`},
		{"typo", "agents:\n  a:\n    harness: custom\n    imge: x\n", `agents.a: unknown key "imge", did you mean "image"?`},
		{"position", "name: x\nworkspaces:\n  w:\n    gti: x\n", `egzo.yaml:4:5: workspaces.w: unknown key "gti", did you mean "git"?`},
		{"a removed key says what to do", "workspaces:\n  w:\n    path: x\n", "the volume PROJECT_ws.w"},
		{"wrong type", "agents:\n  a:\n    harness: custom\n    workspaces: x\n", "egzo.yaml:4"},
		{"permissions is removed", "agents:\n  a: { harness: custom, image: x, permissions: default }\n", "agents.a: permissions: was removed. Each harness runs with its own defaults; set the harness's own permission settings under settings: (docs/harnesses.md#settings)"},
		{"settings not a mapping", "agents:\n  a: { harness: codex, settings: [a] }\n", "egzo.yaml:2: settings must be a mapping"},
		{"a setting twice", "agents:\n  a:\n    harness: codex\n    settings: { a: 1, a: 2 }\n", `settings: key "a" is set twice`},
		{"a setting JSON cannot hold", "agents:\n  a: { harness: codex, settings: { a: .inf } }\n", "not a number JSON can hold"},
		{"unknown service key", "egress:\n  default:\n    services:\n      x: { hosts: [a.com], bogus: 1 }\n", "unknown key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml))
			if err == nil {
				t.Fatal("Parse accepted the file")
			}
			if !strings.Contains(err.Error(), c.wantInError) {
				t.Errorf("error = %q, want it to contain %q", err, c.wantInError)
			}
		})
	}
}

func TestParseUsersErrorCarriesTheLine(t *testing.T) {
	_, err := Parse([]byte("name: x\n\nusers: {}\n"))
	if err == nil || !strings.Contains(err.Error(), "egzo.yaml:3:") {
		t.Errorf("error = %v, want line 3", err)
	}
}

func TestParseServiceEntryShapes(t *testing.T) {
	file, err := Parse([]byte(`
egress:
  default:
    services:
      anthropic: main/KEY
      custom:
        hosts: [api.example.com]
        placeholder: VAR_1
        headers: [X-Key]
        credential: main/KEY
        inspect: true
`))
	if err != nil {
		t.Fatal(err)
	}
	services := file.Egress["default"].Services
	if got := services["anthropic"]; got.Ref != "main/KEY" || got.Def != nil {
		t.Errorf("anthropic = %+v, want a reference", got)
	}
	got := services["custom"]
	if got.Ref != "" || got.Def == nil {
		t.Fatalf("custom = %+v, want a definition", got)
	}
	if got.Def.Hosts[0] != "api.example.com" || len(got.Def.Headers) != 1 || got.Def.Headers[0] != "X-Key" || got.Def.Credential.Secret != "main/KEY" || !got.Def.Inspect {
		t.Errorf("custom definition = %+v", got.Def)
	}
}

func TestFindFileSearchesTheDirectoryThenItsParents(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "src", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, FileName), []byte("agents: {}\n"), 0o644)
	for _, from := range []string{root, filepath.Join(root, "src"), deep} {
		got, err := FindFile(from)
		if err != nil || got != filepath.Join(root, FileName) {
			t.Errorf("FindFile(%s) = %q, %v", from, got, err)
		}
	}
}

func TestFindFilePrefersTheNearestFile(t *testing.T) {
	root := t.TempDir()
	inner := filepath.Join(root, "inner")
	os.MkdirAll(inner, 0o755)
	os.WriteFile(filepath.Join(root, FileName), []byte("agents: {}\n"), 0o644)
	os.WriteFile(filepath.Join(inner, FileName), []byte("agents: {}\n"), 0o644)
	if got, _ := FindFile(inner); got != filepath.Join(inner, FileName) {
		t.Errorf("FindFile = %q", got)
	}
}

func TestFindFileSaysWhereItLookedAndHowToNameTheFile(t *testing.T) {
	_, err := FindFile(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "parent") || !strings.Contains(err.Error(), "-f") {
		t.Errorf("err = %v", err)
	}
}

func TestFindFileIgnoresADirectoryNamedLikeTheFile(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, FileName), 0o755)
	if _, err := FindFile(root); err == nil {
		t.Error("a directory was taken for the project file")
	}
}

func TestLoadFileReadsAFileUnderAnyName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team.yaml")
	os.WriteFile(path, []byte("agents:\n  a: {harness: custom, image: x}\n"), 0o644)
	file, err := LoadFile(path)
	if err != nil || len(file.Agents) != 1 {
		t.Errorf("file = %+v, err = %v", file, err)
	}
	if _, err := LoadFile(path + ".missing"); err == nil || !strings.Contains(err.Error(), "team.yaml.missing") {
		t.Errorf("a missing file: %v", err)
	}
}

func TestParseReportsEveryError(t *testing.T) {
	_, err := Parse([]byte("nonsense: 1\nagents:\n  a:\n    harness: custom\n    imge: x\n    harnes: y\nworkspaces:\n  w: { pth: x }\n"))
	var errs Errors
	if !errors.As(err, &errs) || len(errs) != 4 {
		t.Fatalf("errors = %v, want 4", err)
	}
	if strings.Contains(err.Error(), "unmarshal errors") {
		t.Errorf("yaml's own header leaked: %v", err)
	}
}
