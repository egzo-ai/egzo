// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

type codex struct{}

func init() { register(codex{}) }

func (codex) Name() string       { return "codex" }
func (codex) IdleSignal() string { return "state" }

// Codex's composer says "To get started, describe a task" until the first message, and "Ask Codex to do anything" after.
func (codex) ReadyMarkers() []string {
	return []string{"describe a task", "Ask Codex to do anything"}
}

// EnvCodexAuth carries the auth.json of a ChatGPT sign-in into a new agent: the stand-ins of the project's sign-in,
// which work only through the proxy. Spawn sets it when the project has one.
const EnvCodexAuth = "EGZO_CODEX_AUTH"

// codexBrowserEnv is what the browser's server needs of the agent's environment. Codex starts an MCP server with a short list of
// variables and the ones named here: without the proxy, Chromium looks hosts up itself, and the sandbox has no DNS.
var codexBrowserEnv = []string{"HTTPS_PROXY", "https_proxy", "NO_PROXY", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE"}

// SignInHost is chatgpt.com, where Codex sends a ChatGPT sign-in's token: the built-in `chatgpt` covers it, and a service of
// the user's that replaces it must too. Another OAuth service of the profile (`claude`, of Claude Code agents that share it) is not Codex's.
func (codex) SignInHost() string { return "chatgpt.com" }

// ModelHosts are where Codex calls the model: chatgpt.com with a ChatGPT sign-in, api.openai.com with an API key (the `openai` service).
func (codex) ModelHosts() []string { return []string{"chatgpt.com", "api.openai.com"} }

// SignInEnv carries Codex's auth.json, which `egzo agent run` writes when there is none (Plan).
func (codex) SignInEnv(s SignIn) map[string]string {
	return map[string]string{EnvCodexAuth: CodexAuth(s.Access, s.Refresh, s.ID, s.Refreshed.UTC().Format(time.RFC3339))}
}

// ContainerEnv carries nothing: the stand-in of an OpenAI API key comes in OPENAI_API_KEY, from the `openai` service.
func (codex) ContainerEnv() map[string]string { return map[string]string{} }

// codexHooks are the hooks that report Codex's life cycle as egzo's states. Codex reads a hook's output: a Stop hook
// that exits 0 must print JSON, so every one prints an empty object. SessionStart runs at the first prompt, not when the
// TUI comes up: the session holder reports the first idle once the TUI is ready.
var codexHooks = []struct{ event, state string }{
	{"SessionStart", "idle"},
	{"UserPromptSubmit", "working"},
	{"PreToolUse", "working"},
	{"PostToolUse", "working"},
	{"PermissionRequest", "blocked"},
	{"Stop", "idle"},
}

// SettingsTarget: a template's settings: are written into Codex's config.toml, which egzo generates at every start.
func (codex) SettingsTarget() string { return "Codex's ~/.codex/config.toml" }

// OwnedSettings are the keys egzo writes in config.toml that a template may not set. The others egzo sets (check_for_update_on_startup,
// analytics.enabled, sandbox_mode) are defaults: a template's settings: that set them win.
func (codex) OwnedSettings() []OwnedSetting {
	return []OwnedSetting{
		{"mcp_servers.egzo", "egzo's MCP server is how the agent reaches control"},
		{"mcp_servers.playwright", "egzo registers the browser's MCP server"},
		{"hooks", "egzo's hooks report the agent's state"},
		{"developer_instructions", "egzo gives the agent its instructions there; use the template's prompt:"},
		{"projects", "egzo trusts the agent's workspaces there"},
		{"model", "use the template's model:"},
		{"features.use_agent_identity", "an identity Codex would register and sign with is a credential the agent would hold"},
	}
}

func (codex) checkSettingValue(_ string, value any) string {
	if value == nil {
		return "Codex's config is TOML, which has no null"
	}
	return ""
}

// codexDefaults are what egzo starts Codex with unless the template's settings: set the same key: no update check, no analytics, and
// no sandbox of Codex's own (the container is the sandbox).
func codexDefaults() map[string]any {
	return map[string]any{
		"check_for_update_on_startup": false,
		"analytics":                   map[string]any{"enabled": false},
		"sandbox_mode":                "danger-full-access",
	}
}

// Plan generates Codex's config.toml whole at every start: egzo's defaults, the template's settings: over them, and egzo's own keys. What
// Codex or a person wrote there since the last start is gone (a model chosen in the TUI, a notice it will show again), and so is a
// config.toml an image shipped: the template's settings: are where Codex's configuration goes. Hooks egzo writes are not ones a person
// reviewed, so Codex runs them only with --dangerously-bypass-hook-trust: egzo wrote them, and they only report the agent's state. No
// approval_policy: Codex asks with its own default unless the template's settings: say otherwise.
func (c codex) Plan(o Options, args []string) (Plan, error) {
	owned := map[string]any{
		"features": map[string]any{"use_agent_identity": false}, // an identity Codex would register and sign with is a credential the agent holds
		"mcp_servers": map[string]any{
			"egzo": map[string]any{
				"url":          strings.TrimRight(o.ControlURL, "/") + "/mcp",
				"http_headers": map[string]any{"Authorization": o.Authorization},
			},
		},
		"developer_instructions": string(InstructionsFor(o)),
	}
	if o.Model != "" {
		owned["model"] = o.Model
	}
	dirs := append([]string{}, o.Workspaces...)
	if o.Workdir != "" {
		dirs = append(dirs, o.Workdir)
	}
	sort.Strings(dirs)
	projects := map[string]any{}
	for _, dir := range slices.Compact(dirs) {
		projects[dir] = map[string]any{"trust_level": "trusted"}
	}
	if len(projects) > 0 {
		owned["projects"] = projects
	}
	hooks := map[string]any{}
	for _, hook := range codexHooks {
		command := stateCommand(hook.state, hook.event) + " >/dev/null 2>&1; echo '{}'"
		hooks[hook.event] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 10}}}}
	}
	owned["hooks"] = hooks
	if o.hasBrowser() {
		owned["mcp_servers"].(map[string]any)["playwright"] = map[string]any{
			"command": browserCommand[0], "args": toAny(browserCommand[1:]), "env_vars": toAny(codexBrowserEnv),
		}
	}
	config, err := tomlDocument(generate(codexDefaults(), o.Settings, owned))
	if err != nil {
		return Plan{}, fmt.Errorf("settings: %w", err)
	}

	command := append([]string{}, args...)
	if len(command) == 0 {
		command = []string{"codex"}
	}
	if filepath.Base(command[0]) == "codex" {
		command = append([]string{command[0], "--dangerously-bypass-hook-trust"}, command[1:]...)
	}

	files := map[string]File{
		// it holds the agent's credentials for control
		filepath.Join(o.Home, ".codex", "config.toml"): {Content: config, Mode: 0o600},
	}
	// auth.json is Codex's: it rewrites it at every refresh. egzo writes one when there is none, with stand-ins
	// for a ChatGPT sign-in the project has, or the agent's stand-in for the key of the `openai` service. A home kept
	// from an earlier instance holds that instance's stand-in, which the proxy no longer swaps: it is written again.
	authPath := filepath.Join(o.Home, ".codex", "auth.json")
	key := o.env("OPENAI_API_KEY")
	_, err = os.Stat(authPath)
	switch {
	case os.IsNotExist(err) && o.env(EnvCodexAuth) != "":
		files[authPath] = File{Content: []byte(o.env(EnvCodexAuth)), Mode: 0o600}
	case key != "" && (os.IsNotExist(err) || staleStandIn(authPath, key)):
		auth, _ := json.Marshal(map[string]any{"auth_mode": "apikey", "OPENAI_API_KEY": key})
		files[authPath] = File{Content: auth, Mode: 0o600}
	}
	return Plan{
		Files:        files,
		Command:      command,
		InterruptKey: "\x1b",
		Dirs:         []string{filepath.Join(o.Home, ".codex")},
	}, nil
}

// tomlString writes s as a TOML basic string: quotes and backslashes escaped, control characters as \uXXXX.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// CodexAuth is the auth.json of a ChatGPT sign-in, made of the stand-ins of the project's sign-in.
func CodexAuth(access, refresh, id, lastRefresh string) string {
	data, _ := json.Marshal(map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": nil,
		"tokens":         map[string]any{"id_token": id, "access_token": access, "refresh_token": refresh},
		"last_refresh":   lastRefresh,
	})
	return string(data)
}

// standInPrefix starts every stand-in the proxy derives (internal/proxy/standins.go).
const standInPrefix = "egzo-ph-"

// staleStandIn says whether the auth.json at path holds an egzo stand-in for the API key other than key.
func staleStandIn(path, key string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var auth struct {
		Key string `json:"OPENAI_API_KEY"`
	}
	if json.Unmarshal(data, &auth) != nil {
		return false
	}
	return strings.HasPrefix(auth.Key, standInPrefix) && auth.Key != key
}
