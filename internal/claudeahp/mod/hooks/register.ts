// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// egzo's Claude Code mod: the in-process half of the AHP helper for Claude Code. It runs inside the TUI's own process, loaded with
// --plugin-dir, and tells the harness-agnostic Go helper what happens in the session as it happens: the model's answer, thinking and
// tool arguments as they stream, the turns, the prompts and where they came from, the tool calls and their results, the subagents, and
// the approvals and questions Claude Code asks about. It also turns the helper's generic commands into Claude Code's own actions:
// putting a prompt in the prompt box and asking the helper to press Enter (so Claude Code takes it as typed, or steers the running
// turn), asking the helper to press Escape to stop a turn, and answering a PermissionRequest from the chat.
//
// Everything goes over the helper's Unix socket: events are POSTed in order, one request at a time; commands and answers are long polls.
// The adapter writes this file with its socket's path in SOCKET. The mod never stands in Claude Code's way: when the helper is not there
// it keeps what it has to say (up to a bound) and tries again, and every approval it waits for is answered in the TUI as well.

import type { EngineInterface, Register } from 'claude-code'
import { answersFor, answersOf, createTitleReader, describeTool, inputRequest, shownPrompt, turnEndFor } from './mapping.js'

const SOCKET = '__EGZO_SOCKET__'
const TRANSCRIPT = '__EGZO_TRANSCRIPT__'
const BASE = 'http://egzo-ahp-helper'
// how many events wait for a helper that is not there before the oldest are dropped
const KEPT = 20000

type Event = Record<string, unknown>

// boot tells this load of the mod from the one before (a reload, a restarted TUI): its events count from 1 again
const boot = Math.random().toString(36).slice(2) + Date.now().toString(36)
let seq = 0
let outbox: Event[] = []
let sending = false
let lost = 0
// the drafts a person had typed when a helper prompt took the box, put back once that prompt was submitted
let drafts: string[] = []
// the main loop's turn that runs, and its step: what a prompt submitted meanwhile steers
let running: string | undefined
// the origin of the prompt that started the turn (a background task's notification is shown by its summary)
let promptOrigin = ''
// the transcript's title watcher: a generation is one session load, so an earlier watcher stops when the session changes
let titleGen = 0
let seenTitle = ''
// one command loop runs for the current session; its generation stops the one before (a /clear starts a new session in the same load)
let commandGen = 0
let helperEpoch = ''
// the tool calls Claude Code may ask about, by id: a PermissionRequest names the tool and its input, not the call
const calls = new Map<string, { tool: string; input: string; agentId?: string }>()
// AskUserQuestion's input, by tool call id: what its answers are keyed by
const asks = new Map<string, unknown>()

function emit($: EngineInterface, event: Event): void {
  seq += 1
  outbox.push({ ...event, seq, boot })
  if (outbox.length > KEPT) {
    lost += outbox.length - KEPT
    outbox = outbox.slice(outbox.length - KEPT)
  }
  void flush($)
}

// flush sends what waits, in order, one request at a time; it tries again while the helper is away.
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

// watchTitle reads Claude Code's title from the transcript's new bytes: ai-title is its automatic title, custom-title is /rename.
// It reads from an offset so a long transcript is not read again every second.
async function watchTitle($: EngineInterface, gen: number): Promise<void> {
  let offset = 0
  let reader = createTitleReader()
  const encoder = new TextEncoder()
  for (;;) {
    if (gen !== titleGen) return
    try {
      const st = await ($.fs as any).stat(TRANSCRIPT)
      const size = typeof st?.size === 'number' ? st.size : 0
      if (size < offset) {
        offset = 0
        reader = createTitleReader()
      }
      if (size > offset) {
        const chunk = String(await ($.fs as any).read(TRANSCRIPT, { offset }))
        if (gen !== titleGen) return
        // Advance only past complete lines: a read that ends inside a multi-byte character decodes it as U+FFFD, so the partial
        // line is read again next time instead of drifting the byte offset.
        const end = chunk.lastIndexOf('\n')
        if (end >= 0) {
          const complete = chunk.slice(0, end + 1)
          offset += encoder.encode(complete).length
          const title = reader.push(complete)
          if (title && title !== seenTitle) {
            seenTitle = title
            emit($, { kind: 'title', title })
          }
        }
      }
    } catch {
      // the transcript is not there yet
    }
    await $.clock.sleep(1000)
  }
}

// stage puts a prompt in the prompt box and, once it is there, asks the helper to press Enter. The helper waits while an approval or a
// question is open in the TUI, so Enter never answers a dialog. It tries again while the TUI is starting or busy.
async function stage($: EngineInterface, n: number, text: string, epoch: string, gen: number): Promise<void> {
  // shorter than the helper's 90 s command wait, so the helper hears the refusal before it times out
  const deadline = Date.now() + 60_000
  for (;;) {
    if (gen !== commandGen) return
    let ok = false
    try {
      const box = await $.prompt.read()
      const filled = await $.prompt.fill({ text })
      ok = filled.isFilled
      if (ok && box.text.trim() !== '' && box.text !== text) drafts.push(box.text)
    } catch {
      ok = false
    }
    if (ok) {
      if (gen !== commandGen) return
      emit($, { kind: 'commandResult', n, ok: true, epoch })
      emit($, { kind: 'key', key: '\r', wait: true })
      return
    }
    if (Date.now() >= deadline) {
      emit($, { kind: 'commandResult', n, ok: false, error: 'the prompt box did not take the prompt', epoch })
      return
    }
    await $.clock.sleep(500)
  }
}

// commands takes what the helper asks of the TUI, for as long as the mod is loaded.
async function commands($: EngineInterface, gen: number): Promise<void> {
  let after = 0
  for (;;) {
    if (gen !== commandGen) return
    let list: { n: number; op: string; text?: string; delivery?: string; turnId?: string }[] = []
    try {
      const r = await $.http.fetch(`${BASE}/commands?boot=${boot}&after=${after}`, { socketPath: SOCKET })
      if (gen !== commandGen) return
      if (!r.ok || !r.text) {
        await $.clock.sleep(1000)
        continue
      }
      const data = JSON.parse(r.text)
      if (gen !== commandGen) return
      if (data.epoch && data.epoch !== helperEpoch) {
        helperEpoch = data.epoch
        after = 0
        continue
      }
      list = data.commands ?? []
    } catch {
      await $.clock.sleep(1000)
      continue
    }
    for (const c of list) {
      if (gen !== commandGen) return
      after = Math.max(after, c.n)
      if (c.op === 'prompt') void stage($, c.n, c.text ?? '', helperEpoch, gen)
      else if (c.op === 'cancel') {
        emit($, { kind: 'key', key: '\x1b' })
        emit($, { kind: 'commandResult', n: c.n, ok: true, epoch: helperEpoch })
      } else emit($, { kind: 'commandResult', n: c.n, ok: false, error: `unknown command ${c.op}`, epoch: helperEpoch })
    }
  }
}

// answer waits for the chat's answer to an approval or a question: the helper's answer, or undefined when the TUI answered it (or the
// hook ended).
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
      if (got.answer) return got.answer as Record<string, unknown>
    } catch {
      await $.clock.sleep(1000)
    }
  }
  return undefined
}

export const register: Register = (on) => {
  on('session.start', async ($, e, next) => {
    const started = await next(e)
    emit($, { kind: 'ready', session: await $.session.id(), provider: 'claude-code', interactive: e.isInteractive })
    const gen = ++titleGen
    seenTitle = ''
    const cmdGen = ++commandGen
    void commands($, cmdGen)
    void watchTitle($, gen)
    return started
  })

  on('session.end', async ($, e, next) => {
    titleGen++
    commandGen++
    emit($, { kind: 'sessionEnd', reason: e.reason })
    return next(e)
  })

  on('prompt.submit', async ($, e, next) => {
    const entered = await next(e)
    if ('drop' in entered && entered.drop !== undefined) return entered
    const text = entered.text ?? e.text
    promptOrigin = e.origin.kind
    emit($, {
      kind: 'prompt',
      text: shownPrompt(text, promptOrigin),
      origin: promptOrigin,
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
    const text = e.agentId === undefined ? shownPrompt(e.text ?? '', promptOrigin) : e.text
    if (e.agentId === undefined) promptOrigin = ''
    emit($, { kind: 'turnStart', turnId: e.turnId, text, agentId: e.agentId })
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
          emit($, { kind: 'tool', ...where, block: c.index, id: c.id, name: c.name, display: describeTool(c.name, {}).display })
          break
        case 'input':
          emit($, { kind: 'input', ...where, block: c.index, id: ids.get(c.index), json: c.json })
          break
        case 'stop': {
          // only the main conversation's step: a subagent's usage is not the agent's context
          const window = e.agentId === undefined && c.usage !== undefined ? await contextWindow($) : undefined
          if (c.usage !== undefined) {
            const u = c.usage as Record<string, unknown>
            emit($, {
              kind: 'usage',
              ...where,
              usage: {
                inputTokens: Number(u.input_tokens ?? 0),
                outputTokens: Number(u.output_tokens ?? 0),
                cacheReadTokens: Number(u.cache_read_input_tokens ?? 0),
                cacheWriteTokens: Number(u.cache_creation_input_tokens ?? 0),
                model: typeof u.model === 'string' ? u.model : '',
              },
              contextWindow: window ?? 0,
            })
          }
          break
        }
      }
      yield c
    }
  })

  on('turn.complete', async ($, e, next) => {
    if (running === e.turnId) running = undefined
    const done = await next(e)
    const ended = turnEndFor(e.reason, e.isAborted, e.answer, e.refusal)
    emit($, {
      kind: 'turnEnd',
      turnId: e.turnId,
      agentId: e.agentId,
      reason: ended.reason,
      error: ended.error,
      aborted: e.isAborted,
      durationMs: e.durationMs,
    })
    return done
  })

  on('tool.call', async ($, e, next) => {
    const { tool, tool_use_id: id, agentId, requestMeta, ...input } = e as Record<string, unknown> & { tool: string; tool_use_id: string; agentId?: string }
    void requestMeta
    calls.set(id, { tool, input: stable(input), agentId })
    const words = describeTool(tool, input)
    if (tool === 'AskUserQuestion') asks.set(id, input)
    emit($, { kind: 'toolCall', id, tool, input, agentId, display: words.display, invocation: words.invocation, past: words.past })
    try {
      const r = (await next(e)) as { text?: string; isError?: boolean; deny?: string; result?: unknown }
      const event: Event = {
        kind: 'toolResult',
        id,
        tool,
        agentId,
        text: r.deny ?? r.text ?? '',
        isError: Boolean(r.isError) || r.deny !== undefined,
      }
      if (tool === 'AskUserQuestion') {
        event.response = event.isError ? 'cancel' : 'accept'
        const answers = answersOf(asks.get(id), r.result)
        if (answers) event.answers = answers
      }
      emit($, event)
      return r
    } catch (err) {
      const event: Event = { kind: 'toolResult', id, tool, agentId, text: String(err), isError: true }
      if (tool === 'AskUserQuestion') event.response = 'cancel'
      emit($, event)
      throw err
    } finally {
      calls.delete(id)
      if (tool === 'AskUserQuestion') asks.delete(id)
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
  // the wait when the tool call's result comes (the helper says it is gone).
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
    if (e.tool_name === 'AskUserQuestion') {
      const ask = e.tool_input as { questions: { question: string; header?: string; multiSelect?: boolean; options?: { label: string; description?: string }[] }[] }
      const request = inputRequest(id, ask)
      if (!request) return next(e)
      emit($, { kind: 'inputRequest', id, request })
      const decided = await answer($, id, next.signal)
      if (decided === undefined) return next(e)
      if (decided.response !== 'accept') {
        return { decision: { behavior: 'deny', message: 'The person declined to answer, in egzo\'s chat.' } as never }
      }
      const input = { ...(e.tool_input as Record<string, unknown>), answers: answersFor(ask, decided.answers as Record<string, unknown> | undefined) }
      return { decision: { behavior: 'allow', updatedInput: input } as never }
    }
    emit($, { kind: 'permission', id, tool: e.tool_name, input: e.tool_input, agentId: calls.get(id)?.agentId })
    const decided = await answer($, id, next.signal)
    if (decided === undefined) return next(e)
    if (decided.approved === true) return { decision: { behavior: 'allow' } as never }
    const why = typeof decided.reasonMessage === 'string' && decided.reasonMessage ? decided.reasonMessage : 'The person denied this tool call, in egzo\'s chat.'
    return { decision: { behavior: 'deny', message: why } as never }
  }).catch(($, e, next) => next(e))
}
