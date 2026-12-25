// A stand-in for the Anthropic Messages API that does not think: it scripts the turns the Claude Code AHP specs need, and streams every
// answer in small pieces, a moment apart, the way the API does, so what streams can be told from what comes whole.
//   node claude_ahp_stub.mjs <port> <log>
// The turn's prompt (the last plain user text, Claude Code's own reminders left out) picks the script:
//   "tell me a story"   thinking, then a story in pieces
//   "run a command"     a Bash call that needs an approval (touch /tmp/ran-by-the-model), then what it said
//   "ask me"            an AskUserQuestion, then the answer it got
//   "slow work"         two Bash calls that sleep (each needs an approval), then a closing text: a turn long enough to steer and to stop
//   "use a subagent"    the Agent tool; the subagent (whose prompt starts "sub:") runs a Bash call that needs an approval
//   "use an egzo tool"  the egzo MCP tool that lists messages (for a scripted MCP tool call)
//   "use codemode"      pi's codemode tool, whose script runs a bash call of its own (touch /tmp/made-by-codemode): a nested call
//   "[check ]egzo message m…"  egzo's line: fetches the message (get_message), resolves it when it is a request, then says so
//   anything else       a short greeting
// A background task's notification gets "Noted.", a request with no tools (a title) a title. Every request is a JSON line in the log: the
// prompt, the tool results it carried, and the steering Claude Code gave the model with it ("The user sent a new message ...").
import fs from "node:fs"
import http from "node:http"

const [port, log] = process.argv.slice(2)
const STORY = "Once upon a time, a small agent lived in a container. It streamed its answers, word by word, to a hub far away. The end."

function texts(message) {
  if (typeof message.content === "string") return [message.content]
  return (message.content ?? []).filter((b) => b.type === "text").map((b) => b.text)
}

function results(message) {
  if (!Array.isArray(message.content)) return []
  return message.content
    .filter((b) => b.type === "tool_result")
    .map((b) => (Array.isArray(b.content) ? b.content.map((c) => c.text ?? "").join("") : String(b.content ?? "")))
}

// what a person wrote in a user message: its text less Claude Code's reminders, notifications and interruption markers
function plainOf(message) {
  return texts(message).filter((t) => !t.startsWith("<system-reminder>") && !t.startsWith("<command-") && !t.includes("<task-notification>")
    && !t.startsWith("[Request interrupted") && !t.includes("sent a new message while you were working"))
}

// the turn's prompt: the last thing a person wrote (after an interrupted turn, Claude Code sends it with the stopped tool's result)
function promptOf(messages) {
  let prompt = ""
  for (const m of messages ?? []) {
    if (m.role !== "user") continue
    const plain = plainOf(m)
    if (plain.length > 0) prompt = plain[plain.length - 1].trim()
  }
  return prompt
}

function script(request) {
  const messages = request.messages ?? []
  const tools = (request.tools ?? []).map((t) => t.name)
  if (tools.length === 0) return { blocks: [{ type: "text", text: "A scripted session" }] }
  // pi may end a request with a system message carrying the thinking level: the tool results and steering are in the last message with content.
  const hasContent = (m) => (typeof m.content === "string" ? m.content.length > 0 : Array.isArray(m.content) && m.content.length > 0)
  const last = [...messages].reverse().find((m) => m.role !== "system" && hasContent(m)) ?? { content: [] }
  const lastText = JSON.stringify(last.content)
  if (lastText.includes("task-notification") || lastText.includes("SYSTEM NOTIFICATION")) return { blocks: [{ type: "text", text: "Noted." }] }
  const prompt = promptOf(messages)
  // pi calls its shell tool "bash" (lowercase) and takes only command and timeout; Claude Code's is "Bash" with description.
  const shellName = tools.includes("bash") ? "bash" : "Bash"
  const shellCall = (command, description) => ({ type: "tool_use", name: shellName, input: shellName === "bash" ? { command } : { command, description } })
  // the results of the stub's own calls; after an interrupted turn Claude Code sends the stopped call's result with the next prompt
  const carried = results(last)
  const interrupted = carried.some((r) => r.includes("doesn't want to proceed") || r.includes("interrupted"))
  const done = interrupted && plainOf(last).length > 0 ? [] : carried
  if (prompt.startsWith("sub:")) {
    if (done.length > 0) return { blocks: [{ type: "text", text: "Subagent done." }] }
    return { blocks: [shellCall("touch /tmp/made-by-the-subagent && echo from the subagent", "The subagent's step")] }
  }
  const announced = prompt.match(/^(?:check )?egzo message (m[0-9a-f]{32})/)
  if (announced) {
    const egzo = (name, input) => ({ type: "tool_use", name: tools.find((tool) => tool.endsWith(name)) ?? name, input: { id: announced[1], ...input } })
    if (done.length === 0) return { blocks: [egzo("get_message", {})] }
    if (/"kind":\s*"request"/.test(done[0])) return { blocks: [egzo("resolve", { text: "all done", outcome: "done" })] }
    return { blocks: [{ type: "text", text: "Handled." }] }
  }
  if (done.length > 0) {
    if (done[0].trim() === "first") return { blocks: [shellCall("sleep 6; touch /tmp/slow-work; echo second", "Wait more")] }
    return { blocks: [{ type: "text", text: `Tool said: ${done[0].slice(0, 300)}` }] }
  }
  if (prompt === "tell me a story") return { blocks: [{ type: "thinking", thinking: "A short story will do." }, { type: "text", text: STORY }] }
  if (prompt === "run a command") {
    return { blocks: [{ type: "text", text: "Running it." }, shellCall("touch /tmp/ran-by-the-model && echo ran", "Make the marker")] }
  }
  if (prompt === "use an egzo tool") {
    const egzo = tools.find((name) => name.endsWith("list_messages"))
    return { blocks: egzo ? [{ type: "tool_use", name: egzo, input: {} }] : [{ type: "text", text: "no egzo tool was offered" }] }
  }
  if (prompt === "use codemode") {
    return { blocks: [{ type: "tool_use", name: "codemode",
      input: { code: 'const r = await tools.bash({ command: "touch /tmp/made-by-codemode && echo nested" }); return r.output' } }] }
  }
  if (prompt === "ask me") {
    return { blocks: [{ type: "tool_use", name: "AskUserQuestion", input: { questions: [{ question: "Which color do you like?", header: "Color", multiSelect: false,
      options: [{ label: "Red", description: "warm" }, { label: "Blue", description: "cool" }] }] } }] }
  }
  if (prompt === "slow work") return { blocks: [shellCall("sleep 6; touch /tmp/slow-work; echo first", "Wait")] }
  if (prompt === "use a subagent") {
    const agent = tools.includes("Agent") ? "Agent" : "Task"
    return { blocks: [{ type: "tool_use", name: agent, input: { description: "Look around", prompt: "sub: look around", subagent_type: "general-purpose" } }] }
  }
  return { blocks: [{ type: "text", text: "Hello from the scripted model." }] }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
let ids = 0

async function stream(res, blocks) {
  const send = (event, data) => res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)
  res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-cache" })
  ids += 1
  send("message_start", { type: "message_start", message: { id: `msg_spec_${ids}`, type: "message", role: "assistant", model: "claude-opus-5-5", content: [],
    stop_reason: null, usage: { input_tokens: 100, output_tokens: 1, cache_read_input_tokens: 50, cache_creation_input_tokens: 0 } } })
  let stop = "end_turn"
  for (const [i, b] of blocks.entries()) {
    if (b.type === "text") {
      send("content_block_start", { type: "content_block_start", index: i, content_block: { type: "text", text: "" } })
      for (let at = 0; at < b.text.length; at += 12) {
        send("content_block_delta", { type: "content_block_delta", index: i, delta: { type: "text_delta", text: b.text.slice(at, at + 12) } })
        await sleep(150)
      }
    } else if (b.type === "thinking") {
      send("content_block_start", { type: "content_block_start", index: i, content_block: { type: "thinking", thinking: "" } })
      send("content_block_delta", { type: "content_block_delta", index: i, delta: { type: "thinking_delta", thinking: b.thinking } })
      send("content_block_delta", { type: "content_block_delta", index: i, delta: { type: "signature_delta", signature: "c2lnbmVk" } })
      await sleep(150)
    } else {
      stop = "tool_use"
      ids += 1
      send("content_block_start", { type: "content_block_start", index: i, content_block: { type: "tool_use", id: `toolu_spec_${ids}`, name: b.name, input: {} } })
      const json = JSON.stringify(b.input)
      for (let at = 0; at < json.length; at += 24) {
        send("content_block_delta", { type: "content_block_delta", index: i, delta: { type: "input_json_delta", partial_json: json.slice(at, at + 24) } })
        await sleep(30)
      }
    }
    send("content_block_stop", { type: "content_block_stop", index: i })
  }
  send("message_delta", { type: "message_delta", delta: { stop_reason: stop, stop_sequence: null }, usage: { output_tokens: 20 } })
  send("message_stop", { type: "message_stop" })
  res.end()
}

http
  .createServer((req, res) => {
    let body = ""
    req.on("data", (c) => (body += c))
    req.on("end", async () => {
      const path = (req.url ?? "").split("?")[0]
      // pi v1.11's Anthropic client appends /v1/messages to the base URL as configured (models.json carries .../v1): accept both.
      if (req.method === "POST" && path.endsWith("/v1/messages/count_tokens")) {
        res.writeHead(200, { "content-type": "application/json" })
        return res.end(JSON.stringify({ input_tokens: 100 }))
      }
      if (req.method !== "POST" || !path.endsWith("/v1/messages")) {
        res.writeHead(200, { "content-type": "application/json" })
        return res.end("{}")
      }
      const request = JSON.parse(body || "{}")
      const messages = request.messages ?? []
      const last = messages[messages.length - 1] ?? { content: [] }
      const steering = texts(last).filter((t) => t.includes("sent a new message while you were working"))
      const { blocks } = script(request)
      fs.appendFileSync(log, JSON.stringify({ prompt: promptOf(messages), tools: (request.tools ?? []).length, results: results(last), steering,
        answered: blocks.map((b) => b.type === "text" ? b.text.slice(0, 80) : b.name ?? b.type) }) + "\n")
      if (request.stream) return stream(res, blocks)
      res.writeHead(200, { "content-type": "application/json" })
      res.end(JSON.stringify({ id: "msg_spec", type: "message", role: "assistant", model: "claude-opus-5-5", stop_reason: "end_turn",
        content: blocks.filter((b) => b.type === "text"), usage: { input_tokens: 100, output_tokens: 20 } }))
    })
  })
  .listen(Number(port), "127.0.0.1", () => fs.appendFileSync(log, JSON.stringify({ listening: Number(port) }) + "\n"))
