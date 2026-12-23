// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// egzo's pi AHP extension: the harness-specific half of the AHP helper. It reports pi's main session to the helper as normalized
// events and turns the helper's prompt and cancel commands into pi.sendUserMessage and ctx.abort.

import http from "node:http"
import { randomUUID } from "node:crypto"

const SOCKET = '__EGZO_SOCKET__'
const KEPT = 20000

const boot = Math.random().toString(36).slice(2) + Date.now().toString(36)
let seq = 0
let outbox = []
let sending = false
let lost = 0
let commandGen = 0
let helperEpoch = ""
let currentCtx = null
let activeTurn = null
let currentStep = 0
let lastInputSource = "interactive"
let toolBlocks = new Map()
let lastAssistant = { stop: undefined, error: undefined }

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

function call(method, path, body, timeoutMs) {
  return new Promise((resolve, reject) => {
    const payload = body === undefined ? null : Buffer.from(JSON.stringify(body))
    const req = http.request(
      {
        socketPath: SOCKET,
        path,
        method,
        headers: payload ? { "content-type": "application/json", "content-length": payload.length } : {},
      },
      (res) => {
        let text = ""
        res.setEncoding("utf8")
        res.on("data", (chunk) => (text += chunk))
        res.on("end", () => resolve({ status: res.statusCode ?? 0, text }))
      },
    )
    if (timeoutMs) req.setTimeout(timeoutMs, () => req.destroy(new Error("timeout")))
    req.on("error", reject)
    if (payload) req.write(payload)
    req.end()
  })
}

function emit(event) {
  seq += 1
  outbox.push({ ...event, seq, boot })
  if (outbox.length > KEPT) {
    lost += outbox.length - KEPT
    outbox = outbox.slice(outbox.length - KEPT)
  }
  void flush()
}

async function flush() {
  if (sending) return
  sending = true
  try {
    while (outbox.length > 0) {
      const batch = outbox.slice(0, 500)
      let sent = false
      try {
        const r = await call("POST", "/events", { boot, lost, events: batch }, 5000)
        sent = r.status >= 200 && r.status < 300
      } catch {
        sent = false
      }
      if (!sent) {
        await sleep(500)
        continue
      }
      outbox = outbox.slice(batch.length)
      lost = 0
    }
  } finally {
    sending = false
  }
}

function originFor(source) {
  if (source === "interactive") return "composer"
  if (source === "extension") return "extension"
  return source || "pi"
}

function textOf(value) {
  if (typeof value === "string") return value
  if (value && typeof value === "object") {
    if (Array.isArray(value.content)) {
      const parts = value.content.map((c) => (typeof c === "string" ? c : c?.text ?? "")).filter(Boolean)
      if (parts.length > 0) return parts.join("\n")
    }
    if (typeof value.output === "string") return value.output
    try {
      return JSON.stringify(value)
    } catch {}
  }
  return value === undefined || value === null ? "" : String(value)
}

function blockOf(event) {
  if (event.toolCall) return event.toolCall
  const index = event.contentIndex
  if (typeof index === "number" && event.partial?.content) return event.partial.content[index]
  return undefined
}

async function pollCommands(pi, ctx, gen) {
  let after = 0
  for (;;) {
    if (gen !== commandGen) return
    let data
    try {
      const r = await call("GET", `/commands?boot=${encodeURIComponent(boot)}&after=${after}`, undefined, 35000)
      if (gen !== commandGen) return
      if (r.status !== 200 || !r.text) {
        await sleep(1000)
        continue
      }
      data = JSON.parse(r.text)
    } catch {
      await sleep(1000)
      continue
    }
    if (gen !== commandGen) return
    if (data.epoch && data.epoch !== helperEpoch) {
      helperEpoch = data.epoch
      after = 0
      continue
    }
    for (const c of data.commands ?? []) {
      if (gen !== commandGen) return
      after = Math.max(after, c.n)
      if (c.op === "prompt") {
        const text = c.text ?? ""
        try {
          const idle = currentCtx ? currentCtx.isIdle() : true
          if (c.delivery === "steer") pi.sendUserMessage(text, { deliverAs: "steer" })
          else if (idle) pi.sendUserMessage(text)
          else pi.sendUserMessage(text, { deliverAs: "followUp" })
          emit({ kind: "commandResult", n: c.n, ok: true, epoch: helperEpoch })
        } catch (err) {
          emit({ kind: "commandResult", n: c.n, ok: false, error: String(err), epoch: helperEpoch })
        }
      } else if (c.op === "cancel") {
        try {
          currentCtx?.abort?.()
        } catch {}
        emit({ kind: "commandResult", n: c.n, ok: true, epoch: helperEpoch })
      } else {
        emit({ kind: "commandResult", n: c.n, ok: false, error: `unknown command ${c.op}`, epoch: helperEpoch })
      }
    }
  }
}

export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    currentCtx = ctx
    emit({
      kind: "ready",
      session: ctx.sessionManager.getSessionId(),
      provider: "pi",
      interactive: ctx.hasUI,
    })
    const name = ctx.sessionManager.getSessionName?.() || pi.getSessionName?.()
    if (name) emit({ kind: "title", title: name })
    const gen = ++commandGen
    void pollCommands(pi, ctx, gen)
  })

  pi.on("session_shutdown", async (event) => {
    commandGen += 1
    emit({ kind: "sessionEnd", reason: event?.reason || "shutdown" })
  })

  pi.on("session_info_changed", async (event) => {
    if (event?.name) emit({ kind: "title", title: event.name })
  })

  pi.on("input", async (event) => {
    lastInputSource = event.source || "interactive"
    if (activeTurn && event.text && event.streamingBehavior) {
      emit({
        kind: "prompt",
        text: event.text,
        origin: originFor(event.source),
        turnId: activeTurn.id,
      })
    }
    return { action: "continue" }
  })

  pi.on("before_agent_start", async (event) => {
    if (event.messageType !== "user") return
    if (!activeTurn) {
      activeTurn = {
        id: randomUUID(),
        text: event.prompt ?? "",
        origin: originFor(lastInputSource),
        step: 0,
        started: Date.now(),
      }
      lastAssistant = { stop: undefined, error: undefined }
      toolBlocks = new Map()
      emit({ kind: "prompt", text: activeTurn.text, origin: activeTurn.origin })
    }
  })

  pi.on("agent_start", async () => {
    if (!activeTurn) {
      activeTurn = { id: randomUUID(), text: "", origin: originFor(lastInputSource), step: 0, started: Date.now() }
      emit({ kind: "prompt", text: "", origin: activeTurn.origin })
    }
    if (activeTurn.startedAt === undefined) activeTurn.startedAt = Date.now()
    emit({ kind: "turnStart", turnId: activeTurn.id, text: activeTurn.text })
  })

  pi.on("turn_start", async (event) => {
    if (!activeTurn) return
    activeTurn.step = typeof event.turnIndex === "number" ? event.turnIndex : 0
    currentStep = activeTurn.step
    emit({ kind: "step", turnId: activeTurn.id, step: currentStep })
  })

  pi.on("message_update", async (event) => {
    if (!activeTurn) return
    const u = event.assistantMessageEvent
    if (!u) return
    const where = { turnId: activeTurn.id, step: currentStep, block: typeof u.contentIndex === "number" ? u.contentIndex : 0 }
    switch (u.type) {
      case "text_delta":
        if (u.delta) emit({ kind: "text", ...where, text: u.delta })
        break
      case "thinking_delta":
        if (u.delta) emit({ kind: "thinking", ...where, text: u.delta })
        break
      case "toolcall_start": {
        const block = blockOf(u)
        if (block?.id) {
          toolBlocks.set(where.block, block.id)
          emit({ kind: "tool", ...where, id: block.id, name: block.name || "tool" })
        }
        break
      }
      case "toolcall_delta": {
        const id = toolBlocks.get(where.block)
        if (id && u.delta) emit({ kind: "input", ...where, id, json: u.delta })
        break
      }
    }
  })

  pi.on("message_end", async (event, ctx) => {
    const message = event.message
    if (message?.role !== "assistant") return
    lastAssistant.stop = message.stopReason
    lastAssistant.error = message.errorMessage
    if (!activeTurn || !message.usage) return
    const u = message.usage
    const window = Number(ctx.model?.contextWindow ?? ctx.getContextUsage?.()?.contextWindow ?? 0)
    emit({
      kind: "usage",
      turnId: activeTurn.id,
      step: currentStep,
      usage: {
        inputTokens: Number(u.input ?? 0),
        outputTokens: Number(u.output ?? 0),
        cacheReadTokens: Number(u.cacheRead ?? 0),
        cacheWriteTokens: Number(u.cacheWrite ?? 0),
        model: message.model ?? "",
      },
      contextWindow: Number.isFinite(window) ? window : 0,
    })
  })

  pi.on("tool_execution_start", async (event) => {
    if (!activeTurn) return
    emit({
      kind: "toolCall",
      turnId: activeTurn.id,
      id: event.toolCallId,
      tool: event.toolName,
      input: event.args ?? {},
      agentId: event.parentToolCallId ? event.parentToolCallId : undefined,
    })
  })

  pi.on("tool_execution_end", async (event) => {
    if (!activeTurn) return
    emit({
      kind: "toolResult",
      id: event.toolCallId,
      tool: event.toolName,
      text: textOf(event.result),
      isError: Boolean(event.isError),
    })
  })

  pi.on("agent_settled", async (event) => {
    if (!activeTurn) return
    let reason = "complete"
    let error
    if (event.aborted || lastAssistant.stop === "aborted") reason = "cancelled"
    else if (lastAssistant.stop === "error") {
      reason = "error"
      error = lastAssistant.error || "the model returned an error"
    }
    emit({
      kind: "turnEnd",
      turnId: activeTurn.id,
      reason,
      error,
      aborted: Boolean(event.aborted),
      durationMs: Date.now() - activeTurn.started,
    })
    activeTurn = null
    toolBlocks = new Map()
    lastAssistant = { stop: undefined, error: undefined }
  })
}
