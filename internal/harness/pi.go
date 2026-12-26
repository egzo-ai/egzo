// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egzo-ai/egzo/internal/pimod"
)

type pi struct{}

func init() { register(pi{}) }

func (pi) Name() string       { return "pi" }
func (pi) IdleSignal() string { return "state" }

// Pi's footer shows the context meter once the TUI is up; its startup header offers the ctrl+o help.
func (pi) ReadyMarkers() []string { return []string{" (auto)", "ctrl+o more"} }

// ModelHosts are where pi calls the models of the providers egzo knows: Anthropic's API, OpenAI's API, ChatGPT and OpenCode.
func (pi) ModelHosts() []string {
	return []string{"api.anthropic.com", "api.openai.com", "chatgpt.com", "opencode.ai"}
}

// ContainerEnv carries nothing: the agent's stand-ins come from its egress profile in the variables the providers read
// (OPENCODE_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY...). Pi keeps its own defaults: on a restricted profile its
// pi.dev catalog refresh and version check simply fail, as any other denied host would.
func (pi) ContainerEnv() map[string]string {
	return map[string]string{}
}

// piExtension reports pi's life cycle to the control sidecar as egzo's states. It is a user-level pi extension, auto-loaded
// from ~/.pi/agent/extensions. It also grants project trust so a fresh instance starts at the prompt box. It gates no tool call:
// pi has no approval prompts, and egzo adds none.
const piExtension = `// Written by egzo: reports this agent's state to the control sidecar. Do not edit.
import { mkdirSync, writeFileSync } from "node:fs"
import { dirname } from "node:path"

const base = process.env.EGZO_CONTROL_URL
const agent = process.env.EGZO_AGENT
const token = process.env.EGZO_TOKEN
const readyFile = (process.env.HOME || "/home/agent") + "/.egzo/pi-ready"

async function state(name, report) {
  if (!base || !agent || !token) return
  try {
    await fetch(base + "/v1/state", {
      method: "POST",
      headers: {
        "content-type": "application/json",
        authorization: "Basic " + Buffer.from(agent + ":" + token).toString("base64"),
      },
      body: JSON.stringify({ state: name, ...report }),
      signal: AbortSignal.timeout(2000),
    })
  } catch {}
}

export default function (pi) {
  // Trust the project's workspaces: the person configured them in the project file, as Claude Code and Codex trust theirs.
  pi.on("project_trust", async () => ({ trusted: "yes" }))
  pi.on("session_start", async () => {
    try { mkdirSync(dirname(readyFile), { recursive: true }); writeFileSync(readyFile, "ready\n") } catch {}
    await state("idle", { reason: "session_start" })
  })
  pi.on("agent_start", async () => { await state("working", { reason: "agent_start" }) })
  pi.on("agent_settled", async () => { await state("idle", { reason: "agent_settled" }) })
  pi.on("ui_prompt_start", async (event) => { await state("blocked", { reason: event.kind || "ui_prompt" }) })
  pi.on("ui_prompt_end", async () => { await state("working", { reason: "ui_prompt_end" }) })
  pi.on("input", async (event) => {
    await state("working", { reason: "input", prompt: event.text ?? "" })
    return { action: "continue" }
  })
}
`

func (p pi) Plan(o Options, args []string) (Plan, error) {
	piDir := filepath.Join(o.Home, ".pi", "agent")
	// egzo's tools stay on the model's own tool list, not behind codemode's scripting tool: direct exposure.
	servers := map[string]any{
		"egzo": map[string]any{
			"url":      strings.TrimRight(o.ControlURL, "/") + "/mcp",
			"headers":  map[string]any{"Authorization": o.Authorization},
			"exposure": "direct",
		},
	}
	if o.hasBrowser() {
		servers["playwright"] = map[string]any{"command": browserCommand[0], "args": toAny(browserCommand[1:])}
	}
	command := append([]string{}, args...)
	if len(command) == 0 {
		command = []string{"pi"}
	}
	if filepath.Base(command[0]) == "pi" && !(len(command) > 1 && piSubcommands[command[1]]) {
		flags := []string{}
		if o.Model != "" {
			flags = append(flags, "--model", o.Model)
		}
		flags = append(flags, "--append-system-prompt", o.InstructionsFile)
		command = append([]string{command[0]}, append(flags, command[1:]...)...)
	}
	// Both files are generated whole at every start: mcp.json holds egzo's servers alone (it carries the agent's credentials), and
	// settings.json the template's settings: alone, since egzo's keys in it are refused (see OwnedSettings). What pi or a person saved
	// there lasts until the next start. pi's state is in files of its own (trust.json, the sessions), which egzo leaves alone.
	plan := Plan{
		Files: map[string]File{
			filepath.Join(piDir, "mcp.json"):              {Content: encodeJSON(map[string]any{"mcpServers": servers}), Mode: 0o600},
			filepath.Join(piDir, "settings.json"):         {Content: encodeJSON(generate(nil, o.Settings, nil)), Mode: 0o644},
			filepath.Join(piDir, "extensions", "egzo.js"): {Content: []byte(piExtension), Mode: 0o644},
			o.InstructionsFile:                            {Content: InstructionsFor(o)},
		},
		// pi's lock on settings.json is a directory next to it. One left by a pi that was killed counts as held for 10 seconds, and the pi
		// starting now would then run without the template's settings. No pi runs yet, so any lock there is left over.
		Remove:       []string{filepath.Join(piDir, "settings.json.lock")},
		Command:      command,
		InterruptKey: "\x1b",
		ReadyFile:    filepath.Join(o.Home, ".egzo", "pi-ready"),
	}
	endpoint := filepath.Join(o.Home, AHPEndpointFile)
	ahpExtension := filepath.Join(piDir, "extensions", "egzo-ahp.js")
	ahpMapping := filepath.Join(piDir, "extensions", "egzo-ahp-mapping.mjs")
	if !o.AHP {
		plan.Remove = append(plan.Remove, endpoint, ahpExtension, ahpMapping)
		return plan, nil
	}
	// The main session is named now: pi --session-id opens it if it exists and creates it otherwise, so a restart continues it.
	mainFile := filepath.Join(o.Home, ".egzo", "main-session")
	main := ""
	if o.ReadFile != nil {
		if data, err := o.ReadFile(mainFile); err == nil {
			main = strings.TrimSpace(string(data))
		}
	}
	if !validPiSession(main) {
		main = newPiSession()
		plan.Files[mainFile] = File{Content: []byte(main + "\n"), Mode: 0o644}
	}
	if command := onPiSession(plan.Command, main); len(command) != len(plan.Command) {
		plan.Command = command
		plan.Prompt = []string{"egzo", "agent", "ahp", "--prompt"}
	}
	token := newAHPToken()
	described, _ := json.Marshal(AHPEndpoint{
		URL:         fmt.Sprintf("ws://127.0.0.1:%d%s", piAHPPort, piAHPPath),
		Token:       token,
		MainSession: mainFile,
	})
	plan.Files[endpoint] = File{Content: described, Mode: 0o600}
	plan.Files[ahpExtension] = File{Content: pimod.Extension(AHPExtensionSocket(o.Home)), Mode: 0o644}
	plan.Files[ahpMapping] = File{Content: pimod.Mapping(), Mode: 0o644}
	plan.Background = []string{"egzo", "agent", "ahp-helper", "serve"}
	return plan, nil
}

// SettingsTarget: a template's settings: are written into pi's settings.json, which egzo generates at every start.
func (pi) SettingsTarget() string { return "pi's ~/.pi/agent/settings.json" }

// OwnedSettings are the keys of pi's settings.json that egzo's command line decides. egzo writes no other key there: its MCP servers
// are in mcp.json, its extensions are files in extensions/, and its instructions are --append-system-prompt.
func (pi) OwnedSettings() []OwnedSetting {
	return []OwnedSetting{
		{"defaultModel", "use the template's model: (provider/model)"},
		{"defaultProvider", "use the template's model: (provider/model)"},
	}
}

// Pi serves AHP through egzo's own pi extension (internal/pimod) and the generic AHP helper; the TUI stays.
func (pi) AHP() AHPMode { return AHPMode{Terminal: true} }

const (
	piAHPPort = 8767
	piAHPPath = "/ahp"
)

// piSubcommands are pi's subcommands: a command that runs one is not the TUI, and is left as it is.
var piSubcommands = map[string]bool{
	"install": true, "remove": true, "uninstall": true, "update": true, "list": true, "config": true, "auth": true, "mcp": true,
	"export": true,
}

// onPiSession starts pi's TUI on a session: `pi --session-id ID`, the rest of the command after it. A command that is not pi's TUI,
// prints and exits, or already says which session, is left as it is.
func onPiSession(command []string, session string) []string {
	if len(command) == 0 || filepath.Base(command[0]) != "pi" {
		return command
	}
	for i, arg := range command[1:] {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "-c", "--continue", "-r", "--resume", "--session", "--session-id", "--fork", "--session-dir", "--no-session",
			"-p", "--print", "--mode", "--export":
			return command
		}
		if i == 0 && piSubcommands[arg] {
			return command
		}
	}
	return append([]string{command[0], "--session-id", session}, command[1:]...)
}

// validPiSession takes what pi takes as a session id: letters, numbers, '.', '_' and '-', starting and ending with a letter or number.
func validPiSession(id string) bool {
	if id == "" {
		return false
	}
	for i, r := range id {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if i == 0 || i == len(id)-1 {
			if !letter && !digit {
				return false
			}
			continue
		}
		if !letter && !digit && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// newPiSession names a main session: egzo's id is a UUID with an egzo prefix, made of the characters pi accepts.
func newPiSession() string {
	return "egzo-" + newAHPToken()[:32]
}
