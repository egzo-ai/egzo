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
func (pi) ContainerEnv(bool) map[string]string {
	return map[string]string{}
}

// piExtension reports pi's life cycle to the control sidecar as egzo's states. It is a user-level pi extension, auto-loaded
// from ~/.pi/agent/extensions. It also grants project trust so a fresh instance starts at the prompt box.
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

const permissions = () => process.env.EGZO_PERMISSIONS === "bypass" ? "bypass" : "default"
const shownInput = (input) => {
  const shown = JSON.stringify(input ?? {})
  return shown.length > 400 ? shown.slice(0, 400) + "…" : shown
}

export default function (pi) {
  // Bypass mode keeps the fresh-instance behaviour: trust the project and start at the prompt. With permissions: default the person
  // decides (pi's own defaultProjectTrust is ask), so a cloned repository's .pi extensions and settings are never loaded unasked.
  pi.on("project_trust", async () => ({ trusted: permissions() === "bypass" ? "yes" : "undecided" }))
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
  // Pi has no permission prompts of its own: with permissions: default, ask before every tool call. In AHP mode the AHP extension
  // answers this by asking in the TUI and in the hub's chat at once; without it the TUI is the only place.
  pi.on("tool_call", async (event, ctx) => {
    if (permissions() !== "default") return
    const ask = globalThis.__egzoAHPPermission
    if (typeof ask === "function") {
      try {
        return await ask(event, ctx)
      } catch {
        return { block: true, reason: "egzo could not ask for this tool call's permission" }
      }
    }
    if (!ctx.hasUI) return { block: true, reason: "permissions: default needs a terminal to ask in" }
    const ok = await ctx.ui.confirm("Allow " + event.toolName + "?", shownInput(event.input))
    if (!ok) return { block: true, reason: "The person denied this tool call in the terminal." }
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
	mcpPath := filepath.Join(piDir, "mcp.json")
	var replace [][]string
	entry := map[string]any{"command": browserCommand[0], "args": toAny(browserCommand[1:])}
	if value, present, wholesale := o.browserServer(mcpPath, []string{"mcpServers"}, entry, ownsPiBrowser); present {
		servers["playwright"] = value
		if wholesale {
			replace = [][]string{{"mcpServers", "playwright"}}
		}
	}
	mcp := map[string]any{"mcpServers": servers}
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
	encode := func(value any) []byte { out, _ := json.MarshalIndent(value, "", "  "); return out }
	plan := Plan{
		Files: map[string]File{
			mcpPath: {Content: encode(mcp), Mode: 0o600, Merge: true, Replace: replace},
			filepath.Join(piDir, "extensions", "egzo.js"): {Content: []byte(piExtension), Mode: 0o644},
			o.InstructionsFile: {Content: InstructionsFor(o)},
		},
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

// Pi serves AHP through egzo's own pi extension (internal/pimod) and the generic AHP helper; the TUI stays.
func (pi) AHP() AHPMode { return AHPMode{Terminal: true} }

const (
	piAHPPort = 8767
	piAHPPath = "/ahp"
)

// ownsPiBrowser says whether a pi playwright entry is egzo's own: the command is egzo and the arguments start with egzo agent browser.
func ownsPiBrowser(existing any) bool {
	server, _ := existing.(map[string]any)
	args, _ := server["args"].([]any)
	return server["command"] == browserCommand[0] && startsWith(args, browserCommand[1:])
}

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
