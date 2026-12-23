// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"strings"
	"testing"
)

func TestSettingsAreRefusedForAHarnessEgzoDoesNotConfigure(t *testing.T) {
	problems := CheckSettings("custom", map[string]any{"a": 1})
	if len(problems) != 1 || !strings.Contains(problems[0], "the custom harness takes none") ||
		!strings.Contains(problems[0], "claude-code, codex, opencode, pi") {
		t.Errorf("problems = %q", problems)
	}
	if problems := CheckSettings("custom", nil); problems != nil {
		t.Errorf("no settings, no problem: %q", problems)
	}
}

func TestSettingsMayNotSetAKeyEgzoOwns(t *testing.T) {
	for _, c := range []struct {
		harness  string
		settings map[string]any
		want     []string
	}{
		{"claude-code", map[string]any{"hooks": map[string]any{}}, []string{"settings: hooks is set by egzo"}},
		{"claude-code", map[string]any{"model": "x"}, []string{"settings: model is set by egzo", "model:"}},
		{"claude-code", map[string]any{"permissions": map[string]any{"additionalDirectories": []any{"/x"}}}, []string{"permissions.additionalDirectories"}},
		// an object above an owned key replaced by something else replaces it too
		{"claude-code", map[string]any{"permissions": "all"}, []string{"settings: permissions is set by egzo"}},
		{"codex", map[string]any{"mcp_servers": map[string]any{"egzo": map[string]any{"url": "x"}}}, []string{"mcp_servers.egzo"}},
		{"codex", map[string]any{"developer_instructions": "x"}, []string{"developer_instructions", "prompt:"}},
		{"codex", map[string]any{"projects": map[string]any{}}, []string{"projects"}},
		{"codex", map[string]any{"features": map[string]any{"use_agent_identity": true}}, []string{"features.use_agent_identity"}},
		{"codex", map[string]any{"approval_policy": nil}, []string{"settings: approval_policy: Codex's config is TOML, which has no null"}},
		{"codex", map[string]any{"notify": []any{"a", nil}}, []string{"settings: notify:", "no null"}},
		{"opencode", map[string]any{"instructions": []any{"x"}}, []string{"instructions"}},
		{"opencode", map[string]any{"plugins": []any{}}, []string{"plugins"}},
		{"opencode", map[string]any{"mcp": map[string]any{"servers": map[string]any{"playwright": map[string]any{}}}}, []string{"mcp.servers.playwright"}},
		{"opencode", map[string]any{"experimental": map[string]any{"location_idle_timeout": true}}, []string{"experimental.location_idle_timeout"}},
		{"pi", map[string]any{"defaultModel": "claude-sonnet-5-5"}, []string{"settings: defaultModel is set by egzo", "model:"}},
		{"pi", map[string]any{"defaultProvider": "anthropic"}, []string{"settings: defaultProvider is set by egzo", "model:"}},
	} {
		problems := strings.Join(CheckSettings(c.harness, c.settings), "\n")
		for _, want := range c.want {
			if !strings.Contains(problems, want) {
				t.Errorf("%s %v: problems = %q, want %q", c.harness, c.settings, problems, want)
			}
		}
	}
}

func TestSettingsBesideTheKeysEgzoOwnsAreTheTemplates(t *testing.T) {
	for harness, settings := range map[string]map[string]any{
		"claude-code": {"permissions": map[string]any{"defaultMode": "bypassPermissions", "allow": []any{"Bash"}}, "env": map[string]any{"A": "b"}},
		"codex":       {"approval_policy": "never", "mcp_servers": map[string]any{"mine": map[string]any{"url": "x"}}, "features": map[string]any{"web_search": true}, "sandbox_mode": "read-only"},
		"opencode":    {"permissions": []any{}, "mcp": map[string]any{"servers": map[string]any{"mine": map[string]any{}}}, "experimental": map[string]any{"other": 1}, "share": "manual"},
		"pi":          {"defaultThinkingLevel": "high", "retry": map[string]any{"maxRetries": 5}, "extensions": []any{"+./mine.ts"}, "quietStartup": true},
	} {
		if problems := CheckSettings(harness, settings); len(problems) != 0 {
			t.Errorf("%s: problems = %q", harness, problems)
		}
	}
}
