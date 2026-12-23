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

func withBrowser(o Options, present bool) Options {
	o.LookPath = func(file string) (string, error) {
		if present && file == "playwright-mcp" {
			return "/usr/local/bin/playwright-mcp", nil
		}
		return "", os.ErrNotExist
	}
	return o
}

func marshal(value any) string {
	out, _ := json.Marshal(value)
	return string(out)
}

func TestAHarnessRegistersTheBrowserNextToTheEgzoServerWhenTheImageHasOne(t *testing.T) {
	o := withBrowser(options(t), true)

	plan, _ := claudeCode{}.Plan(o, nil)
	servers := get(t, decode(t, plan, filepath.Join(o.Home, ".egzo", "claude-mcp.json")), "mcpServers")
	want := `{"args":["agent","browser"],"command":"egzo","env":{},"type":"stdio"}`
	if got := marshal(get(t, servers, "playwright")); got != want {
		t.Errorf("claude-code server = %s, want %s", got, want)
	}
	if get(t, servers, "egzo") == nil {
		t.Error("claude-code: the egzo server is gone")
	}

	plan, _ = openCode{}.Plan(o, nil)
	servers = get(t, decode(t, plan, filepath.Join(o.Home, ".config", "opencode", "opencode.json")), "mcp", "servers")
	want = `{"command":["egzo","agent","browser"],"type":"local"}`
	if got := marshal(get(t, servers, "playwright")); got != want {
		t.Errorf("opencode server = %s, want %s", got, want)
	}
	if get(t, servers, "egzo") == nil {
		t.Error("opencode: the egzo server is gone")
	}

	plan, _ = codex{}.Plan(o, nil)
	config := string(plan.Files[filepath.Join(o.Home, ".codex", "config.toml")].Content)
	if !strings.Contains(config, "\n[mcp_servers.playwright]\nargs = [\"agent\",\"browser\"]\ncommand = \"egzo\"\n") {
		t.Errorf("codex: no browser server in\n%s", config)
	}

	plan, _ = pi{}.Plan(o, nil)
	servers = get(t, decode(t, plan, filepath.Join(o.Home, ".pi", "agent", "mcp.json")), "mcpServers")
	want = `{"args":["agent","browser"],"command":"egzo"}`
	if got := marshal(get(t, servers, "playwright")); got != want {
		t.Errorf("pi server = %s, want %s", got, want)
	}
	if get(t, servers, "egzo") == nil {
		t.Error("pi: the egzo server is gone")
	}
}

// Configuration files are generated whole: a server that is in the file from an earlier run, egzo's or anyone's, is not there after
// the next start unless egzo or the template writes it, and Claude Code's state file is never given one.
func TestWithoutABrowserNoHarnessHasABrowserServerWhateverItsHomeHeld(t *testing.T) {
	o := withBrowser(options(t), false)
	old := map[string]string{
		filepath.Join(o.Home, ".egzo", "claude-mcp.json"):             `{"mcpServers": {"playwright": {"command": "egzo", "args": ["agent", "browser"]}}}`,
		filepath.Join(o.Home, ".config", "opencode", "opencode.json"): `{"mcp": {"servers": {"playwright": {"command": ["npx", "@playwright/mcp"]}, "mine": {"command": ["x"]}}}}`,
		filepath.Join(o.Home, ".codex", "config.toml"):                "[mcp_servers.playwright]\ncommand = \"egzo\"\n",
		filepath.Join(o.Home, ".pi", "agent", "mcp.json"):             `{"mcpServers": {"playwright": {"command": "egzo", "args": ["agent", "browser"]}, "mine": {"command": "x"}}}`,
	}
	for path, content := range old {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, integration := range []Integration{claudeCode{}, openCode{}, codex{}, pi{}} {
		plan, err := integration.Plan(o, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := plan.Write(); err != nil {
			t.Fatal(err)
		}
	}
	for path := range old {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "playwright") || strings.Contains(string(data), "mine") {
			t.Errorf("%s keeps a server egzo does not write:\n%s", path, data)
		}
		if !strings.Contains(string(data), "egzo") {
			t.Errorf("%s has no egzo server:\n%s", path, data)
		}
	}
	state, _ := os.ReadFile(filepath.Join(o.Home, ".claude.json"))
	if strings.Contains(string(state), "mcpServers") {
		t.Errorf("egzo gives Claude Code's state file MCP servers: %s", state)
	}
}
