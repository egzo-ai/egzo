// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

import assert from 'node:assert/strict'
import test from 'node:test'
import {
  agentStartEvents,
  assistantEnded,
  beginPrompt,
  blockOf,
  inputSteeringEvent,
  messageUpdateEvents,
  newTurnState,
  originFor,
  resetTurnState,
  sendChoice,
  stepEvent,
  textOf,
  toolExecutionEndEvent,
  toolExecutionStartEvents,
  turnEndEvent,
  usageEvent,
} from './mapping.mjs'

test('originFor and textOf map pi values', () => {
  assert.equal(originFor('interactive'), 'composer')
  assert.equal(originFor('extension'), 'extension')
  assert.equal(originFor('rpc'), 'rpc')
  assert.equal(originFor(undefined), 'pi')
  assert.equal(textOf('hi'), 'hi')
  assert.equal(textOf({ content: [{ type: 'text', text: 'a' }, 'b'] }), 'a\nb')
  assert.equal(textOf({ output: 'ran' }), 'ran')
  assert.equal(textOf({ ok: true }), '{"ok":true}')
  assert.equal(textOf(undefined), '')
  assert.equal(textOf(null), '')
  assert.equal(textOf(7), '7')
})

test('blockOf reads the tool call from a streaming or partial update', () => {
  const call = { id: 'call-1', name: 'bash' }
  assert.deepEqual(blockOf({ toolCall: call }), call)
  assert.deepEqual(blockOf({ contentIndex: 1, partial: { content: [{ text: 'x' }, call] } }), call)
  assert.equal(blockOf({ contentIndex: 5, partial: { content: [] } }), undefined)
  assert.equal(blockOf({}), undefined)
})

test('sendChoice steers during a turn, starts a turn when idle and follows up otherwise', () => {
  assert.equal(sendChoice('steer', true), 'steer')
  assert.equal(sendChoice('steer', false), 'steer')
  assert.equal(sendChoice('turn', true), 'turn')
  assert.equal(sendChoice('turn', false), 'followUp')
  assert.equal(sendChoice(undefined, true), 'turn')
  assert.equal(sendChoice(undefined, false), 'followUp')
})

test('a prompt begins a turn once and its steps are tracked', () => {
  const state = newTurnState()
  const prompt = beginPrompt(state, { text: 'hello', origin: 'composer', id: 'turn-1', now: 100 })
  assert.deepEqual(prompt, { kind: 'prompt', text: 'hello', origin: 'composer' })
  assert.equal(beginPrompt(state, { text: 'again', origin: 'composer', id: 'turn-2', now: 200 }), undefined)
  assert.equal(state.activeTurn.id, 'turn-1')
  assert.deepEqual(agentStartEvents(state, { origin: 'composer', id: 'unused', now: 300 }),
    [{ kind: 'turnStart', turnId: 'turn-1', text: 'hello' }])
  assert.deepEqual(stepEvent(state, 2), { kind: 'step', turnId: 'turn-1', step: 2 })
  assert.equal(state.currentStep, 2)
  assert.equal(toolExecutionEndEvent(state, { toolCallId: 'c', toolName: 'bash', result: 'ok' }).text, 'ok')
  assert.equal(state.activeTurn.step, 2)
})

test('agent_start opens a turn when no prompt did', () => {
  const state = newTurnState()
  assert.deepEqual(agentStartEvents(state, { origin: 'composer', id: 'turn-1', now: 100 }), [
    { kind: 'prompt', text: '', origin: 'composer' },
    { kind: 'turnStart', turnId: 'turn-1', text: '' },
  ])
  assert.equal(state.activeTurn.id, 'turn-1')
  const later = agentStartEvents(state, { origin: 'composer', id: 'turn-2', now: 200 })
  assert.deepEqual(later, [{ kind: 'turnStart', turnId: 'turn-1', text: '' }])
})

test('message updates map text, thinking and streamed tool calls', () => {
  const state = newTurnState()
  beginPrompt(state, { text: 'go', origin: 'composer', id: 'turn-1', now: 0 })
  stepEvent(state, 0)
  assert.deepEqual(messageUpdateEvents(state, { assistantMessageEvent: { type: 'text_delta', contentIndex: 1, delta: 'hi' } }),
    [{ kind: 'text', turnId: 'turn-1', step: 0, block: 1, text: 'hi' }])
  assert.deepEqual(messageUpdateEvents(state, { assistantMessageEvent: { type: 'thinking_delta', contentIndex: 0, delta: 'hmm' } }),
    [{ kind: 'thinking', turnId: 'turn-1', step: 0, block: 0, text: 'hmm' }])
  assert.deepEqual(messageUpdateEvents(state, {
    assistantMessageEvent: { type: 'toolcall_start', contentIndex: 2, partial: { content: [{}, {}, { id: 'call-1', name: 'bash' }] } },
  }), [{ kind: 'tool', turnId: 'turn-1', step: 0, block: 2, id: 'call-1', name: 'bash' }])
  assert.deepEqual(messageUpdateEvents(state, { assistantMessageEvent: { type: 'toolcall_delta', contentIndex: 2, delta: '{"command":' } }),
    [{ kind: 'input', turnId: 'turn-1', step: 0, block: 2, id: 'call-1', json: '{"command":' }])
  assert.deepEqual(messageUpdateEvents(state, { assistantMessageEvent: { type: 'toolcall_delta', contentIndex: 9, delta: 'x' } }), [])
  assert.equal(state.toolBlocks.get(2), 'call-1')
})

test('assistantEnded and usageEvent read pi usage', () => {
  const state = newTurnState()
  beginPrompt(state, { text: 'go', origin: 'composer', id: 'turn-1', now: 0 })
  assert.equal(assistantEnded(state, { role: 'toolResult' }), false)
  assert.equal(usageEvent(state, { role: 'toolResult', usage: { input: 1 } }, 1000), undefined)
  assert.equal(usageEvent(state, { role: 'assistant' }, 1000), undefined)
  assert.equal(assistantEnded(state, {
    role: 'assistant', stopReason: 'stop', model: 'm',
    usage: { input: 10, output: 2, cacheRead: 3, cacheWrite: 4 },
  }), true)
  assert.deepEqual(usageEvent(state, {
    role: 'assistant', model: 'm', usage: { input: 10, output: 2, cacheRead: 3, cacheWrite: 4 },
  }, 1000), {
    kind: 'usage', turnId: 'turn-1', step: 0,
    usage: { inputTokens: 10, outputTokens: 2, cacheReadTokens: 3, cacheWriteTokens: 4, model: 'm' },
    contextWindow: 1000,
  })
})

test('turnEndEvent maps complete, cancelled and error, and clears the turn', () => {
  for (const tc of [
    { aborted: false, stop: 'stop', error: undefined, want: { reason: 'complete', error: undefined } },
    { aborted: true, stop: 'stop', error: undefined, want: { reason: 'cancelled', error: undefined } },
    { aborted: false, stop: 'aborted', error: undefined, want: { reason: 'cancelled', error: undefined } },
    { aborted: false, stop: 'error', error: 'boom', want: { reason: 'error', error: 'boom' } },
    { aborted: false, stop: 'error', error: undefined, want: { reason: 'error', error: 'the model returned an error' } },
  ]) {
    const state = newTurnState()
    beginPrompt(state, { text: 'go', origin: 'composer', id: 'turn-1', now: 1000 })
    assistantEnded(state, { role: 'assistant', stopReason: tc.stop, errorMessage: tc.error })
    const ended = turnEndEvent(state, tc.aborted, 1500)
    assert.deepEqual(ended, {
      kind: 'turnEnd', turnId: 'turn-1', reason: tc.want.reason, error: tc.want.error, aborted: tc.aborted, durationMs: 500,
    })
    assert.equal(state.activeTurn, null)
    assert.equal(state.lastAssistant.stop, undefined)
    assert.equal(turnEndEvent(state, false, 2000), undefined)
  }
})

test('session reset clears a stale turn and its tools', () => {
  const state = newTurnState()
  beginPrompt(state, { text: 'old', origin: 'composer', id: 'turn-1', now: 0 })
  stepEvent(state, 2)
  messageUpdateEvents(state, { assistantMessageEvent: { type: 'toolcall_start', contentIndex: 0, partial: { content: [{ id: 'c', name: 'bash' }] } } })
  resetTurnState(state)
  assert.equal(state.activeTurn, null)
  assert.equal(state.currentStep, 0)
  assert.equal(state.toolBlocks.size, 0)
  assert.deepEqual(beginPrompt(state, { text: 'new', origin: 'composer', id: 'turn-2', now: 1 }),
    { kind: 'prompt', text: 'new', origin: 'composer' })
})

test('input steering maps a running turn and ignores idle input', () => {
  const state = newTurnState()
  assert.equal(inputSteeringEvent(state, { text: 'stop', source: 'interactive', streamingBehavior: 'steer' }), undefined)
  beginPrompt(state, { text: 'go', origin: 'composer', id: 'turn-1', now: 0 })
  assert.deepEqual(inputSteeringEvent(state, { text: 'also cats', source: 'interactive', streamingBehavior: 'steer' }), {
    kind: 'prompt', text: 'also cats', origin: 'composer', turnId: 'turn-1',
  })
  assert.equal(inputSteeringEvent(state, { text: 'idle input', source: 'interactive' }), undefined)
})

test('nested tool calls announce their agent once and keep the parent name', () => {
  const state = newTurnState()
  beginPrompt(state, { text: 'go', origin: 'composer', id: 'turn-1', now: 0 })
  const parent = toolExecutionStartEvents(state, { toolCallId: 'code-1', toolName: 'codemode', args: { code: 'x' } }, () => 'unused')
  assert.deepEqual(parent, [{
    kind: 'toolCall', turnId: 'turn-1', id: 'code-1', tool: 'codemode', input: { code: 'x' }, agentId: undefined,
  }])
  const first = toolExecutionStartEvents(state, { toolCallId: 'call-1', toolName: 'mcp__playwright__browser_navigate', args: { url: 'x' }, parentToolCallId: 'code-1' }, () => 'agent-1')
  assert.deepEqual(first, [
    { kind: 'agent', toolCallId: 'code-1', agentId: 'agent-1', description: 'codemode' },
    { kind: 'toolCall', turnId: 'turn-1', id: 'call-1', tool: 'mcp__playwright__browser_navigate', input: { url: 'x' }, agentId: 'agent-1' },
  ])
  const second = toolExecutionStartEvents(state, { toolCallId: 'call-2', toolName: 'read', args: {}, parentToolCallId: 'code-1' }, () => 'unused')
  assert.deepEqual(second, [{
    kind: 'toolCall', turnId: 'turn-1', id: 'call-2', tool: 'read', input: {}, agentId: 'agent-1',
  }])
  assert.equal(state.nestedAgents.get('code-1'), 'agent-1')
  assert.deepEqual(toolExecutionEndEvent(state, { toolCallId: 'call-1', toolName: 'mcp__playwright__browser_navigate', result: { content: [{ text: 'ok' }] } }),
    { kind: 'toolResult', id: 'call-1', tool: 'mcp__playwright__browser_navigate', text: 'ok', isError: false })
})
