// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestReservedAndMalformedNames(t *testing.T) {
	custom := "{ harness: custom, image: x }"
	cases := []struct{ name, yaml, want string }{
		{"agent control", "agents:\n  control: " + custom + "\n", "reserved"},
		{"agent proxy", "agents:\n  proxy: " + custom + "\n", "reserved"},
		{"agent prep", "agents:\n  prep: " + custom + "\n", "reserved"},
		{"agent link", "agents:\n  link: " + custom + "\n", "reserved"},
		{"agent with a space", "agents:\n  'my agent': " + custom + "\n", "lowercase"},
		{"agent in capitals", "agents:\n  Coder: " + custom + "\n", "lowercase"},
		{"agent too long", "agents:\n  " + strings.Repeat("a", 64) + ": " + custom + "\n", "lowercase"},
		{"workspace dotdot", "workspaces:\n  '..': {}\n", "lowercase"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, t.TempDir(), c.yaml, c.want) })
	}
	t.Run("a -home workspace without such an agent is fine", func(t *testing.T) {
		mustResolve(t, t.TempDir(), "workspaces:\n  data-home: {}\n")
	})
}

func TestInstanceNames(t *testing.T) {
	templates := []string{"coder", "reviewer"}
	for _, name := range []string{"issue-412", "coder-1", "a", "pr_88", "x" + strings.Repeat("y", 62)} {
		if err := CheckInstanceName(name, templates); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for name, want := range map[string]string{
		"":                            "invalid instance name",
		"Issue":                       "invalid instance name",
		"-x":                          "invalid instance name",
		"a/b":                         "invalid instance name",
		"x" + strings.Repeat("y", 63): "invalid instance name",
		"coder":                       "name of a template",
		"control":                     "reserved",
		"proxy":                       "reserved",
		"prep":                        "reserved",
		"link":                        "reserved",
		"control-1":                   "name of a sidecar",
		"proxy-1":                     "name of a sidecar",
		"link-1":                      "name of a sidecar",
		"coder-home":                  "-home",
		"egress":                      "proxy's",
	} {
		err := CheckInstanceName(name, templates)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want it to mention %q", name, err, want)
		}
	}
}

func TestEnvOwnedByEgzoCannotBeOverridden(t *testing.T) {
	for _, key := range []string{"EGZO_TOKEN", "EGZO_ANYTHING", "HTTPS_PROXY", "https_proxy", "No_Proxy", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS"} {
		t.Run(key, func(t *testing.T) {
			wantProblems(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, env: { "+key+": v } }\n", key)
		})
	}
	mustResolve(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, env: { FOO: v, EGZOISH: v } }\n")
}

func TestGitSourceRules(t *testing.T) {
	ws := func(git string) string { return "workspaces:\n  w: { git: " + git + " }\n" }
	t.Run("credentials are refused and never repeated", func(t *testing.T) {
		_, _, err := resolve(t, t.TempDir(), ws("{ url: 'https://bob:hunter2secret@host/o/r.git' }"))
		if err == nil || !strings.Contains(err.Error(), "credentials") {
			t.Fatalf("error = %v", err)
		}
		if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "bob") {
			t.Errorf("the error repeats the credential: %v", err)
		}
	})
	t.Run("a token as the user name is a credential too", func(t *testing.T) {
		wantProblems(t, t.TempDir(), ws("{ url: 'https://ghp_x@host/o/r.git' }"), "credentials")
	})
	t.Run("a non-https url does not leak userinfo either", func(t *testing.T) {
		_, _, err := resolve(t, t.TempDir(), ws("{ url: 'http://bob:pw123@host/o/r.git' }"))
		if err == nil || strings.Contains(err.Error(), "pw123") {
			t.Fatalf("error = %v", err)
		}
	})
	for _, branch := range []string{"--detach", "-x", "a b", "a..b", "x~1", "x^", "x:y", "x?", "x*", "x[", "a\\\\b", "a.lock", "a/", "/a", "a//b", "a@{b", "@", "a/.b", "a/b.lock/c", "a."} {
		t.Run("bad branch "+branch, func(t *testing.T) {
			wantProblems(t, t.TempDir(), ws("{ url: 'https://h/o/r', branch: \""+branch+"\" }"), "not a valid git branch")
		})
	}
	for _, branch := range []string{"main", "release/1.2", "feature/x_y-z", "v1.0.0", "ünï"} {
		t.Run("good branch "+branch, func(t *testing.T) {
			mustResolve(t, t.TempDir(), ws("{ url: 'https://h/o/r', branch: \""+branch+"\" }"))
		})
	}
}

func TestResourcesAreValidatedWhenTheFileIsRead(t *testing.T) {
	cases := []struct{ resources, want string }{
		{"{ cpus: -1 }", "resources.cpus"},
		{"{ memory: lots }", "resources.memory"},
		{"{ memory: -4g }", "resources.memory"},
	}
	for _, c := range cases {
		wantProblems(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, resources: "+c.resources+" }\n", c.want)
	}
	mustResolve(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, resources: { cpus: 1.5, memory: 512m } }\n")
}

func TestWorkdirCannotClimbOut(t *testing.T) {
	yaml := func(workdir string) string {
		return "workspaces:\n  repo: {}\nagents:\n  a: { harness: custom, image: x, workspaces: [repo], workdir: '" + workdir + "' }\n"
	}
	wantProblems(t, t.TempDir(), yaml("repo/../../etc"), "workdir")
	wantProblems(t, t.TempDir(), yaml("../x"), "workdir")
	resolved, _ := mustResolve(t, t.TempDir(), yaml("repo/sub/./dir"))
	if got := resolved.Agents["a"].Workdir; got != "/workspace/repo/sub/dir" {
		t.Errorf("workdir = %q", got)
	}
}

func TestAWorkspaceHasNoPathAndTheErrorSaysWhatToDo(t *testing.T) {
	_, err := Parse([]byte("workspaces:\n  docs:\n    path: ./docs\n"))
	if err == nil || !strings.Contains(err.Error(), `workspaces.docs: unknown key "path"`) || !strings.Contains(err.Error(), "PROJECT_ws.docs") {
		t.Errorf("err = %v", err)
	}
}

func TestAPromptOver64KBIsRefused(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "big.md"), make([]byte, MaxPromptBytes+1), 0o644)
	wantProblems(t, dir, "agents:\n  a: { harness: custom, image: x, prompt: ./big.md }\n", "64 KB")
	os.WriteFile(filepath.Join(dir, "big.md"), make([]byte, MaxPromptBytes), 0o644)
	mustResolve(t, dir, "agents:\n  a: { harness: custom, image: x, prompt: ./big.md }\n")
}

func TestHostsAreNormalised(t *testing.T) {
	resolved, warnings := mustResolve(t, t.TempDir(), `
egress:
  default:
    allow: [Platform.Claude.COM., "*.PyPI.org"]
    services:
      mine: { hosts: [API.Example.com.], inject: { header: x-key }, credential: env/K }
agents:
  a: { harness: claude-code }
`)
	profile := resolved.Egress["default"]
	if got := strings.Join(profile.Allow, ","); got != "platform.claude.com,*.pypi.org" {
		t.Errorf("allow = %s", got)
	}
	if got := profile.Services["mine"].Hosts[0]; got != "api.example.com" {
		t.Errorf("service host = %s", got)
	}
	_ = warnings
}

func TestASecretCannotBeBoundToAServiceThatInjectsNothing(t *testing.T) {
	wantProblems(t, t.TempDir(), `
egress:
  base: { services: { plain: { hosts: [example.com] } } }
  child: { extend: base, services: { plain: env/K } }
`, "neither inject nor placeholder")
}

func TestUsersIsAnUnknownKeyButAFineName(t *testing.T) {
	for _, ok := range []string{
		"workspaces:\n  users: {}\n",
		"agents:\n  a: { harness: custom, image: x, env: { users: '4' } }\n",
		"vaults:\n  users: { backend: pass }\n",
	} {
		if _, err := Parse([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"users: {}\n",
		"agents:\n  a:\n    users: []\n",
		"egress:\n  p:\n    users: []\n",
		"vaults:\n  v:\n    users: []\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), `unknown key "users"`) {
			t.Errorf("%q: error = %v", bad, err)
		}
	}
}

func TestSettingsThatDoNothingAreRejected(t *testing.T) {
	for _, bad := range []string{
		"proxy: { audit: false }\n",
		"control: { tools: [status] }\n",
		"agents:\n  a: { harness: custom, image: x, tools: [control] }\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	resolved, _ := mustResolve(t, t.TempDir(), "proxy: { image: r/e:1 }\n")
	if resolved.Proxy == nil || resolved.Proxy.Image != "r/e:1" {
		t.Errorf("proxy = %+v", resolved.Proxy)
	}
	if resolved, _ := mustResolve(t, t.TempDir(), "{}\n"); resolved.Proxy != nil {
		t.Errorf("proxy = %+v, want nil when the file says nothing", resolved.Proxy)
	}
}

func TestOpenCodeWithASubscriptionTokenIsWarnedAbout(t *testing.T) {
	yaml := func(service, harness string) string {
		return "egress:\n  default:\n    allow: [models.opencode.ai]\n    services:\n      " + service + ": env/K\nagents:\n  a: { harness: " + harness + " }\n"
	}
	_, warnings := mustResolve(t, t.TempDir(), yaml("anthropic-oauth", "opencode"))
	found := false
	for _, w := range warnings {
		found = found || strings.Contains(w, "opencode") && strings.Contains(w, "bearer")
	}
	if !found {
		t.Errorf("warnings = %q", warnings)
	}
	_, warnings = mustResolve(t, t.TempDir(), yaml("anthropic", "opencode"))
	for _, w := range warnings {
		if strings.Contains(w, "bearer") {
			t.Errorf("an API key was flagged: %q", w)
		}
	}
	_, warnings = mustResolve(t, t.TempDir(), yaml("anthropic-oauth", "claude-code"))
	for _, w := range warnings {
		if strings.Contains(w, "bearer") {
			t.Errorf("claude-code takes a subscription token: %q", w)
		}
	}
}

func TestCapabilitiesAreDroppedUnlessTheFileSaysNot(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x }\n  b: { harness: custom, image: x, drop_capabilities: false }\n  c: { harness: custom, image: x, drop_capabilities: true }\n")
	for name, keep := range map[string]bool{"a": false, "b": true, "c": false} {
		if got := resolved.Agents[name].KeepCapabilities; got != keep {
			t.Errorf("%s: keeps its capabilities: %v, want %v", name, got, keep)
		}
		out, err := yaml.Marshal(resolved.Agents[name])
		if err != nil || !strings.Contains(string(out), fmt.Sprintf("drop_capabilities: %v", !keep)) {
			t.Errorf("%s: the resolved form says\n%s(%v)", name, out, err)
		}
	}
}

func TestCapAddTakesCapabilityNamesAndSecurityOptOnlyWhatDockerInsideNeeds(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, drop_capabilities: false, cap_add: [SYS_ADMIN, cap_net_admin], "+
		"security_opt: [seccomp=unconfined, apparmor=unconfined, systempaths=unconfined] }\n")
	if a := resolved.Agents["a"]; strings.Join(a.CapAdd, ",") != "SYS_ADMIN,NET_ADMIN" || len(a.SecurityOpt) != 3 || !a.KeepCapabilities {
		t.Errorf("resolved: %+v", a)
	}
	wantProblems(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, drop_capabilities: false, cap_add: [sys admin], security_opt: [label=disable, seccomp=/x.json] }\n",
		`cap_add "sys admin" is not a capability name`, `security_opt "label=disable": egzo takes only these`, `security_opt "seccomp=/x.json"`)
	wantProblems(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, cap_add: [SYS_ADMIN] }\n", "cap_add needs drop_capabilities: false")
	wantProblems(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, drop_capabilities: true, cap_add: [SYS_ADMIN] }\n", "cap_add needs drop_capabilities: false")
}

func TestATemplateSpawnsOnlyTemplatesOfTheProjectOrItself(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), "agents:\n  lead: { harness: custom, image: x, spawns: [self, coder] }\n  coder: { harness: custom, image: x }\n")
	if got := resolved.Agents["lead"].Spawns; strings.Join(got, ",") != "self,coder" || resolved.Agents["coder"].Spawns != nil {
		t.Errorf("spawns = %v, %v", got, resolved.Agents["coder"].Spawns)
	}
	wantProblems(t, t.TempDir(), "agents:\n  lead: { harness: custom, image: x, spawns: [ghost, self, self] }\n",
		`agent "lead": spawns "ghost", which is not a template of this project`, `agent "lead": spawns "self" twice`)
}

func TestARuntimeIsANameOrAMappingAndItsDiskASize(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, runtime: kata }\n  b: { harness: custom, image: x, runtime: { name: kata-fc, disk: 8GB } }\n  c: { harness: custom, image: x }\n")
	if r := resolved.Agents["a"].Runtime; r == nil || *r != (Runtime{Name: "kata"}) {
		t.Errorf("a: %+v", r)
	}
	if r := resolved.Agents["b"].Runtime; r == nil || *r != (Runtime{Name: "kata-fc", Disk: "8GB"}) {
		t.Errorf("b: %+v", r)
	}
	if r := resolved.Agents["c"].Runtime; r != nil {
		t.Errorf("c: %+v, want the engine's default", r)
	}
	wantProblems(t, t.TempDir(), "agents:\n  a: { harness: custom, image: x, runtime: { disk: 8GB } }\n  b: { harness: custom, image: x, runtime: { name: kata, disk: big } }\n",
		`agent "a": runtime needs the name`, `agent "b": runtime disk "big" is not a size`)
}
