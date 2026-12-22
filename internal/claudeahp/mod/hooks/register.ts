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

const SOCKET = '__EGZO_SOCKET__'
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
// the tool calls Claude Code may ask about, by id: a PermissionRequest names the tool and its input, not the call
const calls = new Map<string, { tool: string; input: string; agentId?: string }>()
// AskUserQuestion's input, by tool call id: what its answers are keyed by
const asks = new Map<string, { questions: { question: string; header?: string; multiSelect?: boolean; options?: { label: string; description?: string }[] }[] }>()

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

const notificationSummary = /<summary>([\s\S]*?)<\/summary>/

// shownPrompt is a turn's prompt as the chat shows it: a background task's notification by its summary.
function shownPrompt(text: string, origin: string | undefined): string {
  if (origin === 'task-notification' || text.trim().startsWith('<task-notification>')) {
    const m = notificationSummary.exec(text)
    if (m && m[1] && m[1].trim()) return 'Background task: ' + m[1].trim()
    return 'A background task finished'
  }
  return text
}

// oneLine and code describe a tool call the way the chat shows it.
function oneLine(s: string): string {
  const trimmed = String(s ?? '').trim()
  const i = trimmed.indexOf('\n')
  return i >= 0 ? trimmed.slice(0, i) + ' …' : trimmed
}

function code(s: unknown): string {
  return '`' + oneLine(String(s ?? '')).slice(0, 120) + '`'
}

function describeTool(name: string, input: Record<string, unknown>): { display: string; invocation: string; past: string } {
  const str = (key: string): string => (typeof input[key] === 'string' ? (input[key] as string) : '')
  switch (name) {
    case 'Bash':
      return { display: 'Shell', invocation: 'Run ' + code(str('command')), past: 'Ran ' + code(str('command')) }
    case 'Read':
      return { display: 'Read file', invocation: 'Read ' + code(str('file_path')), past: 'Read ' + code(str('file_path')) }
    case 'Write':
      return { display: 'Write file', invocation: 'Write ' + code(str('file_path')), past: 'Wrote ' + code(str('file_path')) }
    case 'Edit':
    case 'MultiEdit':
      return { display: 'Edit file', invocation: 'Edit ' + code(str('file_path')), past: 'Edited ' + code(str('file_path')) }
    case 'NotebookEdit':
      return { display: 'Edit notebook', invocation: 'Edit ' + code(str('notebook_path')), past: 'Edited ' + code(str('notebook_path')) }
    case 'Glob':
      return { display: 'Find files', invocation: 'Find ' + code(str('pattern')), past: 'Found ' + code(str('pattern')) }
    case 'Grep':
      return { display: 'Search', invocation: 'Search for ' + code(str('pattern')), past: 'Searched for ' + code(str('pattern')) }
    case 'WebFetch':
      return { display: 'Fetch', invocation: 'Fetch ' + str('url'), past: 'Fetched ' + str('url') }
    case 'WebSearch':
      return { display: 'Web search', invocation: 'Search the web for ' + code(str('query')), past: 'Searched the web for ' + code(str('query')) }
    case 'Task':
    case 'Agent': {
      const d = str('description')
      return { display: 'Subagent', invocation: 'Start a subagent: ' + d, past: 'Ran a subagent: ' + d }
    }
    case 'TodoWrite':
      return { display: 'Todo list', invocation: 'Update the todo list', past: 'Updated the todo list' }
    case 'AskUserQuestion':
      return { display: 'Question', invocation: 'Ask a question', past: 'Asked a question' }
  }
  if (name.startsWith('mcp__')) {
    const rest = name.slice(5)
    const i = rest.indexOf('__')
    const display = i >= 0 ? rest.slice(0, i) + ': ' + rest.slice(i + 2) : name
    return { display, invocation: display, past: display }
  }
  return { display: name, invocation: name, past: name }
}

type AskInput = { questions: { question: string; header?: string; multiSelect?: boolean; options?: { label: string; description?: string }[] }[] }

// inputRequest turns AskUserQuestion's input into an AHP input request: question i is "q<i>", its option j "q<i>o<j>".
function inputRequest(id: string, ask: AskInput): Record<string, unknown> | undefined {
  if (!ask || !Array.isArray(ask.questions) || ask.questions.length === 0) return undefined
  const questions: unknown[] = []
  for (let i = 0; i < ask.questions.length; i++) {
    const q = ask.questions[i]
    const options: unknown[] = []
    const opts = Array.isArray(q.options) ? q.options : []
    for (let j = 0; j < opts.length; j++) {
      const option: Record<string, unknown> = { id: `q${i}o${j}`, label: opts[j].label }
      if (opts[j].description) option.description = opts[j].description
      options.push(option)
    }
    const question: Record<string, unknown> = {
      id: `q${i}`, kind: q.multiSelect ? 'multi-select' : 'single-select', message: q.question, required: true, options, allowFreeformInput: true,
    }
    if (q.header) question.title = q.header
    questions.push(question)
  }
  return { id, message: 'Claude Code asks', questions }
}

// answersFor turns the chat's answers (chat/inputCompleted) into AskUserQuestion's: by question text, labels or what was typed.
function answersFor(ask: AskInput, raw: Record<string, unknown> | undefined): Record<string, string> {
  const out: Record<string, string> = {}
  if (!raw || !ask || !Array.isArray(ask.questions)) return out
  for (let i = 0; i < ask.questions.length; i++) {
    const q = ask.questions[i]
    const a = raw[`q${i}`] as Record<string, unknown> | undefined
    if (!a) continue
    const label = (id: string): string => {
      const opts = Array.isArray(q.options) ? q.options : []
      for (let j = 0; j < opts.length; j++) if (id === `q${i}o${j}`) return opts[j].label
      return id
    }
    const value = (a.value ?? {}) as Record<string, unknown>
    const picked: string[] = []
    if (value.kind === 'selected' && typeof value.value === 'string' && value.value) picked.push(label(value.value))
    else if (value.kind === 'selected-many' && Array.isArray(value.value)) for (const id of value.value as string[]) picked.push(label(id))
    else if (value.kind === 'text' && typeof value.value === 'string' && value.value) picked.push(value.value)
    else if (value.value !== undefined && value.value !== null) picked.push(String(value.value))
    if (Array.isArray(value.freeformValues)) for (const v of value.freeformValues as string[]) picked.push(v)
    if (Array.isArray(a.freeformValues)) for (const v of a.freeformValues as string[]) picked.push(v)
    if (picked.length > 0) out[q.question] = picked.join(', ')
  }
  return out
}

// answersOf reads the answers the TUI gave (AskUserQuestion's toolUseResult) as AHP answers, for the chat to show what was chosen.
function answersOf(ask: AskInput | undefined, record: unknown): Record<string, unknown> | undefined {
  if (!ask || !record || typeof record !== 'object') return undefined
  const answers = (record as { answers?: Record<string, string> }).answers
  if (!answers || Object.keys(answers).length === 0) return undefined
  const out: Record<string, unknown> = {}
  for (let i = 0; i < ask.questions.length; i++) {
    const q = ask.questions[i]
    const given = answers[q.question]
    if (!given) continue
    const ids: string[] = []
    const free: string[] = []
    const opts = Array.isArray(q.options) ? q.options : []
    for (const part of given.split(', ')) {
      let found = false
      for (let j = 0; j < opts.length; j++) {
        if (opts[j].label === part) {
          ids.push(`q${i}o${j}`)
          found = true
          break
        }
      }
      if (!found) free.push(part)
    }
    const value: Record<string, unknown> = q.multiSelect
      ? { kind: 'selected-many', value: ids }
      : { kind: 'selected', value: ids.length > 0 ? ids[0] : '' }
    if (free.length > 0) value.freeformValues = free
    out[`q${i}`] = { state: 'submitted', value }
  }
  return Object.keys(out).length > 0 ? out : undefined
}

// stage puts a prompt in the prompt box and, once it is there, asks the helper to press Enter. The helper waits while an approval or a
// question is open in the TUI, so Enter never answers a dialog. It tries again while the TUI is starting or busy.
async function stage($: EngineInterface, n: number, text: string): Promise<void> {
  const deadline = Date.now() + 90_000
  for (;;) {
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
      emit($, { kind: 'commandResult', n, ok: true })
      emit($, { kind: 'key', key: '\r', wait: true })
      return
    }
    if (Date.now() >= deadline) {
      emit($, { kind: 'commandResult', n, ok: false, error: 'the prompt box did not take the prompt' })
      return
    }
    await $.clock.sleep(500)
  }
}

// commands takes what the helper asks of the TUI, for as long as the mod is loaded.
async function commands($: EngineInterface): Promise<void> {
  let after = 0
  for (;;) {
    let list: { n: number; op: string; text?: string; delivery?: string; turnId?: string }[] = []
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
      if (c.op === 'prompt') void stage($, c.n, c.text ?? '')
      else if (c.op === 'cancel') {
        emit($, { kind: 'key', key: '\x1b' })
        emit($, { kind: 'commandResult', n: c.n, ok: true })
      } else emit($, { kind: 'commandResult', n: c.n, ok: false, error: `unknown command ${c.op}` })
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
    const text = entered.text ?? e.text
    emit($, {
      kind: 'prompt',
      text: shownPrompt(text, e.origin.kind),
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
    let reason = 'complete'
    let error: string | undefined
    if (e.isAborted || e.reason === 'aborted') reason = 'cancelled'
    else if (e.reason === 'error') {
      reason = 'error'
      error = e.answer
    } else if (e.reason === 'refusal') {
      reason = 'error'
      error = 'The model refused to answer'
      if (e.refusal?.explanation) error += ': ' + e.refusal.explanation
    }
    emit($, {
      kind: 'turnEnd',
      turnId: e.turnId,
      agentId: e.agentId,
      reason,
      error,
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
    if (tool === 'AskUserQuestion') asks.set(id, input as unknown as AskInput)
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
      const ask = e.tool_input as unknown as AskInput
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
