// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package claudeahp

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Event is one thing egzo's mod (mod/hooks/register.ts) says happened in Claude Code, as it happened. Kind says which:
//
//	ready        the TUI started (or the mod was loaded again): Session is its session
//	prompt       a prompt was submitted: Text, Origin (composer, plugin, task-notification, ...), TurnID the turn it was submitted during
//	turnStart    a turn started: TurnID, Text (AgentID for a subagent's)
//	step         a model request of a turn started: TurnID, Step
//	text         a piece of the answer's text: TurnID, Step, Block, Text
//	thinking     a piece of the thinking: TurnID, Step, Block, Text
//	tool         a tool call starts in the answer: TurnID, Step, Block, ID, Name
//	input        a piece of a tool call's arguments: ID, JSON
//	stop         a model request is answered: Usage, ContextWindow (the model's context window, when known)
//	toolCall     a tool call is about to run: ID, Tool, Input
//	toolResult   a tool call ran: ID, Text, IsError, Record (an AskUserQuestion's answers)
//	agent        a subagent started: ToolCallID (the call that started it), AgentID
//	permission   Claude Code asks about a tool call: ID, Tool, Input; the mod waits for Answer
//	turnEnd      a turn ended: TurnID, Reason (answer, aborted, refusal, error), Answer
//	filled       a fill command was done: N, OK
//	sessionEnd   the session ended (a /clear too): Reason
type Event struct {
	Seq         int             `json:"seq"`
	Kind        string          `json:"kind"`
	Session     string          `json:"session,omitempty"`
	Text        string          `json:"text,omitempty"`
	Origin      string          `json:"origin,omitempty"`
	TurnID      string          `json:"turnId,omitempty"`
	AgentID     string          `json:"agentId,omitempty"`
	Step        int             `json:"step,omitempty"`
	Block       int             `json:"block,omitempty"`
	ID          string          `json:"id,omitempty"`
	Name        string          `json:"name,omitempty"`
	JSON        string          `json:"json,omitempty"`
	Tool        string          `json:"tool,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	IsError     bool            `json:"isError,omitempty"`
	Record      json.RawMessage `json:"record,omitempty"`
	ToolCallID  string          `json:"toolCallId,omitempty"`
	Description string          `json:"description,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Aborted     bool            `json:"aborted,omitempty"`
	Answer      string          `json:"answer,omitempty"`
	DurationMs  int64           `json:"durationMs,omitempty"`
	Refusal     *struct {
		Explanation string `json:"explanation"`
	} `json:"refusal,omitempty"`
	Usage *struct {
		InputTokens              int64  `json:"input_tokens"`
		OutputTokens             int64  `json:"output_tokens"`
		CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
		Model                    string `json:"model"`
	} `json:"usage,omitempty"`
	ContextWindow int64 `json:"contextWindow,omitempty"`
	N             int   `json:"n,omitempty"`
	OK            bool  `json:"ok,omitempty"`
}

// Events takes what the mod sent, in order. boot is the mod's load: one it did not see before counts its events from 1 again (a reload,
// a restarted TUI). lost says the mod dropped that many events it could not send (the adapter was away too long).
func (h *Host) Events(boot string, lost int, events []Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.touched()
	h.modUp = true
	if boot != h.modBoot {
		h.modBoot, h.modSeq = boot, 0
	}
	if lost > 0 && h.live != nil {
		// what the chat has of the turn is not all of it: the turn ends here, the next events start the next one
		h.live.failure = fmt.Sprintf("egzo lost %d of Claude Code's events", lost)
		h.endLocked("error", 0, "")
	}
	for _, e := range events {
		if e.Seq != 0 && e.Seq <= h.modSeq {
			continue // sent again: the answer to the request that carried it was lost
		}
		h.modSeq = max(h.modSeq, e.Seq)
		h.eventLocked(e)
	}
}

// usageReport is one chat/usage report: the input tokens of the latest model call (uncached plus cache read and write), the turn's output so far,
// and the model. The model's context window, when the mod sent it, goes in the usage report's _meta (AHP's place for well-known extra keys).
func usageReport(input, output, cacheRead int64, model string, contextWindow int64) map[string]any {
	u := map[string]any{"inputTokens": input, "outputTokens": output, "cacheReadTokens": cacheRead, "model": model}
	if contextWindow > 0 {
		u["_meta"] = map[string]any{"contextWindow": contextWindow}
	}
	return u
}

func (h *Host) eventLocked(e Event) {
	switch e.Kind {
	case "ready":
		// the TUI (re)started: a turn the chat has open ended with the TUI that ran it
		if h.live != nil && h.live.bound {
			h.endLocked("cancelled", 0, "")
		}
		h.steering = nil
	case "prompt":
		h.promptLocked(e)
	case "turnStart":
		if e.AgentID == "" {
			h.turnStartLocked(e)
		}
	case "step":
		if t := h.turnLocked(e); t != nil {
			t.step = e.Step
			if s := h.steering; s != nil && s.taken && e.Step > s.step {
				// Claude Code gave the model the steering message with this request
				h.chat(map[string]any{"type": "chat/pendingMessageRemoved", "kind": "steering", "id": s.ID})
				h.steering = nil
			}
		}
	case "text", "thinking":
		if t := h.turnLocked(e); t != nil && e.Text != "" {
			h.streamLocked(t, e)
		}
	case "tool":
		if t := h.turnLocked(e); t != nil && e.ID != "" && t.tools[e.ID] == nil {
			tc := map[string]any{"toolCallId": e.ID, "toolName": e.Name, "displayName": describeTool(e.Name, nil).display, "status": "streaming"}
			t.tools[e.ID] = tc
			t.parts = append(t.parts, map[string]any{"kind": "toolCall", "toolCall": tc})
			h.chat(map[string]any{"type": "chat/toolCallStart", "turnId": t.id, "toolCallId": e.ID, "toolName": e.Name, "displayName": tc["displayName"]})
		}
	case "input":
		if t := h.turnLocked(e); t != nil && e.JSON != "" {
			if tc := t.tools[e.ID]; tc != nil && tc["status"] == "streaming" {
				partial, _ := tc["partialInput"].(string)
				tc["partialInput"] = partial + e.JSON
				h.chat(map[string]any{"type": "chat/toolCallDelta", "turnId": t.id, "toolCallId": e.ID, "content": e.JSON})
			}
		}
	case "stop":
		if t := h.turnLocked(e); t != nil && e.Usage != nil {
			u := e.Usage
			t.output += u.OutputTokens
			t.usage = usageReport(u.InputTokens+u.CacheReadInputTokens+u.CacheCreationInputTokens, t.output, u.CacheReadInputTokens, u.Model, e.ContextWindow)
			h.chat(map[string]any{"type": "chat/usage", "turnId": t.id, "usage": t.usage})
		}
	case "toolCall":
		if e.AgentID != "" && h.agents[e.AgentID] != nil && h.live == nil {
			h.backgroundTurnLocked(e.AgentID) // a subagent at work while Claude Code is idle
		}
		if e.AgentID == "" || h.subagentLocked(e.AgentID) != nil {
			h.toolCallLocked(e)
		}
	case "toolResult":
		h.resultLocked(e.ID, e.Text, e.IsError, e.Record)
	case "agent":
		if h.live != nil && h.live.tools[e.ToolCallID] != nil {
			description := e.Description
			if description == "" {
				description = "Subagent"
			}
			if len(h.agents) > 256 {
				h.agents = map[string]*subagent{}
			}
			h.agents[e.AgentID] = &subagent{toolCallID: e.ToolCallID, turnID: h.live.id, description: description}
		}
	case "permission":
		// the main loop's tool calls, and those of the subagents it started (shown in its turn), wait in the chat too; any other (a fork
		// of Claude Code's own) is the TUI's dialog's alone
		if e.AgentID != "" && h.subagentLocked(e.AgentID) == nil {
			h.goneLocked(e.ID)
			return
		}
		h.permissionLocked(e.ID, e.Tool, e.Input)
	case "turnEnd":
		if e.AgentID == "" {
			h.turnEndLocked(e)
		} else if h.live != nil && h.live.background == e.AgentID {
			h.endLocked("complete", 0, "") // the subagent whose work it showed is done
		}
	case "filled":
		if done := h.filled[e.N]; done != nil {
			done <- e.OK
		}
		h.doneCommandLocked(e.N)
	}
}

// turnLocked is the chat's turn an event of the main loop is about: the one that runs, if Claude Code runs it (or ran it before the
// adapter started, and the transcript told it).
func (h *Host) turnLocked(e Event) *turn {
	t := h.live
	if e.AgentID != "" || t == nil || !t.bound {
		return nil
	}
	if t.cc == "" {
		t.cc = e.TurnID
	}
	if e.TurnID != "" && t.cc != e.TurnID {
		return nil
	}
	return t
}

// promptLocked is a prompt Claude Code took. Submitted during a turn, it is steering: Claude Code gives it to the model with the turn's
// next request, or starts the next turn with it. Otherwise the turn it starts says what it is.
func (h *Host) promptLocked(e Event) {
	if e.TurnID == "" || h.live == nil || !h.live.bound {
		h.origin = e.Origin
		return
	}
	if s := h.steering; s != nil && s.FromHub && !s.taken && sameText(s.Text, e.Text) {
		s.taken, s.step = true, h.live.step
		return
	}
	if h.steering != nil {
		return // one at a time in the chat: Claude Code takes them all
	}
	// typed in the terminal during the turn
	h.steering = &pendingMessage{ID: "steer-" + newID(), Text: e.Text, taken: true, step: h.live.step}
	h.chat(map[string]any{"type": "chat/pendingMessageSet", "kind": "steering", "id": h.steering.ID, "message": userMessage(e.Text)})
}

var notificationSummary = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)

// shownPrompt is a turn's prompt as the chat shows it: a background task's notification by its summary.
func shownPrompt(text, origin string) string {
	if origin == "task-notification" || strings.HasPrefix(strings.TrimSpace(text), "<task-notification>") {
		if m := notificationSummary.FindStringSubmatch(text); m != nil && strings.TrimSpace(m[1]) != "" {
			return "Background task: " + strings.TrimSpace(m[1])
		}
		return "A background task finished"
	}
	return text
}

func (h *Host) turnStartLocked(e Event) {
	origin := h.origin
	h.origin = ""
	if t := h.live; t != nil && !t.bound {
		// the turn a client started: Claude Code took its prompt
		t.bound, t.cc, t.started = true, e.TurnID, h.cfg.Now()
		return
	}
	var carried []map[string]any
	if h.live != nil {
		// a subagent's turn while Claude Code was idle, or one whose end was missed: Claude Code started another
		carried = h.finishLocked("complete", 0, "", true)
	}
	defer func() { h.adoptLocked(carried) }()
	text := shownPrompt(e.Text, origin)
	id := e.TurnID
	if id == "" {
		id = newID()
	}
	action := map[string]any{"type": "chat/turnStarted", "turnId": id, "message": userMessage(text)}
	if h.steering != nil && sameText(h.steering.Text, e.Text) {
		// a steering message the turn before did not take: Claude Code starts this turn with it
		action["queuedMessageId"] = h.steering.ID
		h.steering = nil
	}
	h.startLocked(id, text, "", action, nil)
	h.live.bound, h.live.cc = true, e.TurnID
}

// streamLocked adds a piece of text or thinking to its part, making the part with the first piece.
func (h *Host) streamLocked(t *turn, e Event) {
	key := fmt.Sprintf("%d-%d", e.Step, e.Block)
	part := t.blocks[key]
	if part == nil {
		kind := "markdown"
		if e.Kind == "thinking" {
			kind = "reasoning"
		}
		part = map[string]any{"kind": kind, "id": t.id + "-" + key, "content": e.Text}
		t.blocks[key] = part
		h.partLocked(part)
		return
	}
	content, _ := part["content"].(string)
	part["content"] = content + e.Text
	action := "chat/delta"
	if part["kind"] == "reasoning" {
		action = "chat/reasoning"
	}
	h.chat(map[string]any{"type": action, "turnId": t.id, "partId": part["id"], "content": e.Text})
}

// subagentLocked is a subagent the main loop started, while a turn runs to show its work in (Claude Code runs a subagent in the
// background: it may outlive the turn that started it); nil for any other loop.
func (h *Host) subagentLocked(agentID string) *subagent {
	a := h.agents[agentID]
	if a == nil || h.live == nil {
		return nil
	}
	return a
}

// toolCallLocked is a tool call about to run, with its arguments whole: the main loop's, or one of its subagents' (shown in the turn
// under the subagent's name, and said to be its in _meta, as AHP has it for a sub-agent acting within a turn).
func (h *Host) toolCallLocked(e Event) {
	t := h.live
	if t == nil || e.ID == "" || (!t.bound && e.AgentID == "") {
		return
	}
	words := describeTool(e.Tool, e.Input)
	var meta map[string]any
	if a := h.subagentLocked(e.AgentID); a != nil {
		words.display = a.description + " › " + words.display
		meta = map[string]any{"subagent": map[string]any{"agentId": e.AgentID, "toolCallId": a.toolCallID, "description": a.description}}
	}
	input := string(e.Input)
	if input == "" || input == "null" {
		input = "{}"
	}
	tc := t.tools[e.ID]
	if tc == nil {
		tc = map[string]any{"toolCallId": e.ID, "toolName": e.Tool, "displayName": words.display}
		start := map[string]any{"type": "chat/toolCallStart", "turnId": t.id, "toolCallId": e.ID, "toolName": e.Tool, "displayName": words.display}
		if meta != nil {
			tc["_meta"], start["_meta"] = meta, meta
		}
		t.tools[e.ID] = tc
		t.parts = append(t.parts, map[string]any{"kind": "toolCall", "toolCall": tc})
		h.chat(start)
	} else if tc["status"] != "streaming" {
		return
	}
	delete(tc, "partialInput")
	tc["displayName"], tc["status"], tc["invocationMessage"], tc["toolInput"], tc["confirmed"] = words.display, "running", words.invocation, input, "not-needed"
	t.past[e.ID] = words.past
	h.chat(map[string]any{"type": "chat/toolCallReady", "turnId": t.id, "toolCallId": e.ID, "invocationMessage": words.invocation,
		"toolInput": input, "confirmed": "not-needed"})
}

func (h *Host) turnEndLocked(e Event) {
	t := h.live
	if t == nil || !t.bound || (t.cc != "" && e.TurnID != "" && t.cc != e.TurnID) {
		return
	}
	state := "complete"
	switch e.Reason {
	case "aborted":
		state = "cancelled"
	case "error":
		state, t.failure = "error", strings.TrimSpace(e.Answer)
		if t.failure == "" {
			t.failure = "Claude Code stopped on an error"
		}
	case "refusal":
		state, t.failure = "error", "The model refused to answer"
		if e.Refusal != nil && e.Refusal.Explanation != "" {
			t.failure += ": " + e.Refusal.Explanation
		}
	}
	h.adoptLocked(h.finishLocked(state, e.DurationMs, "", true))
}
