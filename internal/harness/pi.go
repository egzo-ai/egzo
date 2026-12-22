// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"path/filepath"
	"strings"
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
// (OPENCODE_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY...). The update check is off so a fresh agent does not call pi.dev.
func (pi) ContainerEnv(bool) map[string]string {
	return map[string]string{"PI_SKIP_VERSION_CHECK": "1"}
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

export default function (pi) {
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
    if (event.source === "extension") return { action: "continue" }
    await state("working", { reason: "input", prompt: event.text ?? "" })
    return { action: "continue" }
  })
}
`

func (p pi) Plan(o Options, args []string) (Plan, error) {
	piDir := filepath.Join(o.Home, ".pi", "agent")
	settings := map[string]any{
		"defaultProjectTrust": "always",
		"enableAnalytics":     false,
	}
	// egzo's tools stay on the model's own tool list, not behind codemode's scripting tool: direct exposure.
	mcp := map[string]any{
		"mcpServers": map[string]any{
			"egzo": map[string]any{
				"url":      strings.TrimRight(o.ControlURL, "/") + "/mcp",
				"headers":  map[string]any{"Authorization": o.Authorization},
				"exposure": "direct",
			},
		},
	}
	command := append([]string{}, args...)
	if len(command) == 0 {
		command = []string{"pi"}
	}
	if filepath.Base(command[0]) == "pi" {
		flags := []string{}
		if o.Model != "" {
			flags = append(flags, "--model", o.Model)
		}
		flags = append(flags, "--append-system-prompt", o.InstructionsFile)
		command = append([]string{command[0]}, append(flags, command[1:]...)...)
	}
	encode := func(value any) []byte { out, _ := json.MarshalIndent(value, "", "  "); return out }
	return Plan{
		Files: map[string]File{
			filepath.Join(piDir, "settings.json"):         {Content: encode(settings), Mode: 0o644, Merge: true},
			filepath.Join(piDir, "mcp.json"):              {Content: encode(mcp), Mode: 0o600, Merge: true, Replace: [][]string{{"mcpServers", "egzo"}}},
			filepath.Join(piDir, "extensions", "egzo.js"): {Content: []byte(piExtension), Mode: 0o644},
			o.InstructionsFile:                            {Content: InstructionsFor(o)},
		},
		Command:      command,
		InterruptKey: "\x1b",
		ReadyFile:    filepath.Join(o.Home, ".egzo", "pi-ready"),
	}, nil
}
