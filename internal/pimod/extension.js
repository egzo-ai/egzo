// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// egzo's pi AHP extension: the harness-specific half of the AHP helper. It reports pi's main session to the helper as normalized
// events and turns the helper's prompt and cancel commands into pi.sendUserMessage and ctx.abort.

import http from "node:http"
import { randomUUID } from "node:crypto"
import {
  agentStartEvents,
  assistantEnded,
  beginPrompt,
  inputSteeringEvent,
  messageUpdateEvents,
  newTurnState,
  originFor,
  resetTurnState,
  sendChoice,
  stepEvent,
  toolExecutionEndEvent,
  toolExecutionStartEvents,
  turnEndEvent,
  usageEvent,
} from "./egzo-ahp-mapping.mjs"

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
const state = newTurnState()

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

function call(method, path, body, timeoutMs, signal) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      resolve({ status: 0, text: "" })
      return
    }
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
        res.on("end", () => {
          cleanup()
          resolve({ status: res.statusCode ?? 0, text })
        })
      },
    )
    const cleanup = () => {
      req.setTimeout(0)
      if (signal) signal.removeEventListener("abort", onAbort)
    }
    const onAbort = () => {
      cleanup()
      req.destroy()
      resolve({ status: 0, text: "" })
    }
    if (signal) signal.addEventListener("abort", onAbort, { once: true })
    if (timeoutMs) req.setTimeout(timeoutMs, () => req.destroy(new Error("timeout")))
    req.on("error", (err) => {
      cleanup()
      reject(err)
    })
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

function shownInput(input) {
  const shown = JSON.stringify(input ?? {})
  return shown.length > 400 ? shown.slice(0, 400) + "…" : shown
}

// waitForAnswer asks the helper for the chat's answer to a permission request: the answer, or undefined when the helper says it is gone
// (nothing waits for it there) or the terminal answered first and the request was aborted.
async function waitForAnswer(id, signal) {
  while (!signal?.aborted) {
    let r
    try {
      r = await call("GET", `/answer?boot=${encodeURIComponent(boot)}&id=${encodeURIComponent(id)}`, undefined, 35000, signal)
    } catch {
      if (signal?.aborted) return undefined
      await sleep(1000)
      continue
    }
    if (signal?.aborted) return undefined
    if (r.status === 200 && r.text) {
      let got
      try {
        got = JSON.parse(r.text)
      } catch {
        got = {}
      }
      if (got.gone) return undefined
      if (got.answer) return got.answer
    }
    await sleep(1000)
  }
  return undefined
}

// askPermission asks in the TUI and, when the helper is there, in the hub's chat too: the first answer wins. A chat answer aborts the
// TUI dialog (pi's confirm takes an AbortSignal), and a TUI answer aborts the long poll.
async function askPermission(event, ctx) {
  if (process.env.EGZO_PERMISSIONS === "bypass") return undefined
  if (!ctx?.hasUI) return { block: true, reason: "permissions: default needs a terminal to ask in" }
  const id = event.toolCallId || randomUUID()
  const agentId = event.parentToolCallId ? state.nestedAgents.get(event.parentToolCallId) : undefined
  emit({ kind: "permission", id, tool: event.toolName, input: event.input ?? {}, agentId })
  const controller = new AbortController()
  const chat = waitForAnswer(id, controller.signal).then((answer) => ({ chat: answer }))
  const tui = ctx.ui
    .confirm("Allow " + event.toolName + "?", shownInput(event.input), { signal: controller.signal })
    .then((ok) => ({ tui: Boolean(ok) }))
  const first = await Promise.race([tui, chat])
  if ("tui" in first) {
    controller.abort()
    if (!first.tui) return { block: true, reason: "The person denied this tool call in the terminal." }
    return undefined
  }
  if (first.chat) {
    controller.abort()
    if (first.chat.approved === true) return undefined
    const why =
      typeof first.chat.reasonMessage === "string" && first.chat.reasonMessage
        ? first.chat.reasonMessage
        : "The person denied this tool call, in egzo's chat."
    return { block: true, reason: why }
  }
  // nothing waits in the chat: let the terminal answer.
  const decided = await tui
  controller.abort()
  if (!decided.tui) return { block: true, reason: "The person denied this tool call in the terminal." }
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
          const choice = sendChoice(c.delivery, idle)
          if (choice === "steer") pi.sendUserMessage(text, { deliverAs: "steer" })
          else if (choice === "followUp") pi.sendUserMessage(text, { deliverAs: "followUp" })
          else pi.sendUserMessage(text)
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
  globalThis.__egzoAHPPermission = askPermission

  pi.on("session_start", async (_event, ctx) => {
    currentCtx = ctx
    resetTurnState(state)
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
    resetTurnState(state)
  })

  pi.on("session_info_changed", async (event) => {
    if (event?.name) emit({ kind: "title", title: event.name })
  })

  pi.on("input", async (event) => {
    state.lastInputSource = event.source || "interactive"
    const steering = inputSteeringEvent(state, event)
    if (steering) emit(steering)
    return { action: "continue" }
  })

  pi.on("before_agent_start", async (event) => {
    if (event.messageType !== "user") return
    const started = beginPrompt(state, {
      text: event.prompt ?? "",
      origin: originFor(state.lastInputSource),
      id: randomUUID(),
      now: Date.now(),
    })
    if (started) emit(started)
  })

  pi.on("agent_start", async () => {
    for (const event of agentStartEvents(state, { origin: originFor(state.lastInputSource), id: randomUUID(), now: Date.now() })) {
      emit(event)
    }
  })

  pi.on("turn_start", async (event) => {
    const step = stepEvent(state, event.turnIndex)
    if (step) emit(step)
  })

  pi.on("message_update", async (event) => {
    for (const update of messageUpdateEvents(state, event)) emit(update)
  })

  pi.on("message_end", async (event, ctx) => {
    const message = event.message
    if (!assistantEnded(state, message)) return
    const window = Number(ctx.model?.contextWindow ?? ctx.getContextUsage?.()?.contextWindow ?? 0)
    const usage = usageEvent(state, message, window)
    if (usage) emit(usage)
  })

  pi.on("tool_execution_start", async (event) => {
    for (const started of toolExecutionStartEvents(state, event, () => randomUUID())) emit(started)
  })

  pi.on("tool_execution_end", async (event) => {
    const result = toolExecutionEndEvent(state, event)
    if (result) emit(result)
  })

  pi.on("agent_settled", async (event) => {
    const ended = turnEndEvent(state, event.aborted, Date.now())
    if (ended) emit(ended)
  })
}
