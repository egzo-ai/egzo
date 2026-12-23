// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func piAHPOptions(t *testing.T) Options {
	o := options(t)
	o.AHP = true
	o.ReadFile = os.ReadFile
	return o
}

func TestPiInAHPModeStartsItsTUIOnAMainSessionItNames(t *testing.T) {
	o := piAHPOptions(t)
	mainFile := filepath.Join(o.Home, ".egzo", "main-session")
	plan, err := pi{}.Plan(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	written, ok := plan.Files[mainFile]
	if !ok {
		t.Fatalf("the main session is named before the harness starts: %v", keys(plan.Files))
	}
	main := strings.TrimSpace(string(written.Content))
	if !validPiSession(main) {
		t.Fatalf("main session %q is not a pi session id", main)
	}
	if want := []string{"pi", "--session-id", main, "--append-system-prompt", o.InstructionsFile}; !reflect.DeepEqual(plan.Command, want) {
		t.Errorf("command = %v, want %v", plan.Command, want)
	}
	if !reflect.DeepEqual(plan.Prompt, []string{"egzo", "agent", "ahp", "--prompt"}) {
		t.Errorf("prompt = %v, want turns started through AHP", plan.Prompt)
	}
	if !reflect.DeepEqual(plan.Background, []string{"egzo", "agent", "ahp-helper", "serve"}) {
		t.Errorf("background = %v, want the generic helper", plan.Background)
	}
	var endpoint AHPEndpoint
	file := plan.Files[filepath.Join(o.Home, AHPEndpointFile)]
	if err := json.Unmarshal(file.Content, &endpoint); err != nil {
		t.Fatal(err)
	}
	if endpoint.URL != "ws://127.0.0.1:8767/ahp" || len(endpoint.Token) < 32 || endpoint.MainSession != mainFile || file.Mode != 0o600 {
		t.Errorf("endpoint = %+v (mode %o)", endpoint, file.Mode)
	}
	extension := string(plan.Files[filepath.Join(o.Home, ".pi", "agent", "extensions", "egzo-ahp.js")].Content)
	socket := AHPExtensionSocket(o.Home)
	if !strings.Contains(extension, `const SOCKET = "`+socket+`"`) || strings.Contains(extension, "__EGZO_SOCKET__") {
		t.Errorf("the pi extension does not name the helper socket")
	}
	if !strings.Contains(extension, `from "./egzo-ahp-mapping.mjs"`) {
		t.Errorf("the pi extension does not import its mapping module")
	}
	mapping := plan.Files[filepath.Join(o.Home, ".pi", "agent", "extensions", "egzo-ahp-mapping.mjs")]
	if len(mapping.Content) == 0 || mapping.Mode != 0o644 || !strings.Contains(string(mapping.Content), "export function turnEndEvent") {
		t.Errorf("the pi mapping module is not written next to the extension")
	}
	for _, want := range []string{`provider: "pi"`, `"session_start"`, `"before_agent_start"`, `"agent_settled"`, `"message_update"`, `"tool_execution_start"`, `"tool_execution_end"`, `"input"`, "sendUserMessage", ".abort?.()", "/commands?boot=", "/events", "__egzoAHPPermission", "/answer?boot="} {
		if !strings.Contains(extension, want) {
			t.Errorf("the pi AHP extension lacks %s", want)
		}
	}

	// a restart keeps the session and the extension
	if err := plan.Write(); err != nil {
		t.Fatal(err)
	}
	again, _ := pi{}.Plan(o, nil)
	if _, rewritten := again.Files[mainFile]; rewritten {
		t.Error("a main session already named is kept, not named again")
	}
	if !reflect.DeepEqual(again.Command[1:3], []string{"--session-id", main}) {
		t.Errorf("after a restart, command = %v", again.Command)
	}
	var second AHPEndpoint
	_ = json.Unmarshal(again.Files[filepath.Join(o.Home, AHPEndpointFile)].Content, &second)
	if second.Token == endpoint.Token {
		t.Error("each start has a token of its own")
	}
}

func TestPiInAHPModeLeavesAChosenSessionOrAnotherCommandAlone(t *testing.T) {
	for _, args := range [][]string{
		{"pi", "--continue"},
		{"pi", "-c"},
		{"pi", "-r"},
		{"pi", "--session", "abc"},
		{"pi", "--session-id", "abc"},
		{"pi", "--fork", "abc"},
		{"pi", "-p", "hello"},
		{"pi", "--mode", "rpc"},
		{"pi", "update"},
		{"pi", "mcp", "list"},
		{"bash"},
	} {
		plan, _ := pi{}.Plan(piAHPOptions(t), args)
		if strings.Contains(strings.Join(plan.Command, " "), "--session-id egzo-") {
			t.Errorf("%v got a named session: %v", args, plan.Command)
		}
		if args[0] == "pi" && len(args) > 1 && piSubcommands[args[1]] {
			if !reflect.DeepEqual(plan.Command, args) {
				t.Errorf("subcommand %v became %v", args, plan.Command)
			}
		}
	}
	plan, _ := pi{}.Plan(piAHPOptions(t), []string{"/usr/local/bin/pi", "--thinking", "high"})
	joined := strings.Join(plan.Command, " ")
	if !strings.Contains(joined, "--session-id egzo-") || !strings.Contains(joined, "--append-system-prompt") || !strings.Contains(joined, "--thinking high") {
		t.Errorf("command = %v", plan.Command)
	}
}

func TestPiOutOfAHPModeHasNoSessionOrAdapter(t *testing.T) {
	o := options(t)
	plan, _ := pi{}.Plan(o, nil)
	if plan.Background != nil || plan.Prompt != nil || strings.Contains(strings.Join(plan.Command, " "), "--session-id") {
		t.Errorf("plan = %v %v %v", plan.Background, plan.Prompt, plan.Command)
	}
	for _, path := range []string{AHPEndpointFile, ".pi/agent/extensions/egzo-ahp.js", ".pi/agent/extensions/egzo-ahp-mapping.mjs"} {
		if !contains(plan.Remove, filepath.Join(o.Home, path)) {
			t.Errorf("what an earlier run wrote for AHP is not removed: %s in %v", path, plan.Remove)
		}
	}
}

func TestAPiSessionIDIsValid(t *testing.T) {
	for i := 0; i < 50; i++ {
		if id := newPiSession(); !validPiSession(id) {
			t.Fatalf("%q", id)
		}
	}
	for _, bad := range []string{"", "egzo/../x", "-abc", "abc-", "a b", "a:b"} {
		if validPiSession(bad) {
			t.Errorf("%q", bad)
		}
	}
	for _, good := range []string{"egzo-abc123", "abc.def_ghi-1"} {
		if !validPiSession(good) {
			t.Errorf("%q", good)
		}
	}
}
func TestPiExtensionFailsClosedOnProjectTrustAndPermissions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required to run the pi extension tests in CI")
		}
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	extension := filepath.Join(dir, "egzo.js")
	if err := os.WriteFile(extension, []byte(piExtension), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `import assert from "node:assert/strict"
const mod = await import(new URL("file://" + process.argv[2]).href)
const handlers = new Map()
mod.default({ on(name, fn) { handlers.set(name, fn) } })
const mode = process.env.EGZO_PERMISSIONS
const trust = await handlers.get("project_trust")({}, {})
if (mode === "bypass") {
  assert.deepEqual(trust, { trusted: "yes" })
  let asked = false
  const out = await handlers.get("tool_call")({ toolName: "bash", input: { command: "x" } }, { hasUI: true, ui: { confirm: async () => { asked = true; return false } } })
  assert.equal(out, undefined)
  assert.equal(asked, false)
} else {
  assert.deepEqual(trust, { trusted: "undecided" })
  const blocked = await handlers.get("tool_call")({ toolName: "bash", input: { command: "x" } }, { hasUI: false, ui: { confirm: async () => true } })
  assert.equal(blocked.block, true)
  let title, detail
  const denied = await handlers.get("tool_call")({ toolName: "bash", input: { command: "touch x" } }, { hasUI: true, ui: { confirm: async (t, m) => { title = t; detail = m; return false } } })
  assert.equal(title, "Allow bash?")
  assert.match(detail, /touch x/)
  assert.equal(denied.block, true)
  assert.match(denied.reason, /denied/)
  const allowed = await handlers.get("tool_call")({ toolName: "bash", input: {} }, { hasUI: true, ui: { confirm: async () => true } })
  assert.equal(allowed, undefined)
  globalThis.__egzoAHPPermission = async (event) => ({ blockedBy: event.toolName })
  const delegated = await handlers.get("tool_call")({ toolName: "bash", input: {} }, { hasUI: true, ui: { confirm: async () => true } })
  assert.deepEqual(delegated, { blockedBy: "bash" })
  delete globalThis.__egzoAHPPermission
}
`
	runner := filepath.Join(dir, "test.mjs")
	if err := os.WriteFile(runner, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", "default", "weird", "bypass"} {
		name := mode
		if name == "" {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			var env []string
			for _, item := range os.Environ() {
				if !strings.HasPrefix(item, "EGZO_PERMISSIONS=") {
					env = append(env, item)
				}
			}
			if mode != "" {
				env = append(env, "EGZO_PERMISSIONS="+mode)
			}
			cmd := exec.Command(node, runner, extension)
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the pi state extension test failed: %v\n%s", err, out)
			}
		})
	}
}
