// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Pure pi <-> AHP mapping for egzo's pi extension. Kept in plain JS so it can be imported by extension.js and tested by Node.

export function originFor(source) {
  if (source === "interactive") return "composer"
  if (source === "extension") return "extension"
  return source || "pi"
}

export function textOf(value) {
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

export function blockOf(event) {
  if (event.toolCall) return event.toolCall
  const index = event.contentIndex
  if (typeof index === "number" && event.partial?.content) return event.partial.content[index]
  return undefined
}

// sendChoice is how a prompt command reaches pi: steering during a turn, a new turn when idle, or a follow-up behind the turn.
export function sendChoice(delivery, idle) {
  if (delivery === "steer") return "steer"
  return idle ? "turn" : "followUp"
}

export function newTurnState() {
  return {
    activeTurn: null,
    currentStep: 0,
    lastInputSource: "interactive",
    lastAssistant: { stop: undefined, error: undefined },
    toolBlocks: new Map(),
    toolNames: new Map(),
    nestedAgents: new Map(),
  }
}

export function resetTurnState(state) {
  state.activeTurn = null
  state.currentStep = 0
  state.lastInputSource = "interactive"
  state.lastAssistant = { stop: undefined, error: undefined }
  state.toolBlocks = new Map()
  state.toolNames = new Map()
  state.nestedAgents = new Map()
}

export function beginPrompt(state, { text, origin, id, now }) {
  if (state.activeTurn) return undefined
  state.activeTurn = { id, text: text ?? "", origin, step: 0, started: now }
  state.lastAssistant = { stop: undefined, error: undefined }
  state.toolBlocks = new Map()
  state.toolNames = new Map()
  state.nestedAgents = new Map()
  state.currentStep = 0
  return { kind: "prompt", text: state.activeTurn.text, origin: state.activeTurn.origin }
}

export function agentStartEvents(state, { origin, id, now }) {
  const events = []
  if (!state.activeTurn) {
    state.activeTurn = { id, text: "", origin, step: 0, started: now }
    events.push({ kind: "prompt", text: "", origin })
  }
  events.push({ kind: "turnStart", turnId: state.activeTurn.id, text: state.activeTurn.text })
  return events
}

export function stepEvent(state, turnIndex) {
  if (!state.activeTurn) return undefined
  state.activeTurn.step = typeof turnIndex === "number" ? turnIndex : 0
  state.currentStep = state.activeTurn.step
  return { kind: "step", turnId: state.activeTurn.id, step: state.currentStep }
}

export function messageUpdateEvents(state, event) {
  if (!state.activeTurn) return []
  const u = event.assistantMessageEvent
  if (!u) return []
  const where = {
    turnId: state.activeTurn.id,
    step: state.currentStep,
    block: typeof u.contentIndex === "number" ? u.contentIndex : 0,
  }
  switch (u.type) {
    case "text_delta":
      return u.delta ? [{ kind: "text", ...where, text: u.delta }] : []
    case "thinking_delta":
      return u.delta ? [{ kind: "thinking", ...where, text: u.delta }] : []
    case "toolcall_start": {
      const block = blockOf(u)
      if (!block?.id) return []
      state.toolBlocks.set(where.block, block.id)
      state.toolNames.set(block.id, block.name || "tool")
      return [{ kind: "tool", ...where, id: block.id, name: block.name || "tool" }]
    }
    case "toolcall_delta": {
      const id = state.toolBlocks.get(where.block)
      return id && u.delta ? [{ kind: "input", ...where, id, json: u.delta }] : []
    }
  }
  return []
}

// assistantEnded records the end of an assistant message; false for messages that are not the assistant's (tool results, user prompts).
export function assistantEnded(state, message) {
  if (message?.role !== "assistant") return false
  state.lastAssistant = { stop: message.stopReason, error: message.errorMessage }
  return true
}

export function usageEvent(state, message, contextWindow) {
  if (!state.activeTurn || message?.role !== "assistant" || !message.usage) return undefined
  const u = message.usage
  return {
    kind: "usage",
    turnId: state.activeTurn.id,
    step: state.currentStep,
    usage: {
      inputTokens: Number(u.input ?? 0),
      outputTokens: Number(u.output ?? 0),
      cacheReadTokens: Number(u.cacheRead ?? 0),
      cacheWriteTokens: Number(u.cacheWrite ?? 0),
      model: message.model ?? "",
    },
    contextWindow: Number.isFinite(contextWindow) ? contextWindow : 0,
  }
}

export function turnEndEvent(state, aborted, now) {
  if (!state.activeTurn) return undefined
  let reason = "complete"
  let error
  if (aborted || state.lastAssistant.stop === "aborted") reason = "cancelled"
  else if (state.lastAssistant.stop === "error") {
    reason = "error"
    error = state.lastAssistant.error || "the model returned an error"
  }
  const event = {
    kind: "turnEnd",
    turnId: state.activeTurn.id,
    reason,
    error,
    aborted: Boolean(aborted),
    durationMs: Math.max(0, now - state.activeTurn.started),
  }
  state.activeTurn = null
  state.currentStep = 0
  state.lastAssistant = { stop: undefined, error: undefined }
  state.toolBlocks = new Map()
  state.toolNames = new Map()
  state.nestedAgents = new Map()
  return event
}

// inputSteeringEvent is a prompt typed while a turn runs: pi reports it as an input with streamingBehavior, not a new turn.
export function inputSteeringEvent(state, event) {
  if (!state.activeTurn || !event.text || !event.streamingBehavior) return undefined
  return { kind: "prompt", text: event.text, origin: originFor(event.source), turnId: state.activeTurn.id }
}

// toolExecutionStartEvents reports a tool call starting, and a nested call's agent once, so the helper can show and approve it.
export function toolExecutionStartEvents(state, event, newId) {
  if (!state.activeTurn) return []
  state.toolNames.set(event.toolCallId, event.toolName)
  const events = []
  let agentId
  const parent = event.parentToolCallId
  if (parent) {
    agentId = state.nestedAgents.get(parent)
    if (!agentId) {
      agentId = newId()
      state.nestedAgents.set(parent, agentId)
      events.push({ kind: "agent", toolCallId: parent, agentId, description: state.toolNames.get(parent) || "Subagent" })
    }
  }
  events.push({
    kind: "toolCall",
    turnId: state.activeTurn.id,
    id: event.toolCallId,
    tool: event.toolName,
    input: event.args ?? {},
    agentId,
  })
  return events
}

export function toolExecutionEndEvent(state, event) {
  if (!state.activeTurn) return undefined
  return {
    kind: "toolResult",
    id: event.toolCallId,
    tool: event.toolName,
    text: textOf(event.result),
    isError: Boolean(event.isError),
  }
}
