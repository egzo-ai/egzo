// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The plugin runs in OpenCode; here it runs in node, on events as OpenCode 2.6.7 sends them, against a control sidecar that writes down
// what it is told.
const openCodePluginTest = `import assert from "node:assert"
const told = []
globalThis.fetch = async (url, { body }) => { told.push([new URL(url).pathname, JSON.parse(body)]); return {} }
const { default: plugin } = await import("./egzo.mjs")
let wake
const queue = []
const send = async (type, data) => { queue.push({ type, data }); wake?.(); await new Promise((r) => setTimeout(r, 5)) }
await plugin.setup({
  session: { hook: async () => {} },
  event: { subscribe: async function* () { for (;;) { while (queue.length) yield queue.shift(); await new Promise((r) => (wake = r)) } } },
})
const job = (id, sessionID, status, more) => send("experimental.job.updated", { info: { id, sessionID, status, kind: "shell", title: id, ...more } })
const last = () => { const [path, body] = told.at(-1); return [path, body.state, body.if, body.background_tasks?.map((t) => t.type + " " + t.text)] }

// a job of a turn is told when the turn ends, and one that ended before is not
await send("session.execution.started", { sessionID: "main" })
const before = told.length
await job("foreground", "main", "running")
await job("foreground", "main", "completed")
await job("specs", "main", "running")
assert.equal(told.length, before, "nothing is told of a job in the middle of a turn")
await send("session.execution.succeeded", { sessionID: "main" })
assert.deepEqual(last(), ["/v1/state", "idle", undefined, ["shell specs"]])

// between two turns, a job that starts or ends is told at once, and only to an agent that is idle; its progress is not
await job("review", "main", "running", { kind: "subagent", description: "Review the parser", childSessionID: "child" })
assert.deepEqual(last(), ["/v1/activity", "idle", "idle", ["shell specs", "subagent Review the parser"]])
const settled = told.length
await job("review", "main", "running", { kind: "subagent", description: "Review the parser", progress: { message: "half" } })
// the subagent's own turn: the jobs in it are its foreground work
await send("session.execution.started", { sessionID: "child" })
await job("grep", "child", "running")
await job("grep", "child", "completed")
assert.equal(told.length, settled, JSON.stringify(told.slice(settled)))
await job("specs", "main", "completed")
assert.deepEqual(last(), ["/v1/activity", "idle", "idle", ["subagent Review the parser"]])
await job("review", "main", "cancelled", { kind: "subagent" })
assert.deepEqual(last(), ["/v1/activity", "idle", "idle", []])

// a report stays within what control reads
for (let i = 0; i < 60; i++) await job("big" + i, "main", "running", { title: "x".repeat(20000) })
assert.ok(JSON.stringify(told.at(-1)[1]).length < 20000)
process.exit(0)
`

func TestOpenCodePluginFollowsTheJobsThatOutliveATurn(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required to run the plugin's test in CI")
		}
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"egzo.mjs": openCodePlugin, "test.mjs": openCodePluginTest} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(node, "test.mjs")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+dir, "EGZO_CONTROL_URL=http://control:7777", "EGZO_AGENT=a", "EGZO_TOKEN=t", "EGZO_AHP=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
