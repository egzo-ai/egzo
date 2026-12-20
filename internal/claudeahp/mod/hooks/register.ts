// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// egzo's Claude Code mod: the in-process half of Claude Code's AHP adapter (internal/claudeahp). It runs inside the TUI's own process,
// loaded with --plugin-dir, and tells the adapter what happens in the session as it happens: the model's answer, thinking and tool
// arguments as they stream (turn.step), the turns, the prompts and where they came from, the tool calls and their results, the subagents,
// and the approvals and questions Claude Code asks about (its PermissionRequest, answered from the chat or the TUI, whichever is first).
// The other way, the adapter asks it to put a prompt in the TUI's own prompt box (the session holder then presses Enter, so Claude Code
// takes it as typed: a turn, or steering in a running one).
//
// Everything goes over the adapter's Unix socket: events are POSTed in order, one request at a time; commands and answers are long polls.
// The adapter writes this file with its socket's path in SOCKET. The mod never stands in Claude Code's way: when the adapter is not there
// it keeps what it has to say (up to a bound) and tries again, and every approval it waits for is answered in the TUI as well.

import type { EngineInterface, Register } from 'claude-code'

const SOCKET = '__EGZO_SOCKET__'
const BASE = 'http://egzo-claude-ahp'
// how many events wait for an adapter that is not there before the oldest are dropped
const KEPT = 20000

type Event = Record<string, unknown>

// boot tells this load of the mod from the one before (a reload, a restarted TUI): its events count from 1 again
const boot = Math.random().toString(36).slice(2) + Date.now().toString(36)
let seq = 0
let outbox: Event[] = []
let sending = false
let lost = 0
// the drafts a person had typed when the adapter's prompt took the box, put back once that prompt was submitted
let drafts: string[] = []
// the main loop's turn that runs, and its step: what a prompt submitted meanwhile steers
let running: string | undefined
// the tool calls Claude Code may ask about, by id: a PermissionRequest names the tool and its input, not the call
const calls = new Map<string, { tool: string; input: string; agentId?: string }>()

function emit($: EngineInterface, event: Event): void {
  seq += 1
  outbox.push({ ...event, seq, boot })
  if (outbox.length > KEPT) {
    lost += outbox.length - KEPT
    outbox = outbox.slice(outbox.length - KEPT)
  }
  void flush($)
}

// flush sends what waits, in order, one request at a time; it tries again while the adapter is away.
async function flush($: EngineInterface): Promise<void> {
  if (sending) return
  sending = true
  try {
    while (outbox.length > 0) {
      const batch = outbox.slice(0, 500)
      let sent = false
      try {
        const r = await $.http.fetch(BASE + '/events', {
          method: 'POST',
          socketPath: SOCKET,
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ boot, lost, events: batch }),
        })
        sent = r.ok
      } catch {
        sent = false
      }
      if (!sent) {
        await $.clock.sleep(500)
        continue
      }
      outbox = outbox.slice(batch.length)
      lost = 0
    }
  } finally {
    sending = false
  }
}

// contextWindow is the model's context window now, from the same figures Claude Code's status line shows (no request is made without a
// breakdown argument). Undefined when Claude Code does not say.
async function contextWindow($: EngineInterface): Promise<number | undefined> {
  try {
    const usage = await $.session.usage()
    const window = (usage as { context?: { window?: unknown } } | undefined)?.context?.window
    return typeof window === 'number' && Number.isFinite(window) && window > 0 ? window : undefined
  } catch {
    return undefined
  }
}

// stable is JSON with its keys sorted: the same input whatever order it was written in.
function stable(value: unknown): string {
  if (Array.isArray(value)) return '[' + value.map(stable).join(',') + ']'
  if (value && typeof value === 'object') {
    const o = value as Record<string, unknown>
    return '{' + Object.keys(o).sort().filter((k) => o[k] !== undefined).map((k) => JSON.stringify(k) + ':' + stable(o[k])).join(',') + '}'
  }
  return JSON.stringify(value) ?? 'null'
}

// commands takes what the adapter asks of the TUI, for as long as the mod is loaded.
async function commands($: EngineInterface): Promise<void> {
  let after = 0
  for (;;) {
    let list: { n: number; op: string; text?: string }[] = []
    try {
      const r = await $.http.fetch(`${BASE}/commands?boot=${boot}&after=${after}`, { socketPath: SOCKET })
      if (r.ok && r.text) list = JSON.parse(r.text).commands ?? []
      else await $.clock.sleep(1000)
    } catch {
      await $.clock.sleep(1000)
      continue
    }
    for (const c of list) {
      after = Math.max(after, c.n)
      if (c.op === 'fill') await fill($, c.n, c.text ?? '')
    }
  }
}

// fill puts a prompt in the prompt box, keeping what a person had typed there for after it was submitted.
async function fill($: EngineInterface, n: number, text: string): Promise<void> {
  let ok = false
  try {
    const box = await $.prompt.read()
    const filled = await $.prompt.fill({ text })
    ok = filled.isFilled
    if (ok && box.text.trim() !== '' && box.text !== text) drafts.push(box.text)
  } catch {
    ok = false
  }
  emit($, { kind: 'filled', n, ok })
}

// answer waits for the chat's answer to an approval or a question: a decision, or nothing when the TUI answered it (or the hook ended).
async function answer($: EngineInterface, id: string, signal: AbortSignal): Promise<Record<string, unknown> | undefined> {
  while (!signal.aborted) {
    try {
      const r = await $.http.fetch(`${BASE}/answer?boot=${boot}&id=${encodeURIComponent(id)}`, { socketPath: SOCKET })
      if (!r.ok) {
        await $.clock.sleep(1000)
        continue
      }
      const got = r.text ? JSON.parse(r.text) : {}
      if (got.gone) return undefined
      if (got.decision) return got.decision
    } catch {
      await $.clock.sleep(1000)
    }
  }
  return undefined
}

// result is what a tool's result says, for the chat: its text, and the record of a question's answers.
function result(tool: string, r: { text?: string; isError?: boolean; deny?: string; result?: unknown }): Event {
  const out: Event = { text: r.deny ?? r.text ?? '', isError: Boolean(r.isError) || r.deny !== undefined }
  if (tool === 'AskUserQuestion' && r.result !== undefined) out.record = r.result
  return out
}

export const register: Register = (on) => {
  on('session.start', async ($, e, next) => {
    const started = await next(e)
    emit($, { kind: 'ready', session: await $.session.id(), interactive: e.isInteractive })
    void commands($)
    return started
  })

  on('session.end', async ($, e, next) => {
    emit($, { kind: 'sessionEnd', reason: e.reason })
    return next(e)
  })

  on('prompt.submit', async ($, e, next) => {
    const entered = await next(e)
    if ('drop' in entered && entered.drop !== undefined) return entered
    emit($, {
      kind: 'prompt',
      text: entered.text ?? e.text,
      origin: e.origin.kind,
      plugin: 'name' in e.origin ? e.origin.name : undefined,
      turnId: e.turnId,
      meta: e.isMeta === true,
      command: e.command?.name,
    })
    const draft = drafts.shift()
    if (draft !== undefined && e.origin.kind === 'composer') void $.prompt.fill({ text: draft })
    return entered
  }).catch(($, e, next) => next(e))

  on('turn.start', async ($, e, next) => {
    if (e.agentId === undefined) running = e.turnId
    emit($, { kind: 'turnStart', turnId: e.turnId, text: e.text, agentId: e.agentId })
    return next(e)
  })

  on('turn.step', async function* ($, e, next) {
    const where = { turnId: e.turnId, step: e.index, agentId: e.agentId }
    emit($, { kind: 'step', ...where, model: e.model })
    const ids = new Map<number, string>()
    for await (const c of next(e)) {
      switch (c.kind) {
        case 'text':
          emit($, { kind: 'text', ...where, block: c.index, text: c.text })
          break
        case 'thinking':
          emit($, { kind: 'thinking', ...where, block: c.index, text: c.text })
          break
        case 'tool':
          ids.set(c.index, c.id)
          emit($, { kind: 'tool', ...where, block: c.index, id: c.id, name: c.name })
          break
        case 'input':
          emit($, { kind: 'input', ...where, block: c.index, id: ids.get(c.index), json: c.json })
          break
        case 'stop': {
          // only the main conversation's step: a subagent's usage is not the agent's context
          const window = e.agentId === undefined && c.usage !== undefined ? await contextWindow($) : undefined
          emit($, { kind: 'stop', ...where, stopReason: c.stopReason, usage: c.usage, contextWindow: window })
          break
        }
      }
      yield c
    }
  })

  on('turn.complete', async ($, e, next) => {
    if (running === e.turnId) running = undefined
    const done = await next(e)
    emit($, {
      kind: 'turnEnd',
      turnId: e.turnId,
      agentId: e.agentId,
      reason: e.reason,
      aborted: e.isAborted,
      answer: e.answer,
      durationMs: e.durationMs,
      refusal: e.reason === 'refusal' ? e.refusal : undefined,
    })
    return done
  })

  on('tool.call', async ($, e, next) => {
    const { tool, tool_use_id: id, agentId, requestMeta, ...input } = e as Record<string, unknown> & { tool: string; tool_use_id: string; agentId?: string }
    void requestMeta
    calls.set(id, { tool, input: stable(input), agentId })
    emit($, { kind: 'toolCall', id, tool, input, agentId })
    try {
      const r = await next(e)
      emit($, { kind: 'toolResult', id, tool, agentId, ...result(tool, r as never) })
      return r
    } catch (err) {
      emit($, { kind: 'toolResult', id, tool, agentId, text: String(err), isError: true })
      throw err
    } finally {
      calls.delete(id)
    }
  }).catch(($, e, next) => next(e))

  on('agent.spawn', async ($, e, next) => {
    const spawned = await next(e)
    if (spawned.deny === undefined && spawned.agentId) {
      emit($, { kind: 'agent', toolCallId: e.tool_use_id, agentId: spawned.agentId, description: e.description, type: e.subagentType })
    }
    return spawned
  }).catch(($, e, next) => next(e))

  // Claude Code shows its dialog and runs this at once: the chat can answer too, and the first answer wins. One answered in the TUI ends
  // the wait when the tool call's result comes (the adapter says it is gone).
  on('classic.PermissionRequest', async ($, e, next) => {
    const wanted = stable(e.tool_input ?? {})
    let id: string | undefined
    for (const [callId, call] of calls) {
      if (call.tool === e.tool_name && call.input === wanted) id = callId
    }
    if (id === undefined) {
      for (const [callId, call] of calls) if (call.tool === e.tool_name) id = callId
    }
    if (id === undefined) return next(e)
    emit($, { kind: 'permission', id, tool: e.tool_name, input: e.tool_input, agentId: calls.get(id)?.agentId })
    const decision = await answer($, id, next.signal)
    if (decision === undefined) return next(e)
    return { decision: decision as never }
  }).catch(($, e, next) => next(e))
}
