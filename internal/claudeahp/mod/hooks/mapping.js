// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Pure Claude Code <-> AHP mapping for egzo's Claude mod. Kept in plain JS so it can be imported by the mod and tested by Node.

const notificationSummary = /<summary>([\s\S]*?)<\/summary>/

// shownPrompt is a turn's prompt as the chat shows it: a background task's notification by its summary.
export function shownPrompt(text, origin) {
  const s = String(text ?? '')
  if (origin === 'task-notification' || s.trim().startsWith('<task-notification>')) {
    const m = notificationSummary.exec(s)
    if (m && m[1] && m[1].trim()) return 'Background task: ' + m[1].trim()
    return 'A background task finished'
  }
  return s
}

function oneLine(s) {
  const trimmed = String(s ?? '').trim()
  const i = trimmed.indexOf('\n')
  return i >= 0 ? trimmed.slice(0, i) + ' …' : trimmed
}

function code(s) {
  return '`' + oneLine(String(s ?? '')).slice(0, 120) + '`'
}

export function describeTool(name, input) {
  const str = (key) => (input && typeof input[key] === 'string' ? input[key] : '')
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

// inputRequest turns AskUserQuestion's input into an AHP input request: question i is "q<i>", its option j "q<i>o<j>".
export function inputRequest(id, ask) {
  if (!ask || !Array.isArray(ask.questions) || ask.questions.length === 0) return undefined
  const questions = []
  for (let i = 0; i < ask.questions.length; i++) {
    const q = ask.questions[i]
    const options = []
    const opts = Array.isArray(q.options) ? q.options : []
    for (let j = 0; j < opts.length; j++) {
      const option = { id: `q${i}o${j}`, label: opts[j].label }
      if (opts[j].description) option.description = opts[j].description
      options.push(option)
    }
    const question = {
      id: `q${i}`, kind: q.multiSelect ? 'multi-select' : 'single-select', message: q.question, required: true, options, allowFreeformInput: true,
    }
    if (q.header) question.title = q.header
    questions.push(question)
  }
  return { id, message: 'Claude Code asks', questions }
}

// answersFor turns the chat's answers (chat/inputCompleted) into AskUserQuestion's: by question text, labels or what was typed.
export function answersFor(ask, raw) {
  const out = {}
  if (!raw || !ask || !Array.isArray(ask.questions)) return out
  for (let i = 0; i < ask.questions.length; i++) {
    const q = ask.questions[i]
    const a = raw[`q${i}`]
    if (!a) continue
    const label = (id) => {
      const opts = Array.isArray(q.options) ? q.options : []
      for (let j = 0; j < opts.length; j++) if (id === `q${i}o${j}`) return opts[j].label
      return id
    }
    const value = a.value ?? {}
    const picked = []
    if (value.kind === 'selected' && typeof value.value === 'string' && value.value) picked.push(label(value.value))
    else if (value.kind === 'selected-many' && Array.isArray(value.value)) for (const id of value.value) picked.push(label(id))
    else if (value.kind === 'text' && typeof value.value === 'string' && value.value) picked.push(value.value)
    else if (value.value !== undefined && value.value !== null) picked.push(String(value.value))
    if (Array.isArray(value.freeformValues)) for (const v of value.freeformValues) picked.push(v)
    if (Array.isArray(a.freeformValues)) for (const v of a.freeformValues) picked.push(v)
    if (picked.length > 0) out[q.question] = picked.join(', ')
  }
  return out
}

// answersOf reads the answers the TUI gave (AskUserQuestion's toolUseResult) as AHP answers, for the chat to show what was chosen.
export function answersOf(ask, record) {
  if (!ask || !record || typeof record !== 'object') return undefined
  const answers = record.answers
  if (!answers || Object.keys(answers).length === 0) return undefined
  const out = {}
  for (let i = 0; i < ask.questions.length; i++) {
    const q = ask.questions[i]
    const given = answers[q.question]
    if (!given) continue
    const ids = []
    const free = []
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
    const value = q.multiSelect ? { kind: 'selected-many', value: ids } : { kind: 'selected', value: ids.length > 0 ? ids[0] : '' }
    if (free.length > 0) value.freeformValues = free
    out[`q${i}`] = { state: 'submitted', value }
  }
  return Object.keys(out).length > 0 ? out : undefined
}

// turnEndFor maps Claude Code's turn.complete reason to the helper's generic turnEnd reason and error text.
export function turnEndFor(reason, isAborted, answer, refusal) {
  if (isAborted || reason === 'aborted') return { reason: 'cancelled', error: undefined }
  if (reason === 'error') return { reason: 'error', error: answer }
  if (reason === 'refusal') {
    let error = 'The model refused to answer'
    if (refusal && refusal.explanation) error += ': ' + refusal.explanation
    return { reason: 'error', error }
  }
  return { reason: 'complete', error: undefined }
}

function titleOfLine(line, current) {
  if (!line.includes('"ai-title"') && !line.includes('"custom-title"')) return current
  try {
    const e = JSON.parse(line)
    if (e && e.type === 'ai-title' && typeof e.aiTitle === 'string' && e.aiTitle) return e.aiTitle
    if (e && e.type === 'custom-title' && typeof e.customTitle === 'string' && e.customTitle) return e.customTitle
  } catch {}
  return current
}

// createTitleReader reads Claude Code's title from transcript JSONL chunks in order: ai-title is the automatic title, custom-title is
// /rename, and the last one wins. A partial line is held until the rest of the line arrives.
export function createTitleReader() {
  let partial = ''
  let title = ''
  let emitted = ''
  return {
    push(chunk) {
      const lines = (partial + String(chunk ?? '')).split('\n')
      partial = lines.pop() ?? ''
      for (const line of lines) title = titleOfLine(line, title)
      if (partial) title = titleOfLine(partial, title)
      if (title && title !== emitted) {
        emitted = title
        return title
      }
      return undefined
    },
    get title() {
      return title || undefined
    },
  }
}

// titleFromTranscript reads Claude Code's title from a transcript's JSONL text.
export function titleFromTranscript(text) {
  return createTitleReader().push(text)
}
