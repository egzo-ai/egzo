// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// overrides are the `-c` values of a Codex command line.
func overrides(command []string) []string {
	var out []string
	for i, arg := range command {
		if arg == "-c" && i+1 < len(command) {
			out = append(out, command[i+1])
		}
	}
	return out
}

func TestCodexRunsWithEgzosSettingsOnItsCommandLineAndWritesNoConfig(t *testing.T) {
	o := options(t)
	plan, err := codex{}.Plan(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Command[0] != "codex" || !slices.Contains(plan.Command, "--dangerously-bypass-hook-trust") {
		t.Fatalf("command = %q", plan.Command)
	}
	set := overrides(plan.Command)
	for _, want := range []string{
		`sandbox_mode="danger-full-access"`, "features.use_agent_identity=false", "check_for_update_on_startup=false",
		`mcp_servers.egzo.url="http://control:7777/mcp"`, `mcp_servers.egzo.http_headers={Authorization="Basic Y29kZXI6dG9rZW4="}`,
		`projects."/workspace/repo".trust_level="trusted"`,
	} {
		if !slices.Contains(set, want) {
			t.Errorf("missing -c %s in %q", want, set)
		}
	}
	var hooks []string
	for _, value := range set {
		if strings.HasPrefix(value, "hooks.") {
			hooks = append(hooks, value)
		}
	}
	if len(hooks) != len(codexHooks) || !strings.Contains(strings.Join(hooks, "\n"), `hooks.Stop=[{hooks=[{type="command",command="egzo state idle --reason Stop >/dev/null 2>&1; echo '{}'",timeout=10}]}]`) {
		t.Errorf("hooks = %q", hooks)
	}
	for path := range plan.Files {
		if strings.HasSuffix(path, "config.toml") {
			t.Error("egzo writes the user's config.toml")
		}
	}
	for _, value := range set {
		if strings.HasPrefix(value, "approval_policy=") {
			t.Errorf("-c %s: Codex asks with its own default", value)
		}
	}
}

func must(plan Plan, err error) Plan {
	if err != nil {
		panic(err)
	}
	return plan
}

func TestCodexGetsAnAuthFileOnlyWhenItHasNone(t *testing.T) {
	o := options(t)
	env := map[string]string{"OPENAI_API_KEY": "egzo-ph-stand-in"}
	o.Getenv = func(key string) string { return env[key] }
	auth := filepath.Join(o.Home, ".codex", "auth.json")
	plan, _ := codex{}.Plan(o, nil)
	if got := string(plan.Files[auth].Content); got != `{"OPENAI_API_KEY":"egzo-ph-stand-in","auth_mode":"apikey"}` || plan.Files[auth].Mode != 0o600 {
		t.Errorf("api key auth.json = %s", got)
	}
	env[EnvCodexAuth] = CodexAuth("a", "r", "i", "2026-10-27T00:00:00Z")
	plan, _ = codex{}.Plan(o, nil)
	if got := string(plan.Files[auth].Content); !strings.Contains(got, `"auth_mode":"chatgpt"`) || !strings.Contains(got, `"refresh_token":"r"`) {
		t.Errorf("sign-in auth.json = %s", got)
	}
	os.MkdirAll(filepath.Dir(auth), 0o755)
	os.WriteFile(auth, []byte("codex's own"), 0o600)
	if plan, _ = (codex{}).Plan(o, nil); len(plan.Files) != 0 {
		t.Error("egzo replaced the auth.json Codex keeps")
	}
	if env := (codex{}).ContainerEnv(); len(env) != 0 {
		t.Errorf("the stand-ins come from the services: %v", env)
	}
}

func TestCodexReplacesTheStandInOfAnEarlierInstanceItsHomeKept(t *testing.T) {
	o := options(t)
	env := map[string]string{"OPENAI_API_KEY": "egzo-ph-new"}
	o.Getenv = func(key string) string { return env[key] }
	auth := filepath.Join(o.Home, ".codex", "auth.json")
	os.MkdirAll(filepath.Dir(auth), 0o755)
	os.WriteFile(auth, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"egzo-ph-old"}`), 0o600)
	plan, _ := codex{}.Plan(o, nil)
	if got := string(plan.Files[auth].Content); got != `{"OPENAI_API_KEY":"egzo-ph-new","auth_mode":"apikey"}` {
		t.Errorf("auth.json = %q, want the new instance's stand-in", got)
	}
	os.WriteFile(auth, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"egzo-ph-new"}`), 0o600)
	if plan, _ = (codex{}).Plan(o, nil); len(plan.Files) != 0 {
		t.Error("an auth.json with the instance's own stand-in is written again")
	}
	os.WriteFile(auth, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-a-key-of-the-persons-own"}`), 0o600)
	if plan, _ = (codex{}).Plan(o, nil); len(plan.Files) != 0 {
		t.Error("egzo replaced a key that is not one of its stand-ins")
	}
}

func TestTOMLStringsEscapeWhatTOMLNeeds(t *testing.T) {
	if got := tomlString("a\"b\\c\nd"); got != `"a\"b\\c\u000Ad"` {
		t.Errorf("tomlString = %s", got)
	}
}

func TestCodexPassesItsBrowserTheProxy(t *testing.T) {
	set := overrides(must(codex{}.Plan(withBrowser(options(t), true), nil)).Command)
	want := `mcp_servers.playwright.env_vars=["HTTPS_PROXY","https_proxy","NO_PROXY","NODE_EXTRA_CA_CERTS","SSL_CERT_FILE"]`
	if !slices.Contains(set, want) {
		t.Errorf("missing -c %s in %q", want, set)
	}
}

func TestCodexGetsTheTemplatesSettingsAsOverridesThatWinOverItsDefaults(t *testing.T) {
	o := options(t)
	o.Settings = map[string]any{
		"approval_policy":          "never",
		"model_reasoning_effort":   "high",
		"sandbox_mode":             "workspace-write",
		"analytics":                map[string]any{"enabled": true},
		"tools":                    map[string]any{"web search": map[string]any{"enabled": true, "limit": json.Number("3")}},
		"notify":                   []any{"notify-send", "done"},
		"shell_environment_policy": map[string]any{"set": map[string]any{}},
		"profiles":                 map[string]any{"deep": map[string]any{"list": []any{map[string]any{"a": 1.5}}}},
		"ratio":                    json.Number("1.0"),
		"scale":                    2.0,
	}
	plan, err := codex{}.Plan(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	set := overrides(plan.Command)
	for _, want := range []string{
		`approval_policy="never"`, `model_reasoning_effort="high"`, `sandbox_mode="workspace-write"`, "analytics.enabled=true",
		`tools."web search".enabled=true`, `tools."web search".limit=3`, `notify=["notify-send","done"]`, "shell_environment_policy.set={}",
		"profiles.deep.list=[{a=1.5}]", "ratio=1.0", "scale=2.0", "check_for_update_on_startup=false",
	} {
		if !slices.Contains(set, want) {
			t.Errorf("missing -c %s in %q", want, set)
		}
	}
	for _, unwanted := range []string{`sandbox_mode="danger-full-access"`, "analytics.enabled=false"} {
		if slices.Contains(set, unwanted) {
			t.Errorf("-c %s: the template's settings replace egzo's default", unwanted)
		}
	}
	o.Settings = map[string]any{"oops": nil}
	if _, err := (codex{}).Plan(o, nil); err == nil || !strings.Contains(err.Error(), "null") {
		t.Errorf("a null reached the plan: %v", err)
	}
}
