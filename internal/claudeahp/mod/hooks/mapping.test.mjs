// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

import assert from 'node:assert/strict'
import test from 'node:test'
import { answersFor, answersOf, createTitleReader, describeTool, inputRequest, shownPrompt, titleFromTranscript, turnEndFor } from './mapping.js'

test('describeTool labels known tools and mcp tools', () => {
  assert.deepEqual(describeTool('Bash', { command: 'go test ./...' }), {
    display: 'Shell', invocation: 'Run `go test ./...`', past: 'Ran `go test ./...`',
  })
  assert.deepEqual(describeTool('Read', { file_path: '/w/a.go' }), {
    display: 'Read file', invocation: 'Read `/w/a.go`', past: 'Read `/w/a.go`',
  })
  assert.deepEqual(describeTool('Edit', { file_path: '/w/a.go' }), {
    display: 'Edit file', invocation: 'Edit `/w/a.go`', past: 'Edited `/w/a.go`',
  })
  assert.deepEqual(describeTool('Task', { description: 'Explore' }), {
    display: 'Subagent', invocation: 'Start a subagent: Explore', past: 'Ran a subagent: Explore',
  })
  assert.deepEqual(describeTool('mcp__egzo__get_message', {}), {
    display: 'egzo: get_message', invocation: 'egzo: get_message', past: 'egzo: get_message',
  })
  assert.deepEqual(describeTool('Custom', {}), { display: 'Custom', invocation: 'Custom', past: 'Custom' })
})

test('shownPrompt turns a background task notification into its summary', () => {
  const raw = '<task-notification>\n<summary>Background command "make" completed</summary>\n</task-notification>'
  assert.equal(shownPrompt(raw, 'task-notification'), 'Background task: Background command "make" completed')
  assert.equal(shownPrompt(raw, undefined), 'Background task: Background command "make" completed')
  assert.equal(shownPrompt('<task-notification>no summary</task-notification>', 'task-notification'), 'A background task finished')
  assert.equal(shownPrompt('tell me a story', 'composer'), 'tell me a story')
})

test('inputRequest builds the AHP question payload', () => {
  const request = inputRequest('toolu_q', {
    questions: [
      { question: 'Which color?', header: 'Color', multiSelect: false, options: [{ label: 'Red', description: 'warm' }, { label: 'Blue' }] },
      { question: 'Which sizes?', multiSelect: true, options: [{ label: 'S' }, { label: 'L' }] },
    ],
  })
  assert.deepEqual(request, {
    id: 'toolu_q', message: 'Claude Code asks', questions: [
      { id: 'q0', kind: 'single-select', message: 'Which color?', title: 'Color', required: true, allowFreeformInput: true,
        options: [{ id: 'q0o0', label: 'Red', description: 'warm' }, { id: 'q0o1', label: 'Blue' }] },
      { id: 'q1', kind: 'multi-select', message: 'Which sizes?', required: true, allowFreeformInput: true,
        options: [{ id: 'q1o0', label: 'S' }, { id: 'q1o1', label: 'L' }] },
    ],
  })
  assert.equal(inputRequest('x', { questions: [] }), undefined)
})

test('answersFor and answersOf translate between AHP and AskUserQuestion', () => {
  const ask = {
    questions: [
      { question: 'Which color?', multiSelect: false, options: [{ label: 'Red' }, { label: 'Blue' }] },
      { question: 'Which sizes?', multiSelect: true, options: [{ label: 'S' }, { label: 'L' }] },
    ],
  }
  const answers = answersFor(ask, {
    q0: { state: 'submitted', value: { kind: 'selected', value: 'q0o1' } },
    q1: { state: 'submitted', value: { kind: 'selected-many', value: ['q1o0', 'q1o1'], freeformValues: ['XL'] } },
  })
  assert.deepEqual(answers, { 'Which color?': 'Blue', 'Which sizes?': 'S, L, XL' })

  const fromTui = answersOf(ask, { answers: { 'Which color?': 'Red', 'Which sizes?': 'S, L' } })
  assert.deepEqual(fromTui, {
    q0: { state: 'submitted', value: { kind: 'selected', value: 'q0o0' } },
    q1: { state: 'submitted', value: { kind: 'selected-many', value: ['q1o0', 'q1o1'] } },
  })
  assert.equal(answersOf(ask, undefined), undefined)
  assert.equal(answersOf(ask, { answers: {} }), undefined)
})

test('turnEndFor maps complete, aborted, error and refusal', () => {
  assert.deepEqual(turnEndFor('completed', false), { reason: 'complete', error: undefined })
  assert.deepEqual(turnEndFor('aborted', true), { reason: 'cancelled', error: undefined })
  assert.deepEqual(turnEndFor('error', false, 'API Error: 529 Overloaded'), { reason: 'error', error: 'API Error: 529 Overloaded' })
  assert.deepEqual(turnEndFor('refusal', false, '', { explanation: 'unsafe' }), { reason: 'error', error: 'The model refused to answer: unsafe' })
})

test('titleFromTranscript takes ai-title and custom-title in order', () => {
  const lines = [
    JSON.stringify({ type: 'user', message: { role: 'user', content: 'hi' } }),
    JSON.stringify({ type: 'ai-title', aiTitle: 'Fix the parser' }),
    JSON.stringify({ type: 'custom-title', customTitle: 'Parser refactor' }),
    'not json',
  ].join('\n')
  assert.equal(titleFromTranscript(lines), 'Parser refactor')
  assert.equal(titleFromTranscript(JSON.stringify({ type: 'ai-title', aiTitle: 'Only auto' })), 'Only auto')
  assert.equal(titleFromTranscript('nothing'), undefined)
})

test('createTitleReader reads titles across chunk boundaries and keeps the last one', () => {
  const reader = createTitleReader()
  const a = JSON.stringify({ type: 'ai-title', aiTitle: 'Fix the parser' }) + '\n'
  const b = JSON.stringify({ type: 'custom-title', customTitle: 'Parser refactor' }) + '\n'
  assert.equal(reader.push(a.slice(0, 8)), undefined)
  assert.equal(reader.push(a.slice(8) + b.slice(0, 12)), 'Fix the parser')
  assert.equal(reader.push(b.slice(12)), 'Parser refactor')
  assert.equal(reader.push(''), undefined)
  assert.equal(reader.title, 'Parser refactor')
})
