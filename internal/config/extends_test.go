// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"reflect"
	"strings"
	"testing"
)

func mustParse(t *testing.T, document string) *File {
	t.Helper()
	file, err := Parse([]byte(document))
	if err != nil {
		t.Fatalf("Parse:\n%v", err)
	}
	return file
}

func TestExtendsMergesMappingsAndReplacesTheRest(t *testing.T) {
	file := mustParse(t, `
agents:
  .base:
    harness: claude-code
    model: claude-sonnet-5-5
    workspaces: [repo, docs]
    env: { A: "1", B: "2" }
    settings:
      permissions: { defaultMode: auto, allow: [Read] }
      theme: dark
  coder:
    extends: .base
    workspaces: [repo]
    env: { B: "3", C: "4" }
    settings:
      permissions: { allow: [Bash] }
workspaces:
  repo: {}
  docs: {}
`)
	coder, ok := file.Agents["coder"]
	if !ok {
		t.Fatalf("no coder in %v", file.Agents)
	}
	if coder.Harness != "claude-code" || coder.Model != "claude-sonnet-5-5" {
		t.Errorf("scalars not inherited: %+v", coder)
	}
	if !reflect.DeepEqual(coder.Workspaces, []string{"repo"}) {
		t.Errorf("a sequence replaces: workspaces = %v", coder.Workspaces)
	}
	if !reflect.DeepEqual(coder.Env, map[string]string{"A": "1", "B": "3", "C": "4"}) {
		t.Errorf("a mapping merges: env = %v", coder.Env)
	}
	want := map[string]any{"permissions": map[string]any{"defaultMode": "auto", "allow": []any{"Bash"}}, "theme": "dark"}
	if !reflect.DeepEqual(map[string]any(coder.Settings), want) {
		t.Errorf("settings merge at every depth: %v, want %v", coder.Settings, want)
	}
}

func TestHiddenEntriesAreGoneAfterParse(t *testing.T) {
	file := mustParse(t, `
workspaces:
  .shared: { git: { url: "https://example.com/r.git" } }
  repo: { extends: .shared }
agents:
  .base: { harness: custom, image: x }
  a: { extends: .base, workspaces: [repo] }
jobs:
  .base: { image: alpine }
  lint: { extends: .base }
`)
	for name := range file.Agents {
		if strings.HasPrefix(name, ".") {
			t.Errorf("hidden agent %q left", name)
		}
	}
	if len(file.Agents) != 1 || len(file.Workspaces) != 1 || len(file.Jobs) != 1 {
		t.Errorf("agents %v, workspaces %v, jobs %v", file.Agents, file.Workspaces, file.Jobs)
	}
	if file.Jobs["lint"].Image != "alpine" || file.Agents["a"].Image != "x" {
		t.Errorf("not inherited: %+v %+v", file.Jobs["lint"], file.Agents["a"])
	}
}

func TestExtendsChainsAndConcreteParents(t *testing.T) {
	file := mustParse(t, `
agents:
  .base: { harness: custom, image: x, env: { A: "1" } }
  mid: { extends: .base, image: y, env: { B: "2" } }
  leaf: { extends: mid, env: { C: "3" } }
`)
	leaf := file.Agents["leaf"]
	if leaf.Image != "y" || !reflect.DeepEqual(leaf.Env, map[string]string{"A": "1", "B": "2", "C": "3"}) {
		t.Errorf("leaf = %+v", leaf)
	}
	if file.Agents["mid"].Image != "y" {
		t.Errorf("mid = %+v", file.Agents["mid"])
	}
}

func TestNullRemovesAnInheritedKey(t *testing.T) {
	file := mustParse(t, `
agents:
  .base:
    harness: custom
    image: x
    model: m
    env: { A: "1", B: "2" }
    settings: { theme: dark, keep: 1 }
  a:
    extends: .base
    model: null
    env: { A: null }
    settings: { theme: ~ }
`)
	a := file.Agents["a"]
	if a.Model != "" {
		t.Errorf("model = %q, want removed", a.Model)
	}
	if !reflect.DeepEqual(a.Env, map[string]string{"B": "2"}) {
		t.Errorf("env = %v", a.Env)
	}
	if _, ok := a.Settings["theme"]; ok || len(a.Settings) != 1 {
		t.Errorf("settings = %v: a null removes the key, it is never handed to the harness", a.Settings)
	}
}

func TestExtendsWorksThroughAliases(t *testing.T) {
	file := mustParse(t, `
agents:
  .base: &base { harness: custom, image: x, env: { A: "1" } }
  a: { extends: .base, env: { B: "2" } }
  b: *base
`)
	if !reflect.DeepEqual(file.Agents["a"].Env, map[string]string{"A": "1", "B": "2"}) || file.Agents["b"].Image != "x" {
		t.Errorf("agents = %+v", file.Agents)
	}
	if file.Agents["b"].Env["B"] != "" {
		t.Errorf("merging into a changed the anchor: %v", file.Agents["b"].Env)
	}
}

func TestExtendsRejects(t *testing.T) {
	custom := "harness: custom, image: x"
	cases := []struct{ name, yaml, want string }{
		{"unknown parent", "agents:\n  a: { " + custom + ", extends: coderr }\n  coder: { " + custom + " }\n",
			`egzo.yaml:2:44: agents.a: extends "coderr", which is not an agent (did you mean "coder"?)`},
		{"cycle", "agents:\n  a: { extends: b }\n  b: { extends: a }\n", `egzo.yaml:3:17: agents.b: extends makes a cycle: a -> b -> a`},
		{"itself", "jobs:\n  a: { image: x, extends: a }\n", `egzo.yaml:2:27: jobs.a: extends makes a cycle: a -> a`},
		{"a list", "agents:\n  .x: { " + custom + " }\n  a: { extends: [.x] }\n", `egzo.yaml:3:17: agents.a: extends names another agent of agents`},
		{"another section", "workspaces:\n  w: {}\nagents:\n  a: { " + custom + ", extends: w }\n", `extends "w", which is not an agent`},
		{"bad hidden name", "workspaces:\n  .Base: {}\n", `egzo.yaml:2:3: workspaces: ".Base": a hidden workspace is a dot and a name`},
		{"a dot alone", "workspaces:\n  '.': {}\n", `a hidden workspace is a dot and a name`},
		{"dot dot", "workspaces:\n  '..': {}\n", `a hidden workspace is a dot and a name`},
		{"hidden workspace mounted", "workspaces:\n  .w: {}\nagents:\n  a: { " + custom + ", workspaces: [.w:ro] }\n",
			`egzo.yaml:4:48: agents.a.workspaces: ".w" is a hidden workspace: it can only be extended, and is never used itself`},
		{"hidden agent spawned", "agents:\n  .b: { " + custom + " }\n  a: { " + custom + ", spawns: [.b] }\n", `agents.a.spawns: ".b" is a hidden agent`},
		{"hidden job requested", "jobs:\n  .j: { image: x }\nagents:\n  a: { " + custom + ", jobs: [.j] }\n", `agents.a.jobs: ".j" is a hidden job`},
		{"unknown key in a hidden entry", "agents:\n  .b: { " + custom + ", bogus: 1 }\n", `egzo.yaml:2:36: agents..b: unknown key "bogus"`},
		{"wrong type in a hidden entry", "agents:\n  .b: { " + custom + ", spawns: 1 }\n", `egzo.yaml:2: cannot unmarshal`},
		{"inherited unknown key", "agents:\n  .b: { " + custom + ", bogus: 1 }\n  a: { extends: .b }\n", `unknown key "bogus"`},
		{"old extend on an egress profile", "egress:\n  a: { extend: default }\n", `egzo.yaml:2:8: egress.a: extend: was renamed extends:`},
		{"old extend on a service", "egress:\n  default:\n    services:\n      c: { extend: claude, credential: { method: oauth } }\n", `extend: was renamed extends:`},
		{"old extend on an agent", "agents:\n  a: { " + custom + ", extend: b }\n", `agents.a: extend: was renamed extends:`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Parse(%q) = %v, want an error with %q", c.yaml, err, c.want)
			}
		})
	}
}

func TestAKeyAHiddenEntryGivesIsReportedOnce(t *testing.T) {
	_, err := Parse([]byte("agents:\n  .b: { harness: custom, bogus: 1 }\n  a: { extends: .b }\n  c: { extends: .b }\n"))
	if err == nil || len(err.(Errors)) != 1 {
		t.Errorf("Parse = %v, want one error", err)
	}
}
