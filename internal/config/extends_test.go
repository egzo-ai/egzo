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

func TestExtendsMergesLikeCompose(t *testing.T) {
	file := mustParse(t, `
agents:
  .base:
    harness: claude-code
    model: claude-sonnet-5-5
    workspaces: [repo, docs]
    env: { A: "1", B: "2" }
    settings:
      permissions: { defaultMode: auto, allow: [Read, Edit] }
      hooks: [{ a: x }]
      theme: dark
  coder:
    extends: .base
    model: claude-opus-5-5
    workspaces: [docs, work]
    env: { B: "3", C: "4" }
    settings:
      permissions: { allow: [Bash, Read] }
      hooks: [{ a: x }, { a: y }]
workspaces:
  repo: {}
  docs: {}
  work: {}
`)
	coder, ok := file.Agents["coder"]
	if !ok {
		t.Fatalf("no coder in %v", file.Agents)
	}
	if coder.Harness != "claude-code" || coder.Model != "claude-opus-5-5" {
		t.Errorf("a scalar is inherited or replaced: %+v", coder)
	}
	if !reflect.DeepEqual(coder.Workspaces, []string{"repo", "docs", "work"}) {
		t.Errorf("lists combine, the parent's first, without duplicates: workspaces = %v", coder.Workspaces)
	}
	if !reflect.DeepEqual(coder.Env, map[string]string{"A": "1", "B": "3", "C": "4"}) {
		t.Errorf("a mapping merges: env = %v", coder.Env)
	}
	want := map[string]any{
		"permissions": map[string]any{"defaultMode": "auto", "allow": []any{"Read", "Edit", "Bash"}},
		"hooks":       []any{map[string]any{"a": "x"}, map[string]any{"a": "y"}},
		"theme":       "dark",
	}
	if !reflect.DeepEqual(map[string]any(coder.Settings), want) {
		t.Errorf("settings merge at every depth, objects in a list compared whole: %v, want %v", coder.Settings, want)
	}
}

func TestOverrideReplacesAndResetRemoves(t *testing.T) {
	file := mustParse(t, `
agents:
  .base:
    harness: custom
    image: x
    model: m
    cap_add: [NET_ADMIN, SYS_PTRACE]
    env: { A: "1", B: "2" }
    settings: { theme: dark, keep: k, permissions: { allow: [Read] } }
  a:
    extends: .base
    model: !reset
    cap_add: !override [SYS_ADMIN]
    env: !override { C: "3" }
    settings: { theme: !reset null, permissions: { allow: !override [Bash] } }
  b:
    extends: .base
    env: { A: null }
`)
	a := file.Agents["a"]
	if a.Model != "" {
		t.Errorf("model = %q, want removed", a.Model)
	}
	if !reflect.DeepEqual(a.CapAdd, []string{"SYS_ADMIN"}) || !reflect.DeepEqual(a.Env, map[string]string{"C": "3"}) {
		t.Errorf("!override replaces: cap_add %v, env %v", a.CapAdd, a.Env)
	}
	want := map[string]any{"keep": "k", "permissions": map[string]any{"allow": []any{"Bash"}}}
	if !reflect.DeepEqual(map[string]any(a.Settings), want) {
		t.Errorf("settings = %v, want %v", a.Settings, want)
	}
	if env := file.Agents["b"].Env; len(env) != 2 || env["A"] != "" {
		t.Errorf("a null is a value, not a removal: env = %v", env)
	}
}

func TestEgressProfilesExtendWithTheSameMerge(t *testing.T) {
	file := mustParse(t, `
egress:
  .base:
    allow: [a.com, b.com]
    services:
      api: { hosts: [api.com], placeholder: K, headers: [X], credential: env/A }
  default: { extends: .base }
  tight:
    extends: .base
    allow: [b.com, c.com]
    services:
      api: { credential: env/B }
  own:
    extends: .base
    services:
      api: !override { hosts: [other.com], placeholder: K, headers: [X], credential: env/C }
`)
	if _, ok := file.Egress[".base"]; ok {
		t.Error("a hidden profile is left")
	}
	tight := file.Egress["tight"]
	if !reflect.DeepEqual(tight.Allow, []string{"a.com", "b.com", "c.com"}) {
		t.Errorf("allow = %v", tight.Allow)
	}
	if api := tight.Services["api"].Def; api == nil || !reflect.DeepEqual(api.Hosts, []string{"api.com"}) || api.Credential.Secret != "env/B" {
		t.Errorf("api = %+v", tight.Services["api"])
	}
	if api := file.Egress["own"].Services["api"].Def; api == nil || !reflect.DeepEqual(api.Hosts, []string{"other.com"}) {
		t.Errorf("!override replaced nothing: %+v", api)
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
		{"string over an inherited service", "egress:\n  b: { services: { s: { hosts: [a.com] } } }\n  c: { extends: b, services: { s: env/K } }\n",
			`egzo.yaml:3:35: egress.c.services.s: a single value cannot merge with the mapping it inherits: write !override before it to replace it, or { credential: env/K } to change only its credential`},
		{"list over a mapping", "agents:\n  .b: { " + custom + ", env: { A: x } }\n  a: { extends: .b, env: [A] }\n", `agents.a.env: a list cannot merge with the mapping it inherits`},
		{"override without extends", "agents:\n  a: { " + custom + ", cap_add: !override [X] }\n", `egzo.yaml:2:44: agents.a.cap_add: !override is only for a key an entry inherits through extends:`},
		{"reset of a key not inherited", "agents:\n  .b: { " + custom + " }\n  a: { extends: .b, model: !reset }\n", `agents.a.model: !reset is only for a key an entry inherits`},
		{"tag inside an override", "agents:\n  .b: { " + custom + ", env: { A: x } }\n  a: { extends: .b, env: !override { A: !reset } }\n", `agents.a.env.A: !reset is only for`},
		{"tag outside the sections", "secret_key: !override main/k\n", `secret_key: !override is only for`},
		{"another tag", "agents:\n  .b: { " + custom + " }\n  a: { extends: .b, model: !merge x }\n", `agents.a.model: unknown tag !merge: the file takes only !override and !reset`},
		{"YAML's tag for a merge key", "agents:\n  .b: { " + custom + " }\n  a: { extends: .b, model: !!override x }\n", `agents.a.model: unknown tag !!override`},
		{"a YAML tag that is not a core one", "agents:\n  a: { " + custom + ", model: !!foo x }\n", `unknown tag !!foo`},
		{"a verbatim tag", "agents:\n  a: { " + custom + ", model: !<foo> x }\n", `unknown tag foo`},
		{"a tag on the entry itself", "agents:\n  .b: { " + custom + " }\n  a: !override { extends: .b, model: m }\n",
			`egzo.yaml:3:6: agents.a: !override is only for a key an entry inherits through extends:`},
		{"extends written twice", "agents:\n  .b: { " + custom + " }\n  .c: { " + custom + " }\n  a: { extends: .b, extends: .c }\n",
			`egzo.yaml:4:21: agents.a: mapping key "extends" already defined at line 4`},
		{"a hidden entry written twice", "agents:\n  .b: { " + custom + " }\n  .b: { " + custom + " }\n",
			`egzo.yaml:3:3: agents: mapping key ".b" already defined at line 2`},
		{"a key written twice in an extending entry", "agents:\n  .b: { " + custom + " }\n  a: { extends: .b, model: m, model: n }\n",
			`egzo.yaml:3:31: agents.a: mapping key "model" already defined at line 3`},
		{"a key written twice in a merged mapping", "agents:\n  .b: { " + custom + ", env: { A: x } }\n  a: { extends: .b, env: { A: y, A: z } }\n",
			`egzo.yaml:3:34: agents.a.env: mapping key "A" already defined at line 3`},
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

func TestCoreTagsAreFine(t *testing.T) {
	mustParse(t, "agents:\n  a: { harness: custom, image: !!str x, env: !!map { A: !!str 1 }, cap_add: !!seq [] }\n")
}

func TestTwoProblemsOnOneNodeAreBothReported(t *testing.T) {
	_, err := Parse([]byte("agents:\n  .b: { harness: custom, env: { A: x } }\n  a: { extends: .b, env: !foo [A] }\n"))
	if err == nil || len(err.(Errors)) != 2 || !strings.Contains(err.Error(), "a list cannot merge") || !strings.Contains(err.Error(), "unknown tag !foo") {
		t.Errorf("Parse = %v, want the conflict and the tag", err)
	}
}

func TestADuplicateExtendsIsReportedOnce(t *testing.T) {
	_, err := Parse([]byte("agents:\n  .b: { harness: custom }\n  .c: { harness: custom }\n  a: { extends: .b, extends: .c }\n"))
	if err == nil || len(err.(Errors)) != 1 || !strings.Contains(err.Error(), `mapping key "extends" already defined`) {
		t.Errorf("Parse = %v, want only the duplicate reported", err)
	}
}

func TestAColonCutsOnlyAWorkspaceReference(t *testing.T) {
	mustParse(t, "agents:\n  .b: { harness: custom }\n  a: { harness: custom, image: x, spawns: [.b:x] }\n")
	if _, err := Parse([]byte("agents:\n  a: { harness: custom, image: x, spawns: {x: 1} }\n")); err != nil && strings.Contains(err.Error(), "hidden") {
		t.Errorf("a list reference that is not a list: %v", err)
	}
}
