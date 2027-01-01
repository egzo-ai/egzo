// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

type openCode struct{}

func init() { register(openCode{}) }

func (openCode) Name() string       { return "opencode" }
func (openCode) IdleSignal() string { return "state" }

// OpenCode draws its prompt box ("Ask anything…") before it has loaded its agents and models, and until it has, Enter submits nothing
// and leaves the typed line in the box. The line under the box, "<agent> · <model> <provider>", is drawn only once both are there: its
// "·" is the marker.
func (openCode) ReadyMarkers() []string { return []string{"·"} }

// ContainerEnv carries nothing: the agent's stand-in comes in the variable of its provider (OPENCODE_API_KEY,
// ANTHROPIC_API_KEY...), and the proxy swaps it for the key.
func (openCode) ContainerEnv() map[string]string { return map[string]string{} }

// openCodePlugin reports OpenCode's life cycle to the control sidecar as egzo's states. It is an OpenCode 2 plugin: a default
// export with a setup function, a hook on the prompt and the server's event stream.
const openCodePlugin = `// Written by egzo: reports this agent's state to the control sidecar. Do not edit.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { dirname } from "node:path"

const base = process.env.EGZO_CONTROL_URL
const agent = process.env.EGZO_AGENT
const token = process.env.EGZO_TOKEN
// In AHP mode egzo shows one session of the agent, its main session: the first one OpenCode creates. Its id is kept in a file of the home,
// and only its life cycle is the agent's state; sessions opened after it still work, and egzo does not count them.
const ahp = process.env.EGZO_AHP === "1"
const mainFile = (process.env.HOME || "/home/agent") + "/.egzo/main-session"
const readyFile = (process.env.HOME || "/home/agent") + "/.egzo/opencode-ready"
let main = null
// known reads the main session's id until it is there: this can load before egzo has stored the one OpenCode gave it.
function known() {
  if (ahp && !main) try { main = readFileSync(mainFile, "utf8").trim() || null } catch {}
  return main
}
known()
function sessionOf(event) {
  return event?.data?.sessionID ?? event?.properties?.sessionID ?? event?.properties?.info?.id ?? event?.sessionID
}
function created(event) {
  if (!ahp || event.type !== "session.created" || known()) return
  const id = sessionOf(event)
  if (!id || event?.data?.parentID || event?.properties?.info?.parentID) return
  main = id
  try { mkdirSync(dirname(mainFile), { recursive: true }); writeFileSync(mainFile, id + "\n") } catch {}
}
// mine says whether an event is about the agent's state: every event, unless egzo knows a main session and the event is about another.
function mine(event) {
  if (!ahp || !known()) return true
  const id = sessionOf(event)
  return !id || id === main
}

// The jobs that run (shells, subagents), by id, and the sessions in the middle of a turn. An event does not say whether a job is in the
// background: one of a session whose turn is over is. Control shortens what it keeps; the cuts here keep a report within what it reads.
const jobs = new Map()
const turns = new Set()
function backgroundTasks() {
  return [...jobs.values()].filter((job) => !turns.has(job.sessionID)).slice(0, 32)
    .map((job) => ({ type: job.kind, text: (job.description || job.title || job.command || "").slice(0, 400) }))
}
// jobChanged follows a job, and says whether the tasks of an idle agent changed: a job of a turn is reported when the turn ends.
function jobChanged(job) {
  if (!job?.id || (ahp && known() && job.sessionID !== main)) return false
  const known = jobs.has(job.id)
  if (job.status === "running") jobs.set(job.id, job)
  else jobs.delete(job.id)
  return known !== jobs.has(job.id) && !turns.has(job.sessionID)
}

async function post(path, body) {
  if (!base || !agent || !token) return
  try {
    await fetch(base + path, {
      method: "POST",
      headers: {
        "content-type": "application/json",
        authorization: "Basic " + Buffer.from(agent + ":" + token).toString("base64"),
      },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(2000),
    })
  } catch {}
}
const state = (name, report) => post("/v1/state", { state: name, ...report })

export default {
  id: "egzo",
  async setup(ctx) {
    // The plugin loading is the moment the TUI is up and waiting: OpenCode only creates a session when the first prompt is sent.
    // In AHP mode, a main session of an earlier start that is not there any more is made again, where the agent works: the TUI starts on
    // it (-s), and the chat has it before anybody types.
    if (ahp && main) {
      const there = await ctx.session.get({ sessionID: main }).catch(() => null)
      if (!there) {
        const location = process.env.EGZO_AHP_DIRECTORY ? { location: { directory: process.env.EGZO_AHP_DIRECTORY } } : {}
        await ctx.session.create({ id: main, ...location }).catch(() => {})
      }
    }
    // It loads once OpenCode's server is up, which can be after the TUI drew its prompt box: egzo types nothing before this file is there.
    try { mkdirSync(dirname(readyFile), { recursive: true }); writeFileSync(readyFile, "ready\n") } catch {}
    state("idle", { reason: "started" })
    await ctx.session.hook("prompt", (event) => mine(event) && state("working", { reason: "prompt", prompt: event.prompt?.text ?? "" }))
    const stop = new AbortController()
    void (async () => {
      try {
        for await (const event of ctx.event.subscribe({ signal: stop.signal })) {
          created(event)
          if (!mine(event)) continue
          switch (event.type) {
            // A turn that ends is session.execution.*: OpenCode 2 declares session.idle and session.status but does not send them
            // (anomalyco/opencode#55358); they are handled for the day it does.
            case "session.execution.started":
              turns.add(sessionOf(event))
              break
            case "session.execution.succeeded":
            case "session.execution.failed":
            case "session.execution.interrupted":
            case "session.idle":
              turns.delete(sessionOf(event))
              await state("idle", { reason: event.type, background_tasks: backgroundTasks() })
              break
            // A job that starts or ends between two turns changes what an idle agent shows, never its activity: "if" keeps an agent that
            // works working.
            case "experimental.job.updated":
              if (jobChanged(event.data?.info)) await post("/v1/activity", { state: "idle", if: "idle", background_tasks: backgroundTasks() })
              break
            case "session.status":
              if ((event.properties?.status?.type ?? event.properties?.status) === "idle") await state("idle", { reason: event.type })
              break
            case "permission.asked":
              await state("blocked", { reason: "permission" })
              break
            case "form.created":
              await state("blocked", { reason: "question" })
              break
            case "permission.replied":
            case "form.replied":
            case "form.cancelled":
              await state("working", { reason: event.type })
              break
          }
        }
      } catch {}
    })()
    return () => stop.abort()
  },
}
`

// Plan generates OpenCode's opencode.json whole at every start: egzo's defaults, the template's settings: over them, and egzo's own keys
// (its MCP servers, the instructions, the model and, in AHP mode, the AHP plugin). What OpenCode or a person wrote there since the last
// start is gone, and so is an opencode.json an image shipped: the template's settings: are where OpenCode's configuration goes.
func (o openCode) Plan(opts Options, args []string) (Plan, error) {
	// OpenCode puts an MCP server's tools behind Code Mode's `execute` unless told otherwise. egzo's tools stay on the model's own
	// tool list, by the names the instructions use; the browser's many tools are left to Code Mode, where they take no context.
	servers := map[string]any{
		"egzo": map[string]any{
			"type":     "remote",
			"url":      strings.TrimRight(opts.ControlURL, "/") + "/mcp",
			"headers":  map[string]any{"Authorization": opts.Authorization},
			"codemode": false,
		},
	}
	if opts.hasBrowser() {
		servers["playwright"] = map[string]any{"type": "local", "command": toAny(browserCommand)}
	}
	defaults := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"update":  "disable",
		"share":   "disabled",
	}
	owned := map[string]any{
		"instructions": []any{opts.InstructionsFile},
		"mcp":          map[string]any{"servers": servers},
	}
	// No permissions: OpenCode asks with its own defaults unless the template's settings: say otherwise.
	if opts.Model != "" {
		owned["model"] = opts.Model
	}
	command := append([]string{}, args...)
	if len(command) == 0 {
		command = []string{"opencode"}
	}
	configPath := filepath.Join(opts.Home, ".config", "opencode", "opencode.json")
	instructions := InstructionsFor(opts)
	plan := Plan{
		Files: map[string]File{
			filepath.Join(opts.Home, ".config", "opencode", "plugins", "egzo.js"): {Content: []byte(openCodePlugin)},
			opts.InstructionsFile: {Content: instructions},
		},
		Command:      command,
		InterruptKey: "\x1b",
		ReadyFile:    filepath.Join(opts.Home, ".egzo", "opencode-ready"),
	}
	// it holds the agent's credentials for control, and in AHP mode the AHP server's token
	write := func() {
		plan.Files[configPath] = File{Content: encodeJSON(generate(defaults, opts.Settings, owned)), Mode: 0o600}
	}
	endpoint := filepath.Join(opts.Home, AHPEndpointFile)
	if !opts.AHP || opts.Exists == nil || !opts.Exists(OpenCodeAHPPlugin) {
		// Not in AHP mode, or an image without the plugin (one derived from the stock image that removed it): no AHP server, and
		// `egzo agent ahp` says so. What an earlier run wrote must not point at a server that is not there.
		plan.Remove = append(plan.Remove, endpoint)
		write()
		return plan, nil
	}
	token := newAHPToken()
	for key, value := range openCodeAHPConfig(token) {
		owned[key] = value
	}
	write()
	// The main session is made now, not when OpenCode makes its first session: OpenCode makes one for a first prompt only, and an agent
	// with no task gets none until someone types, so its chat would have nothing to show and nowhere to send the first prompt. The plan's
	// setup makes it, in the agent's directory, before the TUI starts on it (-s), so the TUI and the chat are the same session from the
	// start. OpenCode names it: its free models refuse a session under a name of ours. The name is kept in the home: a restart continues it.
	mainFile := filepath.Join(opts.Home, ".egzo", "main-session")
	main := ""
	if opts.ReadFile != nil {
		if data, err := opts.ReadFile(mainFile); err == nil {
			main = strings.TrimSpace(string(data))
		}
	}
	if startsOwnSession(plan.Command) {
		// The TUI shows the session it is started on only if the session is there when it starts: one made after stays off its screen
		// until someone types. So the background server the TUI would start is started first, with the same configuration (the AHP plugin
		// in opencode.json), and the main session is made in it.
		session := map[string]any{}
		if opts.Workdir != "" {
			session["location"] = map[string]any{"directory": opts.Workdir}
		}
		plan.Setup = append(plan.Setup, []string{"opencode", "service", "start"})
		if validOpenCodeSession(main) {
			session["id"] = main // OpenCode takes making a session that is there as a no-op
			body, _ := json.Marshal(session)
			plan.Setup = append(plan.Setup, []string{"sh", "-c", `exec opencode api POST /api/session -d "$1" >/dev/null`, "sh", string(body)})
			plan.Command = append([]string{plan.Command[0], "-s", main}, plan.Command[1:]...)
		} else {
			body, _ := json.Marshal(session)
			plan.Remove = append(plan.Remove, mainFile)
			plan.Setup = append(plan.Setup, []string{"sh", "-c", makeMainSession, "sh", mainFile, string(body)})
			plan.Command = append([]string{"sh", "-c", startOnMainSession, "sh", mainFile}, plan.Command...)
		}
		// The task and egzo's lines start turns of the main session through the AHP server, not typed: the TUI on a session draws no
		// "Ask anything" to say it takes input, and the ready file comes from the server, which starts before the TUI, so typing would
		// be a guess (a line typed while the TUI still loads the session is lost). A turn the AHP server starts is in the chat from its
		// first event, and the TUI shows it all the same: it is its session.
		plan.Prompt = []string{"egzo", "agent", "ahp", "--prompt"}
	}
	plan.Env = map[string]string{"EGZO_AHP_DIRECTORY": opts.Workdir}
	described, _ := json.Marshal(AHPEndpoint{
		URL:         fmt.Sprintf("ws://127.0.0.1:%d%s", openCodeAHPPort, openCodeAHPPath),
		Token:       token,
		MainSession: mainFile,
	})
	plan.Files[endpoint] = File{Content: described, Mode: 0o600}
	return plan, nil
}

// OpenCode serves AHP through egzo's fork of the opencode-ahp plugin (https://github.com/egzo-ai/opencode-ahp), which the stock image
// installs here. It runs inside OpenCode's server, the background service the TUI starts, so it sees the TUI's own sessions.
const OpenCodeAHPPlugin = "/usr/local/lib/node_modules/opencode-ahp"

const (
	openCodeAHPPort = 8765
	openCodeAHPPath = "/ahp"
)

// AHP: the plugin leaves the TUI where it is.
func (openCode) AHP() AHPMode { return AHPMode{Terminal: true} }

// openCodeAHPConfig is what egzo adds to opencode.json in AHP mode, which the background service reads like the TUI. The plugin listens on
// the loopback only, asks for the token, serves no terminal and no changeset (the hub shows the chat), and the project's location is
// never unloaded for being idle, which would stop the listener (an AHP connection is not activity to OpenCode).
func openCodeAHPConfig(token string) map[string]any {
	return map[string]any{
		"experimental": map[string]any{"location_idle_timeout": false},
		"plugins": []any{map[string]any{
			"package": OpenCodeAHPPlugin,
			"options": map[string]any{
				"host": "127.0.0.1", "port": openCodeAHPPort, "path": openCodeAHPPath, "token": token,
				"capabilities": map[string]any{"terminals": false, "changesets": false, "automations": false},
			},
		}},
	}
}

// SettingsTarget: a template's settings: are written into OpenCode's opencode.json, which egzo generates at every start.
func (openCode) SettingsTarget() string { return "OpenCode's opencode.json" }

// OwnedSettings are the keys egzo writes in OpenCode's config: its MCP servers, the instructions, the plugins and the AHP plumbing.
// update and share are defaults in opencode.json: a template's settings: that set them win.
func (openCode) OwnedSettings() []OwnedSetting {
	return []OwnedSetting{
		{"mcp.servers.egzo", "egzo's MCP server is how the agent reaches control"},
		{"mcp.servers.playwright", "egzo registers the browser's MCP server"},
		{"instructions", "egzo gives the agent its instructions there; use the template's prompt:"},
		{"plugins", "egzo loads its AHP plugin there"},
		{"experimental.location_idle_timeout", "egzo's AHP server needs it off"},
		{"model", "use the template's model:"},
	}
}

// validOpenCodeSession takes what OpenCode takes as a session id (Session.ID: it starts with "ses"), in the characters egzo writes and
// `egzo agent ahp` reads back.
func validOpenCodeSession(id string) bool {
	if !strings.HasPrefix(id, "ses") || len(id) > 100 {
		return false
	}
	for _, r := range id {
		if !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// makeMainSession has OpenCode make a session ($2 is the request) and keeps the id it answers in the file $1.
const makeMainSession = `id=$(opencode api POST /api/session -d "$2" | grep -oE '"id" *: *"ses[A-Za-z0-9_-]*"' | head -n 1 | cut -d '"' -f 4)
[ -n "$id" ] || { echo "OpenCode made no session" >&2; exit 1; }
mkdir -p "$(dirname "$1")" && echo "$id" > "$1"`

// startOnMainSession runs the command after $1 on the session the file $1 names. Without one the TUI starts as it does by itself, and the
// first session it makes becomes the main one (egzo's plugin).
const startOnMainSession = `main=$(cat "$1" 2>/dev/null); program=$2; shift 2; exec "$program" ${main:+-s "$main"} "$@"`

// openCodeSubcommands are OpenCode's subcommands: a command that runs one is not the TUI, and is left as it is.
var openCodeSubcommands = map[string]bool{
	"upgrade": true, "update": true, "uninstall": true, "acp": true, "api": true, "debug": true, "auth": true, "mcp": true, "plugin": true,
	"models": true, "stats": true, "mini": true, "run": true, "session": true, "service": true, "serve": true, "web": true, "export": true,
	"import": true, "github": true, "agent": true,
}

// startsOwnSession says whether a command is OpenCode's TUI on a session of its own choice: not another program or subcommand, nor one that
// already says which session (-s, --session, -c, --continue).
func startsOwnSession(command []string) bool {
	if len(command) == 0 || filepath.Base(command[0]) != "opencode" {
		return false
	}
	for _, arg := range command[1:] {
		name, _, _ := strings.Cut(arg, "=")
		if name == "-s" || name == "--session" || name == "-c" || name == "--continue" || openCodeSubcommands[arg] {
			return false
		}
	}
	return true
}
