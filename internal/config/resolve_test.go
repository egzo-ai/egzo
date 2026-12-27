// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/harness"
)

// resolve parses and resolves a project file in dir, the way the CLI does. A file that names no secret key gets
// one, in a vault of its own, so a test is about what it says.
func resolve(t *testing.T, dir, yaml string) (*Resolved, []string, error) {
	t.Helper()
	file, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if file.SecretKey == "" {
		file.SecretKey = "env/KEY"
	}
	return Resolve(file, "proj", dir)
}

func TestTheSecretKeyIsRequiredAndTheErrorSaysHowToMakeOneInTheFilesVault(t *testing.T) {
	cases := map[string]string{
		"vaults:\n  b: { backend: pass }\negress: { default: { services: { anthropic: env/K } } }\n": "openssl rand -hex 32 | pass insert --multiline egzo/proj-key\n  secret_key: b/egzo/proj-key",
		"egress: { default: { services: { anthropic: env/K } } }\n":                                  "export EGZO_PROJECT_SECRET_KEY=$(openssl rand -hex 32)\n  secret_key: env/EGZO_PROJECT_SECRET_KEY",
		"{}\n": "main: { backend: pass }",
	}
	for yaml, want := range cases {
		file, err := Parse([]byte(yaml))
		if err != nil {
			t.Fatal(err)
		}
		resolved, _, err := Resolve(file, "proj", t.TempDir())
		if err != nil {
			t.Fatalf("a file without a secret key resolves, for the commands that do not need it: %v", err)
		}
		if missing := resolved.MissingSecretKey(); !strings.Contains(missing, "secret_key is required") || !strings.Contains(missing, want) {
			t.Errorf("%q: %q, want %q", yaml, missing, want)
		}
	}
	resolved, _ := mustResolve(t, t.TempDir(), "secret_key: v/egzo/k\nvaults:\n  v: { backend: pass }\n")
	if resolved.SecretKey != "v/egzo/k" || resolved.Secrets["v/egzo/k"] != (SecretRef{Vault: "v", Name: "egzo/k", Backend: "pass"}) {
		t.Errorf("secret key %q, secrets %v", resolved.SecretKey, resolved.Secrets)
	}
	wantProblems(t, t.TempDir(), "secret_key: ghost/k\n", `secret_key: secret reference "ghost/k" names unknown vault "ghost"`)
}

func mustResolve(t *testing.T, dir, yaml string) (*Resolved, []string) {
	t.Helper()
	resolved, warnings, err := resolve(t, dir, yaml)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return resolved, warnings
}

// wantProblems asserts that resolution fails and that every fragment appears in the report.
func wantProblems(t *testing.T, dir, yaml string, fragments ...string) {
	t.Helper()
	_, _, err := resolve(t, dir, yaml)
	if err == nil {
		t.Fatalf("Resolve accepted the file, want problems %q", fragments)
	}
	for _, fragment := range fragments {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("error %q does not contain %q", err, fragment)
		}
	}
}

func TestResolveAppliesDefaults(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  default: { allow: [api.anthropic.com] }
agents:
  coder: { harness: claude-code }
`)
	agent := resolved.Agents["coder"]
	if agent.Settings != nil {
		t.Errorf("settings = %v, want none", agent.Settings)
	}
	if agent.Egress != "default" {
		t.Errorf("egress = %q, want default", agent.Egress)
	}
	if agent.Workdir != WorkspaceRoot {
		t.Errorf("workdir = %q, want %s", agent.Workdir, WorkspaceRoot)
	}
	if len(agent.Workspaces) != 0 {
		t.Errorf("workspaces = %v, want none", agent.Workspaces)
	}
	if resolved.Name != "proj" {
		t.Errorf("name = %q", resolved.Name)
	}
}

func TestResolveEmptyProjectDeniesEverything(t *testing.T) {
	resolved, warnings := mustResolve(t, t.TempDir(), "")
	profile, ok := resolved.Egress["default"]
	if !ok {
		t.Fatal("no default profile")
	}
	if len(profile.Allow) != 0 || len(profile.Services) != 0 {
		t.Errorf("default profile = %+v, want empty", profile)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v", warnings)
	}
}

func TestResolveVersion(t *testing.T) {
	for _, version := range []string{"", "version: 1\n"} {
		if _, _, err := resolve(t, t.TempDir(), version); err != nil {
			t.Errorf("%q rejected: %v", version, err)
		}
	}
	wantProblems(t, t.TempDir(), "version: 2\n", "unsupported version 2")
}

func TestResolveReportsEveryProblemAtOnce(t *testing.T) {
	_, _, err := resolve(t, t.TempDir(), `
agents:
  a: { harness: nope }
  b: { harness: claude-code, settings: { hooks: {}, model: x } }
`)
	if err == nil {
		t.Fatal("expected problems")
	}
	if n := len(strings.Split(err.Error(), "\n")); n < 3 {
		t.Errorf("got %d problems, want them all reported:\n%v", n, err)
	}
}

func TestResolveAgentValidation(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       []string
	}{
		{"harness is required", "agents:\n  a: {}\n", []string{"harness is required"}},
		{"unknown harness", "agents:\n  a: { harness: gpt }\n", []string{`unknown harness "gpt"`}},
		{"custom needs an image", "agents:\n  a: { harness: custom }\n", []string{"custom harness needs an image"}},
		{"agent names cannot contain a slash", "agents:\n  a/b: { harness: custom, image: x }\n", []string{"a name is 1 to 63 lowercase"}},
		{"unknown egress profile", "agents:\n  a: { harness: custom, image: x, egress: nowhere }\n", []string{`egress profile "nowhere" is not defined`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, t.TempDir(), c.yaml, c.want...) })
	}
}

func TestResolveAcceptsEveryHarness(t *testing.T) {
	for _, harness := range HarnessNames() {
		yaml := "agents:\n  a: { harness: " + harness + ", image: img }\n"
		if _, _, err := resolve(t, t.TempDir(), yaml); err != nil {
			t.Errorf("harness %s: %v", harness, err)
		}
	}
}

func TestResolveCarriesSettingsVerbatimAsJSONValues(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
agents:
  coder:
    harness: claude-code
    settings:
      permissions: { defaultMode: bypassPermissions, allow: [Bash, Read] }
      skipDangerousModePermissionPrompt: true
      cleanupPeriodDays: 30
      ratio: 0.5
      version: 1.0
      big: 1e3
      mask: 0x1F
      since: 2026-12-23
      "1": one
      nothing: null
`)
	got, err := json.Marshal(resolved.Agents["coder"].Settings)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"1":"one","big":1000.0,"cleanupPeriodDays":30,"mask":31,"nothing":null,"permissions":{"allow":["Bash","Read"],"defaultMode":"bypassPermissions"},` +
		`"ratio":0.5,"since":"2026-12-23","skipDangerousModePermissionPrompt":true,"version":1.0}`
	if string(got) != want {
		t.Errorf("settings = %s\nwant %s", got, want)
	}
	// what the agent reads back from EGZO_SETTINGS keeps the float a float, for Codex's TOML
	back, err := harness.ParseSettings(string(got))
	if err != nil || back["version"] != json.Number("1.0") {
		t.Errorf("EGZO_SETTINGS read back version = %#v (%v), want 1.0", back["version"], err)
	}
	// the snapshot is YAML: a number stays a number there, a float a float
	snapshot, err := yaml.Marshal(resolved.Agents["coder"].Settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"version: 1.0\n", "cleanupPeriodDays: 30\n", "mask: 31\n"} {
		if !strings.Contains(string(snapshot), line) {
			t.Errorf("snapshot settings have no %q:\n%s", line, snapshot)
		}
	}
}

func TestResolveRefusesSettingsKeysThatAreNotStrings(t *testing.T) {
	for _, key := range []string{"1", "true", "null", "1.5"} {
		t.Run(key, func(t *testing.T) {
			_, err := Parse([]byte("agents:\n  a:\n    harness: claude-code\n    settings:\n      " + key + ": x\n"))
			want := "egzo.yaml:5: settings: key " + key + " is not a string: quote it (\"" + key + "\")"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Parse = %v, want %q", err, want)
			}
		})
	}
}

func TestResolveRefusesSettingsAHarnessCannotTakeOrThatOverrideEgzo(t *testing.T) {
	for _, c := range []struct {
		name, yaml string
		want       []string
	}{
		{"custom", "agents:\n  a: { harness: custom, image: x, settings: { a: 1 } }\n", []string{`agent "a": settings: is for the harnesses egzo configures`, "the custom harness takes none"}},
		{"owned", "agents:\n  a: { harness: claude-code, settings: { hooks: { Stop: [] } } }\n", []string{`agent "a": settings: hooks is set by egzo and cannot be overridden`}},
		{"owned codex", "agents:\n  a: { harness: codex, settings: { mcp_servers: { egzo: { url: x } } } }\n", []string{"settings: mcp_servers.egzo is set by egzo"}},
		{"owned opencode", "agents:\n  a: { harness: opencode, settings: { instructions: [x] } }\n", []string{"settings: instructions is set by egzo"}},
		{"codex null", "agents:\n  a: { harness: codex, settings: { approval_policy: null } }\n", []string{"settings: approval_policy: Codex's config is TOML, which has no null"}},
		{"reserved env", "agents:\n  a: { harness: claude-code, settings: { env: { HTTPS_PROXY: x, EGZO_CONTROL_URL: y, MINE: z } } }\n", []string{
			`agent "a": settings: env.EGZO_CONTROL_URL is set by egzo to wire the agent to its sidecars and cannot be overridden`,
			`agent "a": settings: env.HTTPS_PROXY is set by egzo`}},
		{"reserved codex env", "agents:\n  a: { harness: codex, settings: { shell_environment_policy: { set: { ssl_cert_file: x } } } }\n", []string{
			`agent "a": settings: shell_environment_policy.set.ssl_cert_file is set by egzo`}},
		{"secret value", "agents:\n  a: { harness: claude-code, settings: { env: { X: sk-0123456789abcdef0123 } } }\n", []string{`agent "a": settings: env.X looks like a secret`}},
		{"secret by key", "agents:\n  a: { harness: opencode, settings: { provider: { x: { options: { apiKey: abcdefghijklmnop0123 } } } } }\n", []string{"settings: provider.x.options.apiKey looks like a secret"}},
		{"secret in a list", "agents:\n  a: { harness: codex, settings: { notify: [ghp_0123456789abcdefghij0123] } }\n", []string{"settings: notify[0] looks like a secret"}},
	} {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, t.TempDir(), c.yaml, c.want...) })
	}
}

func TestResolveWarnsWhenTheHarnessCannotReachItsProvider(t *testing.T) {
	_, warnings := mustResolve(t, t.TempDir(), "agents:\n  coder: { harness: claude-code }\n")
	if len(warnings) != 1 || !strings.Contains(warnings[0], "api.anthropic.com") || !strings.Contains(warnings[0], `"coder"`) {
		t.Errorf("warnings = %q", warnings)
	}

	_, warnings = mustResolve(t, t.TempDir(), "agents:\n  coder: { harness: custom, image: x }\n")
	if len(warnings) != 0 {
		t.Errorf("custom harness warned: %q", warnings)
	}

	_, warnings = mustResolve(t, t.TempDir(), `
egress:
  default: { allow: ["*.anthropic.com"] }
agents:
  coder: { harness: claude-code }
`)
	if len(warnings) != 0 {
		t.Errorf("wildcard allow still warned: %q", warnings)
	}

	for _, hosts := range []string{"['*']", "['*.anthropic.com']"} {
		_, warnings = mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      web: { hosts: "+hosts+" }\nagents:\n  coder: { harness: claude-code }\n")
		if len(warnings) != 0 {
			t.Errorf("wildcard service %s still warned: %q", hosts, warnings)
		}
	}
	_, warnings = mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      web: { hosts: ['*.example.com'] }\nagents:\n  coder: { harness: claude-code }\n")
	if len(warnings) != 1 {
		t.Errorf("an unrelated wildcard service silenced the warning: %q", warnings)
	}
}

func TestResolveVaults(t *testing.T) {
	t.Run("a reference declares its secret; the vault lists them sorted", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), `
vaults:
  spare: { backend: pass }
egress:
  default:
    services:
      b: { hosts: [b.example.com], placeholder: VAR_1, headers: [X-Key], credential: env/B }
      a: { hosts: [a.example.com], placeholder: VAR_2, headers: [X-Key], credential: env/A }
  other:
    services:
      again: { hosts: [c.example.com], placeholder: VAR_3, headers: [X-Key], credential: env/A }
`)
		if want := (ResolvedVault{Backend: "env", Secrets: []string{"A", "B", "KEY"}}); !reflect.DeepEqual(resolved.Vaults["env"], want) {
			t.Errorf("vault = %v, want %v", resolved.Vaults["env"], want)
		}
		if want := (SecretRef{Vault: "env", Name: "A", Backend: "env"}); resolved.Secrets["env/A"] != want || len(resolved.Secrets) != 3 {
			t.Errorf("secrets = %v", resolved.Secrets)
		}
		if want := []string{`warning: vault "spare": nothing refers to a secret in it`}; !reflect.DeepEqual(resolved.UnusedVaults(), want) {
			t.Errorf("warnings = %q, want %q", resolved.UnusedVaults(), want)
		}
	})

	vaultCases := []struct {
		name, yaml, want string
	}{
		{"slash in vault name", "vaults:\n  a/b: { backend: pass }\n", "names cannot contain '/'"},
		{"no backend", "vaults:\n  v: {}\n", "backend is required"},
		{"unknown backend", "vaults:\n  v: { backend: vault }\n", `unknown backend "vault" (backends: pass, proton-pass)`},
		{"file is not a backend", "vaults:\n  v: { backend: file }\n", `unknown backend "file" (backends: pass, proton-pass)`},
		{"env is a reserved vault name", "vaults:\n  env: { backend: pass }\n", `vault "env": the name is reserved`},
		{"no declared vault has the env backend", "vaults:\n  v: { backend: env }\n", `vault "v": there is no env backend to declare`},
	}
	for _, c := range vaultCases {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, t.TempDir(), c.yaml, c.want) })
	}

	nameCases := []struct {
		name, backend, secret, want string
	}{
		{"slash in env secret name", "env", "a/b", `"a/b"`},
		{"env secret name with a dash", "env", "MY-TOKEN", `"MY-TOKEN"`},
		{"env secret name with a leading digit", "env", "1TOKEN", `"1TOKEN"`},
		{"absolute pass name", "pass", "/abs", `"/abs"`},
		{"pass name ending in a slash", "pass", "a/", `"a/"`},
		{"empty pass segment", "pass", "a//b", `"a//b"`},
		{"dot pass segment", "pass", "a/./b", `"a/./b"`},
		{"pass name starting with a dash", "pass", "-c", `"-c"`},
		{"pass name that is an option", "pass", "--version", `"--version"`},
		{"pass name with a newline", "pass", "a\\nb", "\"a\\nb\""},
		{"pass name with a NUL", "pass", "a\\0b", "\"a\\x00b\""},
		{"dot dot pass segment", "pass", "../x", `"../x"`},
	}
	for _, c := range nameCases {
		t.Run(c.name, func(t *testing.T) {
			vaults, vault := "vaults:\n  v: { backend: "+c.backend+" }\n", "v"
			if c.backend == EnvBackend {
				vaults, vault = "", EnvVault
			}
			yaml := vaults + "egress:\n  default:\n    services:\n      s: { hosts: [s.example.com], placeholder: VAR_4, headers: [X-Key], credential: \"" + vault + "/" + c.secret + "\" }\n"
			wantProblems(t, t.TempDir(), yaml, c.want)
		})
	}

	t.Run("a reference to an unknown vault names the vaults that exist", func(t *testing.T) {
		wantProblems(t, t.TempDir(), "vaults:\n  a: { backend: pass }\n  b: { backend: pass }\negress:\n  default:\n    services:\n      anthropic: ghost/K\n",
			`names unknown vault "ghost" (vaults: env (the environment), a, b)`)
	})
}

func TestVaultsAreDecodedStrictlyWithPathAndAllProblems(t *testing.T) {
	_, err := Parse([]byte("vaults:\n  main: { backend: pass, bakend: x }\n"))
	if err == nil || !strings.Contains(err.Error(), `vaults.main: unknown key "bakend", did you mean "backend"?`) {
		t.Errorf("unknown option error = %v", err)
	}
	if _, err := Parse([]byte("vaults:\n  main: { backend: pass, backend: pass }\n")); err == nil || !strings.Contains(err.Error(), `mapping key "backend" already defined`) {
		t.Errorf("duplicate key error = %v", err)
	}
	_, err = Parse([]byte("vaults:\n  one: { backend: pass, bad: x }\n  two: { backend: pass, bad2: y }\n"))
	if err == nil || !strings.Contains(err.Error(), `"bad"`) || !strings.Contains(err.Error(), `"bad2"`) {
		t.Errorf("all vault problems error = %v", err)
	}
}

func TestVaultBackendCanBeAYAMLAlias(t *testing.T) {
	const document = "vaults:\n  one:\n    backend: &p pass\n  two:\n    backend: *p\n"
	file, err := Parse([]byte(document))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if file.Vaults["one"].Backend != "pass" || file.Vaults["two"].Backend != "pass" {
		t.Errorf("vaults = %+v", file.Vaults)
	}
	if _, _, err := Resolve(file, "shop", t.TempDir()); err != nil {
		t.Errorf("Resolve: %v", err)
	}
}

func TestProtonPassVaultOptionsAndSecretNames(t *testing.T) {
	share := strings.Repeat("s", 86) + "=="
	t.Run("share_id is decoded into the vault and its secret reference", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), `
vaults:
  main: { backend: proton-pass, share_id: "`+share+`" }
egress:
  default:
    services:
      deploy: { hosts: [api.example.com], placeholder: VAR_1, headers: [X-Key], credential: main/item-id/password }
`)
		if got := resolved.Vaults["main"].Options["share_id"]; got != share {
			t.Errorf("options = %v", resolved.Vaults["main"].Options)
		}
		if ref := resolved.Secrets["main/item-id/password"]; ref.Backend != "proton-pass" || ref.Name != "item-id/password" || ref.Settings == nil {
			t.Errorf("secret ref = %+v", ref)
		}
	})
	for _, c := range []struct {
		name, yaml, want string
	}{
		{"share_id is required", "vaults:\n  main: { backend: proton-pass }\n", "share_id is required"},
		{"share_id has the Proton Pass form", "vaults:\n  main: { backend: proton-pass, share_id: short }\n", "88-character Share ID"},
	} {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, t.TempDir(), c.yaml, c.want) })
	}
	if _, err := Parse([]byte("vaults:\n  main: { backend: proton-pass, share_id: \"" + share + "\", vault: work }\n")); err == nil || !strings.Contains(err.Error(), `unknown key "vault"`) {
		t.Errorf("unknown option error = %v", err)
	}
	for _, c := range []struct {
		name, ref, want string
	}{
		{"an item and a field", "main/item", "must be <item>/<field>"},
		{"an empty field", "main/item/", "must name both an item and a field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			document := "vaults:\n  main: { backend: proton-pass, share_id: \"" + share + "\" }\negress: { default: { services: { s: { hosts: [s.example.com], placeholder: V, headers: [H], credential: " + c.ref + " } } } }\n"
			wantProblems(t, t.TempDir(), document, c.want)
		})
	}
}

func TestVaultsAreDecodedStrictly(t *testing.T) {
	for _, bad := range []string{
		"vaults:\n  v: { backend: pass, store: /x }\n",
		"vaults:\n  v: { backend: pass, path: /x }\n",
		"vaults:\n  v: { backend: env, secrets: { S: { from: 'env:S' } } }\n",
		"vaults:\n  v: { backend: env, secrets: [S] }\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestPassSecretNamesAreHierarchicalAndReferencesSplitAtTheFirstSlash(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
vaults:
  main: { backend: pass }
egress:
  default:
    services:
      deploy: { hosts: [api.example.com], placeholder: VAR_5, headers: [X-Key], credential: main/company/project/test }
`)
	if want := (SecretRef{Vault: "main", Name: "company/project/test", Backend: "pass"}); resolved.Secrets["main/company/project/test"] != want {
		t.Errorf("secrets = %v", resolved.Secrets)
	}
}

func TestResolveRejectsSecretLookingEnv(t *testing.T) {
	cases := []struct {
		name, key, value string
		rejected         bool
	}{
		{"anthropic style key", "FOO", "sk-ant-abcdefghijklmnopqrstuvwxyz", true},
		{"github token", "FOO", "ghp_abcdefghijklmnopqrstuvwxyz0123456789", true},
		{"fine grained github token", "FOO", "github_pat_abcdefghijklmnopqrstuvwxyz", true},
		{"slack token", "FOO", "xoxb-1234567890-abcdef", true},
		{"aws key id", "FOO", "AKIAABCDEFGHIJKLMNOP", true},
		{"private key", "FOO", "-----BEGIN RSA PRIVATE KEY-----", true},
		{"sensitive name with opaque value", "API_TOKEN", "abcdef0123456789abcdef", true},
		{"sensitive name with short value", "API_TOKEN", "short", false},
		{"sensitive name with plain words", "PASSWORD_POLICY", "must be strong", false},
		{"harmless", "LOG_LEVEL", "debug", false},
		{"long harmless value", "GREETING", "hello-there-this-is-long-but-fine", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := resolve(t, t.TempDir(), "agents:\n  a:\n    harness: custom\n    image: x\n    env:\n      "+c.key+": '"+c.value+"'\n")
			if (err != nil) != c.rejected {
				t.Fatalf("error = %v, rejected want %v", err, c.rejected)
			}
			if err != nil && strings.Contains(err.Error(), c.value) {
				t.Errorf("the error leaks the value: %v", err)
			}
		})
	}
}

func TestResolveEnvProblemsAreReportedInSortedOrder(t *testing.T) {
	_, _, err := resolve(t, t.TempDir(), `
agents:
  a:
    harness: custom
    image: x
    env:
      Z_KEY: sk-ant-abcdefghijklmnopqrstuvwxyz
      A_KEY: sk-ant-abcdefghijklmnopqrstuvwxyz
`)
	if err == nil {
		t.Fatal("expected problems")
	}
	if a, z := strings.Index(err.Error(), "A_KEY"), strings.Index(err.Error(), "Z_KEY"); a < 0 || z < 0 || a > z {
		t.Errorf("order = %q", err)
	}
}

func TestResolveWorkspaces(t *testing.T) {
	dir := t.TempDir()

	t.Run("a workspace without a source is a directory kept in a volume", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, "workspaces:\n  scratch: {}\n")
		if got := resolved.Workspaces["scratch"]; got != (ResolvedWorkspace{}) {
			t.Errorf("scratch = %+v, want the empty workspace", got)
		}
	})

	t.Run("a git workspace keeps its source", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, "workspaces:\n  repo:\n    git: { url: https://github.com/o/r.git, branch: main }\n")
		if got := resolved.Workspaces["repo"]; got.Git == nil || got.Git.URL != "https://github.com/o/r.git" || got.Git.Branch != "main" {
			t.Errorf("repo = %+v", got)
		}
	})

	t.Run("an existing engine volume is kept as the workspace's volume and changes no empty workspace", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, "workspaces:\n  media: { volume: nas-media }\n  docs: {}\n")
		if got := resolved.Workspaces["media"]; got.Git != nil || got.Volume != "nas-media" {
			t.Errorf("media = %+v", got)
		}
		if got := resolved.Workspaces["docs"]; got != (ResolvedWorkspace{}) {
			t.Errorf("docs = %+v, want the empty workspace", got)
		}
		if encoded, err := json.Marshal(resolved.Workspaces["docs"]); err != nil || strings.Contains(string(encoded), "Volume") {
			t.Errorf("empty workspace JSON = %s, %v: an empty volume must be omitted from template hashes", encoded, err)
		}
	})

	t.Run("a volume workspace can be read-only", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, "workspaces:\n  media: { volume: nas-media }\nagents:\n  a: { harness: custom, image: x, workspaces: ['media:ro'] }\n")
		if got := resolved.Agents["a"].Workspaces[0]; got != (Mount{Name: "media", Mount: WorkspaceRoot + "/media", Mode: "ro"}) {
			t.Errorf("mount = %+v", got)
		}
	})

	cases := []struct {
		name, yaml, want string
	}{
		{"bad name", "workspaces:\n  'a:b': {}\n", "a name is 1 to 63 lowercase"},
		{"ssh url", "workspaces:\n  w: { git: { url: 'git@github.com:o/r.git' } }\n", "must be an https URL"},
		{"local path url", "workspaces:\n  w: { git: { url: /srv/repo } }\n", "must be an https URL"},
		{"volume with git", "workspaces:\n  w: { git: { url: 'https://github.com/o/r.git' }, volume: data }\n", "cannot be combined with git"},
		{"volume as absolute path", "workspaces:\n  w: { volume: /srv/data }\n", "not an engine volume name"},
		{"volume as relative path", "workspaces:\n  w: { volume: ./data }\n", "not an engine volume name"},
		{"volume with a slash", "workspaces:\n  w: { volume: dir/data }\n", "not an engine volume name"},
		{"volume starting with a dot", "workspaces:\n  w: { volume: .hidden }\n", "not an engine volume name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, dir, c.yaml, c.want) })
	}
	for _, valid := range []string{"nas-media", "a_b.c-d", "A1", "data_2"} {
		t.Run("valid volume "+valid, func(t *testing.T) {
			mustResolve(t, dir, "workspaces:\n  w: { volume: "+valid+" }\n")
		})
	}

	t.Run("https scheme is case insensitive", func(t *testing.T) {
		mustResolve(t, dir, "workspaces:\n  w: { git: { url: 'HTTPS://x/y' } }\n")
	})
}

func TestResolveMounts(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "afile"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("single workspace becomes the working directory", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, `
workspaces: { shared: {} }
agents:
  a: { harness: custom, image: x, workspaces: [shared] }
`)
		agent := resolved.Agents["a"]
		want := []Mount{{Name: "shared", Mount: WorkspaceRoot + "/shared", Mode: "rw"}}
		if !reflect.DeepEqual(agent.Workspaces, want) {
			t.Errorf("mounts = %+v, want %+v", agent.Workspaces, want)
		}
		if agent.Workdir != WorkspaceRoot+"/shared" {
			t.Errorf("workdir = %q", agent.Workdir)
		}
	})

	t.Run("several workspaces leave the working directory at the root", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, `
workspaces: { one: {}, two: {} }
agents:
  a: { harness: custom, image: x, workspaces: [one, "two:ro"] }
`)
		agent := resolved.Agents["a"]
		if agent.Workdir != WorkspaceRoot {
			t.Errorf("workdir = %q", agent.Workdir)
		}
		if agent.Workspaces[1].Mode != "ro" {
			t.Errorf("second mount = %+v, want ro", agent.Workspaces[1])
		}
	})

	t.Run("a directory workspace can be read-only", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, `
workspaces: { docs: {} }
agents:
  a: { harness: custom, image: x, workspaces: ["docs:ro"] }
`)
		want := Mount{Name: "docs", Mount: WorkspaceRoot + "/docs", Mode: "ro"}
		if got := resolved.Agents["a"].Workspaces[0]; got != want {
			t.Errorf("mount = %+v, want %+v", got, want)
		}
	})

	t.Run("a git workspace is mounted per instance", func(t *testing.T) {
		resolved, _ := mustResolve(t, dir, `
workspaces: { repo: { git: { url: https://x/y.git } } }
agents:
  a: { harness: custom, image: x, workspaces: [repo] }
`)
		want := Mount{Name: "repo", Mount: WorkspaceRoot + "/repo", Mode: "rw"}
		if got := resolved.Agents["a"].Workspaces[0]; got != want {
			t.Errorf("mount = %+v, want %+v", got, want)
		}
	})

	t.Run("workdir", func(t *testing.T) {
		base := `
workspaces: { one: {}, two: {} }
agents:
  a:
    harness: custom
    image: x
    workspaces: [one, two]
    workdir: %s
`
		for workdir, want := range map[string]string{
			"one":             WorkspaceRoot + "/one",
			"/one/":           "/one",
			"/opt/../srv/app": "/srv/app",
		} {
			resolved, _ := mustResolve(t, dir, strings.Replace(base, "%s", workdir, 1))
			if got := resolved.Agents["a"].Workdir; got != want {
				t.Errorf("workdir %q resolved to %q, want %q", workdir, got, want)
			}
		}
		wantProblems(t, dir, strings.Replace(base, "%s", "three", 1), `workdir "three" is not one of its workspaces (one, two)`)
	})

	cases := []struct {
		name, yaml, want string
	}{
		{"malformed reference", "agents:\n  a: { harness: custom, image: x, workspaces: ['a:b:c'] }\n", "unsupported workspace reference"},
		{"undeclared workspace", "agents:\n  a: { harness: custom, image: x, workspaces: [ghost] }\n", `workspace "ghost" is not declared`},
		{"an inline path is not a workspace", "agents:\n  a: { harness: custom, image: x, workspaces: ['./nope'] }\n", "declare it once under workspaces:"},
		{"read-only git workspace", "workspaces:\n  r: { git: { url: https://x/y } }\nagents:\n  a: { harness: custom, image: x, workspaces: ['r:ro'] }\n", "cannot be read-only"},
		{"read-only git workspace points at the alternatives", "workspaces:\n  r: { git: { url: https://x/y } }\nagents:\n  a: { harness: custom, image: x, workspaces: ['r:ro'] }\n", "declare a directory workspace"},
		{"mount collision", "workspaces: { w: {} }\nagents:\n  a: { harness: custom, image: x, workspaces: [w, 'w'] }\n", "two workspaces mount at " + WorkspaceRoot + "/w"},
		{"another agent's checkout cannot be mounted", "workspaces: { w: {} }\nagents:\n  a: { harness: custom, image: x, workspaces: [w] }\n  b: { harness: custom, image: x, workspaces: ['a/w:ro'] }\n", "unsupported workspace reference"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { wantProblems(t, dir, c.yaml, c.want) })
	}
}

func TestInjectDefaultsDependOnHowTheHarnessReportsItsState(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
agents:
  reporting: {harness: claude-code}
  plain: {harness: custom, image: x}
egress:
  default: {allow: [platform.claude.com]}
`)
	reporting, plain := resolved.Agents["reporting"].Inject, resolved.Agents["plain"].Inject
	if reporting.IdleSignal != "state" || plain.IdleSignal != "quiescence" {
		t.Errorf("reporting = %+v plain = %+v", reporting, plain)
	}
	if reporting.HumanQuiet != "30s" || reporting.AckTimeout != "60s" || reporting.Quiescence != "5s" {
		t.Errorf("defaults = %+v", reporting)
	}
}

func TestInjectSettingsOverrideTheDefaultsAndAreValidated(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
agents:
  coder: {harness: custom, image: x, inject: {human_quiet: 2m, idle_signal: state}}
`)
	inject := resolved.Agents["coder"].Inject
	if inject.HumanQuiet != "2m" || inject.IdleSignal != "state" || inject.AckTimeout != "60s" {
		t.Errorf("inject = %+v", inject)
	}
	for _, bad := range []string{"human_quiet: soon", "ack_timeout: -3s", "idle_signal: vibes", "quiescence: 0s"} {
		file, err := Parse([]byte("agents:\n  coder: {harness: custom, image: x, inject: {" + bad + "}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := Resolve(file, "p", t.TempDir()); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if _, err := Parse([]byte("agents:\n  coder: {harness: custom, image: x, inject: {nonsense: 1}}\n")); err == nil {
		t.Error("an unknown inject key was accepted")
	}
}

func TestAPromptThatIsNotAFileIsRejectedAndOneThatIsIsAccepted(t *testing.T) {
	dir := t.TempDir()
	yaml := "agents:\n  coder: {harness: custom, image: x, prompt: ./prompts/coder.md}\n"
	if _, _, err := resolve(t, dir, yaml); err == nil || !strings.Contains(err.Error(), "prompts/coder.md") {
		t.Fatalf("a missing prompt: err = %v", err)
	}
	os.MkdirAll(filepath.Join(dir, "prompts"), 0o755)
	os.WriteFile(filepath.Join(dir, "prompts", "coder.md"), []byte("be brief\n"), 0o644)
	if _, _, err := resolve(t, dir, yaml); err != nil {
		t.Errorf("an existing prompt: err = %v", err)
	}
	os.Remove(filepath.Join(dir, "prompts", "coder.md"))
	os.MkdirAll(filepath.Join(dir, "prompts", "coder.md"), 0o755)
	if _, _, err := resolve(t, dir, yaml); err == nil {
		t.Error("a directory was accepted as a prompt")
	}
}

func TestDependsOnIsNotAKey(t *testing.T) {
	_, err := Parse([]byte("agents:\n  a: { harness: custom, image: x, depends_on: [b] }\n  b: { harness: custom, image: x }\n"))
	if err == nil || !strings.Contains(err.Error(), "depends_on") {
		t.Fatalf("depends_on was accepted or not named: %v", err)
	}
}

func TestTheHubIsAnAddressOrAnAddressWithACA(t *testing.T) {
	dir := t.TempDir()
	r, warnings, err := resolve(t, dir, "hub: https://hub.example.org/\n")
	if err != nil || r.Hub == nil || r.Hub.URL != "https://hub.example.org" || len(warnings) != 0 {
		t.Fatalf("hub %+v, warnings %v, err %v", r.Hub, warnings, err)
	}
	r, _, err = resolve(t, dir, "hub:\n  url: https://hub.example.org:8443\n")
	if err != nil || r.Hub.URL != "https://hub.example.org:8443" {
		t.Fatalf("hub %+v, err %v", r.Hub, err)
	}
	if r, _, _ := resolve(t, dir, "name: web\n"); r.Hub != nil {
		t.Errorf("a project that names no hub has one: %+v", r.Hub)
	}
}

func TestPlainHTTPToAHubWarns(t *testing.T) {
	_, warnings, err := resolve(t, t.TempDir(), "hub: http://hub.lan:8080\n")
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "plain http") {
		t.Errorf("warnings %v, err %v", warnings, err)
	}
}

func TestAHubThatIsNoAddressIsRefused(t *testing.T) {
	for _, wrong := range []string{"hub.example.org", "ftp://hub.example.org", "https://", "https://u:p@hub.example.org", "https://hub.example.org/x", "https://hub.example.org?a=b"} {
		if _, _, err := resolve(t, t.TempDir(), "hub: "+wrong+"\n"); err == nil {
			t.Errorf("%q was accepted", wrong)
		}
	}
}

func TestAnExplicitWorktreeLayoutResolvesAsNoLayoutAndCloneStays(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), `
egress:
  default: { allow: [github.com] }
workspaces:
  tree: { git: { url: "https://github.com/acme/shop.git", layout: worktree } }
  own: { git: { url: "https://github.com/acme/shop.git", layout: clone } }
agents:
  coder: { harness: claude-code, workspaces: [tree, own] }
`)
	if got := *resolved.Workspaces["tree"].Git; got != (Git{URL: "https://github.com/acme/shop.git"}) {
		t.Errorf("an explicit worktree layout resolves as %+v, not as none", got)
	}
	if !resolved.Workspaces["own"].Git.Clone() {
		t.Error("a clone layout was lost")
	}
}
