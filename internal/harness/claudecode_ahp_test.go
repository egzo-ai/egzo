// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func claudeAHPOptions(t *testing.T) Options {
	o := options(t)
	o.AHP = true
	o.ReadFile = os.ReadFile
	o.Exists = func(path string) bool { _, err := os.Stat(path); return err == nil }
	return o
}

func TestClaudeCodeHasAnAHPModeThatKeepsItsTerminal(t *testing.T) {
	mode, ok := AHPModeOf("claude-code")
	if !ok || !mode.Terminal {
		t.Errorf("claude-code: %v %v", mode, ok)
	}
	if got := WithAHP(); !reflect.DeepEqual(got, []string{"claude-code", "opencode"}) {
		t.Errorf("harnesses with an AHP mode: %v", got)
	}
}

// Claude Code makes a session when its TUI starts: egzo names it, so the adapter knows the main session before Claude Code writes a line,
// starts the TUI on it, and continues it after a restart.
func TestClaudeCodeInAHPModeStartsItsTUIOnAMainSessionItNames(t *testing.T) {
	o := claudeAHPOptions(t)
	mainFile := filepath.Join(o.Home, ".egzo", "main-session")
	plan, err := claudeCode{}.Plan(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	written, ok := plan.Files[mainFile]
	if !ok {
		t.Fatalf("the main session is named before the harness starts: %v", keys(plan.Files))
	}
	main := strings.TrimSpace(string(written.Content))
	if !validClaudeSession(main) {
		t.Fatalf("main session %q is not a UUID", main)
	}
	modDir := filepath.Join(o.Home, ".egzo", "claude-mod")
	if len(plan.Command) < 5 || !reflect.DeepEqual(plan.Command[:5], []string{"claude", "--plugin-dir", modDir, "--session-id", main}) {
		t.Errorf("command = %v: the TUI starts on the main session, with egzo's mod", plan.Command)
	}
	transcript := ClaudeTranscript(o.Home, "/workspace/repo", main)
	if transcript != filepath.Join(o.Home, ".claude", "projects", "-workspace-repo", main+".jsonl") {
		t.Errorf("transcript = %s", transcript)
	}
	socket := ClaudeModSocket(o.Home)
	if !reflect.DeepEqual(plan.Background, []string{"egzo", "agent", "claude-ahp", "serve", "--transcript", transcript, "--mod-socket", socket}) {
		t.Errorf("background = %v", plan.Background)
	}
	if plan.Prompt != nil {
		t.Errorf("lines are typed into the TUI, which the transcript mirrors: prompt = %v", plan.Prompt)
	}

	var endpoint AHPEndpoint
	file := plan.Files[filepath.Join(o.Home, AHPEndpointFile)]
	if err := json.Unmarshal(file.Content, &endpoint); err != nil {
		t.Fatal(err)
	}
	if endpoint.URL != "ws://127.0.0.1:8766/ahp" || len(endpoint.Token) < 32 || endpoint.MainSession != mainFile || file.Mode != 0o600 {
		t.Errorf("endpoint = %+v (mode %o)", endpoint, file.Mode)
	}

	// a restart keeps the session, and resumes it once Claude Code wrote it
	if err := plan.Write(); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(transcript), 0o755)
	os.WriteFile(transcript, []byte("{}\n"), 0o600)
	again, _ := claudeCode{}.Plan(o, nil)
	if _, rewritten := again.Files[mainFile]; rewritten {
		t.Error("a main session already named is kept")
	}
	if !reflect.DeepEqual(again.Command[3:5], []string{"--resume", main}) {
		t.Errorf("after a restart, command = %v", again.Command)
	}
	var second AHPEndpoint
	_ = json.Unmarshal(again.Files[filepath.Join(o.Home, AHPEndpointFile)].Content, &second)
	if second.Token == endpoint.Token {
		t.Error("each start has a token of its own")
	}
}

// egzo's mod, which streams the session to the adapter, is a plugin directory the TUI loads; it reaches the adapter on its socket. The
// adapter needs no settings hook of its own: egzo's state hooks are all there is.
func TestClaudeCodeInAHPModeLoadsEgzosModAndNoHookOfTheAdapters(t *testing.T) {
	o := claudeAHPOptions(t)
	plan, _ := claudeCode{}.Plan(o, nil)
	modDir := filepath.Join(o.Home, ".egzo", "claude-mod")
	for _, path := range []string{".claude-plugin/plugin.json", "hooks/hooks.json", "hooks/register.ts"} {
		if _, ok := plan.Files[filepath.Join(modDir, path)]; !ok {
			t.Errorf("%s is not written: %v", path, keys(plan.Files))
		}
	}
	module := string(plan.Files[filepath.Join(modDir, "hooks/register.ts")].Content)
	socket := ClaudeModSocket(o.Home)
	if !strings.Contains(module, "const SOCKET = \""+socket+"\"") || strings.Contains(module, "__EGZO_SOCKET__") {
		t.Errorf("the module names the adapter's socket: %s", module[:min(len(module), 2000)])
	}
	if !strings.Contains(module, "$.session.usage()") || !strings.Contains(module, "contextWindow") {
		t.Errorf("the module sends the model's context window with a stop: %s", module[:min(len(module), 2000)])
	}
	var manifest map[string]any
	if err := json.Unmarshal(plan.Files[filepath.Join(modDir, ".claude-plugin/plugin.json")].Content, &manifest); err != nil || manifest["name"] != "egzo-chat" {
		t.Errorf("manifest = %v %v", manifest, err)
	}
	settings := string(plan.Files[filepath.Join(o.Home, ".claude", "settings.json")].Content)
	if strings.Contains(settings, "claude-ahp") || strings.Contains(settings, "PermissionRequest") {
		t.Errorf("no adapter hook in the settings: %s", settings)
	}
}

func TestOnlyTheTUILoadsEgzosMod(t *testing.T) {
	for _, command := range [][]string{{"claude", "-p", "hello"}, {"claude", "--print=x"}, {"claude", "mcp", "list"}, {"bash"}} {
		if got := withClaudePlugin(command, "/m"); !reflect.DeepEqual(got, command) {
			t.Errorf("%v became %v", command, got)
		}
	}
	if got := withClaudePlugin([]string{"/usr/bin/claude", "--continue"}, "/m"); !reflect.DeepEqual(got, []string{"/usr/bin/claude", "--plugin-dir", "/m", "--continue"}) {
		t.Errorf("got %v", got)
	}
}

func TestClaudeCodeOutOfAHPModeHasNoAdapter(t *testing.T) {
	o := options(t)
	plan, _ := claudeCode{}.Plan(o, nil)
	if plan.Background != nil || strings.Contains(strings.Join(plan.Command, " "), "--session-id") || strings.Contains(strings.Join(plan.Command, " "), "--plugin-dir") {
		t.Errorf("plan = %v %v", plan.Background, plan.Command)
	}
	if !contains(plan.Remove, filepath.Join(o.Home, AHPEndpointFile)) || !contains(plan.Remove, filepath.Join(o.Home, ".egzo", "claude-mod", "hooks", "register.ts")) {
		t.Error("what an earlier run wrote for the adapter is removed")
	}
}

func TestClaudeCodeInAHPModeLeavesAChosenSessionOrAnotherCommandAlone(t *testing.T) {
	for _, command := range [][]string{
		{"claude", "--continue"}, {"claude", "--resume", "abc"}, {"claude", "-p", "hello"}, {"claude", "--session-id=x"},
		{"claude", "mcp", "list"}, {"bash"},
	} {
		got := onClaudeSession(command, "11111111-2222-4333-8444-555555555555", false)
		if !reflect.DeepEqual(got, command) {
			t.Errorf("%v became %v", command, got)
		}
	}
	got := onClaudeSession([]string{"/usr/local/bin/claude", "--model", "opus"}, "11111111-2222-4333-8444-555555555555", false)
	if !reflect.DeepEqual(got, []string{"/usr/local/bin/claude", "--session-id", "11111111-2222-4333-8444-555555555555", "--model", "opus"}) {
		t.Errorf("got %v", got)
	}
}

func TestAClaudeSessionIDIsAUUID(t *testing.T) {
	for i := 0; i < 50; i++ {
		if id := newClaudeSession(); !validClaudeSession(id) {
			t.Fatalf("%q", id)
		}
	}
	for _, bad := range []string{"", "ses_abc", "../../etc/passwd", "11111111-2222-4333-8444-55555555555Z", "11111111x2222-4333-8444-555555555555"} {
		if validClaudeSession(bad) {
			t.Errorf("%q", bad)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
