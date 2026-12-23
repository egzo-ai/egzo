// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// codexConfig is the config.toml a plan writes.
func codexConfig(t *testing.T, o Options, plan Plan) string {
	t.Helper()
	file, ok := plan.Files[filepath.Join(o.Home, ".codex", "config.toml")]
	if !ok {
		t.Fatalf("the plan writes no config.toml (it has %v)", keys(plan.Files))
	}
	if file.Mode != 0o600 {
		t.Errorf("config.toml holds the agent's credentials and has mode %v", file.Mode)
	}
	return string(file.Content)
}

// withoutInstructions is a config.toml without its developer_instructions, which TestCodexIsToldItsInstructions checks.
func withoutInstructions(config string) string {
	const open = "developer_instructions = \"\"\"\n"
	start := strings.Index(config, open)
	if start < 0 {
		return config
	}
	length := strings.Index(config[start+len(open):], "\"\"\"\n")
	return config[:start] + config[start+len(open)+length+4:]
}

func TestCodexConfigIsGeneratedWholeWithEgzosKeys(t *testing.T) {
	o := options(t)
	path := filepath.Join(o.Home, ".codex", "config.toml")
	// what an earlier run, Codex, a person or the image left there
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte("model = \"gpt-4\"\n[tui]\nscreen_reader_detection_done = true\n"), 0o644)
	plan, err := codex{}.Plan(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.Command, " ") != "codex --dangerously-bypass-hook-trust" {
		t.Fatalf("command = %q: everything else is in config.toml", plan.Command)
	}
	hook := func(event, state string) string {
		return event + ` = [{hooks=[{command="egzo state ` + state + ` --reason ` + event + ` >/dev/null 2>&1; echo '{}'",timeout=10,type="command"}]}]` + "\n"
	}
	want := "check_for_update_on_startup = false\n" +
		`sandbox_mode = "danger-full-access"` + "\n" +
		"\n[analytics]\nenabled = false\n" +
		"\n[features]\nuse_agent_identity = false\n" +
		"\n[hooks]\n" + hook("PermissionRequest", "blocked") + hook("PostToolUse", "working") + hook("PreToolUse", "working") +
		hook("SessionStart", "idle") + hook("Stop", "idle") + hook("UserPromptSubmit", "working") +
		"\n[mcp_servers.egzo]\n" + `url = "http://control:7777/mcp"` + "\n" +
		"\n[mcp_servers.egzo.http_headers]\n" + `Authorization = "Basic Y29kZXI6dG9rZW4="` + "\n" +
		"\n[projects.\"/workspace/repo\"]\n" + `trust_level = "trusted"` + "\n"
	if got := withoutInstructions(codexConfig(t, o, plan)); got != want {
		t.Errorf("config.toml =\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(codexConfig(t, o, plan), "approval_policy") {
		t.Error("Codex asks with its own default")
	}
	if err := plan.Write(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "gpt-4") || strings.Contains(string(data), "tui") {
		t.Errorf("config.toml keeps what was there before:\n%s", data)
	}
}

func TestCodexIsToldItsInstructionsAndItsModel(t *testing.T) {
	o := options(t)
	o.Model = "gpt-6-sol"
	o.Prompt = "Say \"done\" when done.\\o/"
	config := codexConfig(t, o, must(codex{}.Plan(o, nil)))
	want := "developer_instructions = \"\"\"\n" + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(string(InstructionsFor(o))) + "\"\"\"\n"
	if !strings.Contains(config, want) || !strings.Contains(config, `Say \"done\" when done.\\o/`) {
		t.Errorf("config.toml =\n%s", config)
	}
	if !strings.Contains(config, "\nmodel = \"gpt-6-sol\"\n") {
		t.Errorf("no model in\n%s", config)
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
	if plan, _ = (codex{}).Plan(o, nil); plan.Files[auth].Content != nil {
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
	if plan, _ = (codex{}).Plan(o, nil); plan.Files[auth].Content != nil {
		t.Error("an auth.json with the instance's own stand-in is written again")
	}
	os.WriteFile(auth, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-a-key-of-the-persons-own"}`), 0o600)
	if plan, _ = (codex{}).Plan(o, nil); plan.Files[auth].Content != nil {
		t.Error("egzo replaced a key that is not one of its stand-ins")
	}
}

func TestTOMLStringsEscapeWhatTOMLNeeds(t *testing.T) {
	if got := tomlString("a\"b\\c\nd"); got != `"a\"b\\c\u000Ad"` {
		t.Errorf("tomlString = %s", got)
	}
}

func TestTOMLMultilineStringsKeepTheirLinesAndEscapeTheRest(t *testing.T) {
	if got := tomlMultiline("a\"b\\c\nd\te\x01"); got != "\"\"\"\na\\\"b\\\\c\nd\te\\u0001\"\"\"" {
		t.Errorf("tomlMultiline = %s", got)
	}
}

func TestCodexGetsTheTemplatesSettingsOverItsDefaults(t *testing.T) {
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
		"features":                 map[string]any{"web_search_request": true},
		"mcp_servers":              map[string]any{"mine": map[string]any{"command": "x"}},
		"ratio":                    json.Number("1.0"),
		"scale":                    2.0,
	}
	config := withoutInstructions(codexConfig(t, o, must(codex{}.Plan(o, nil))))
	for _, want := range []string{
		"approval_policy = \"never\"\n", "model_reasoning_effort = \"high\"\n", "sandbox_mode = \"workspace-write\"\n",
		"\n[analytics]\nenabled = true\n", "\n[tools.\"web search\"]\nenabled = true\nlimit = 3\n", "notify = [\"notify-send\",\"done\"]\n",
		"\n[shell_environment_policy.set]\n", "\n[profiles.deep]\nlist = [{a=1.5}]\n", "\nratio = 1.0\n", "\nscale = 2.0\n",
		"check_for_update_on_startup = false\n", "\n[features]\nuse_agent_identity = false\nweb_search_request = true\n",
		"\n[mcp_servers.mine]\ncommand = \"x\"\n", "\n[mcp_servers.egzo]\n",
	} {
		if !strings.Contains(config, want) {
			t.Errorf("missing %q in\n%s", want, config)
		}
	}
	for _, unwanted := range []string{`"danger-full-access"`, "enabled = false"} {
		if strings.Contains(config, unwanted) {
			t.Errorf("%s: the template's settings replace egzo's default", unwanted)
		}
	}
	o.Settings = map[string]any{"oops": nil}
	if _, err := (codex{}).Plan(o, nil); err == nil || !strings.Contains(err.Error(), "null") {
		t.Errorf("a null reached the plan: %v", err)
	}
}
