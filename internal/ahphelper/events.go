// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package ahphelper

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Event is one thing a harness extension says happened, as it happened. The extension is custom to its harness; these events are the
// helper's stable vocabulary. Kind says which:
//
//	ready         the extension loaded: Provider names the harness (claude-code, ...), Session its main session
//	title         the session's title is Text (or Title)
//	prompt        a prompt was submitted: Text, Origin (terminal, composer, extension, ...), TurnID the turn it was submitted during
//	turnStart     a harness turn started: TurnID, Text (AgentID for a subagent's)
//	step          a model request of a turn started: TurnID, Step
//	text          a piece of the answer's text: TurnID, Step, Block, Text
//	thinking      a piece of the thinking: TurnID, Step, Block, Text
//	tool          a tool call starts in the answer: TurnID, Step, Block, ID, Name, optional Display
//	input         a piece of a tool call's arguments: ID, JSON
//	usage         a model request is answered: Usage (input/output/cache tokens, model), ContextWindow
//	toolCall      a tool call is about to run: ID, Tool, Input, optional Display, Invocation, Past
//	toolResult    a tool call ran: ID, Text, IsError, optional Response and Answers (a question answered in the TUI)
//	inputRequest  the harness asks a question about a tool call: ID, Request (an AHP input request)
//	agent         a subagent started: ToolCallID (the call that started it), AgentID, Description
//	permission    the harness asks about a tool call: ID, Tool, Input
//	turnEnd       a turn ended: TurnID, Reason (complete, cancelled, error), Error/Answer, Aborted, DurationMs
//	sessionEnd    the session ended: Reason
//	key           press Key in the TUI terminal, after open dialogs when Wait is true
//	commandResult the extension accepted or refused command N: OK, Error, optional Epoch (ignored when it is not the helper's)
type Event struct {
	Seq           int             `json:"seq"`
	Kind          string          `json:"kind"`
	Provider      string          `json:"provider,omitempty"`
	Session       string          `json:"session,omitempty"`
	Title         string          `json:"title,omitempty"`
	Text          string          `json:"text,omitempty"`
	Origin        string          `json:"origin,omitempty"`
	TurnID        string          `json:"turnId,omitempty"`
	AgentID       string          `json:"agentId,omitempty"`
	Step          int             `json:"step,omitempty"`
	Block         int             `json:"block,omitempty"`
	ID            string          `json:"id,omitempty"`
	Name          string          `json:"name,omitempty"`
	JSON          string          `json:"json,omitempty"`
	Tool          string          `json:"tool,omitempty"`
	Input         json.RawMessage `json:"input,omitempty"`
	Display       string          `json:"display,omitempty"`
	Invocation    string          `json:"invocation,omitempty"`
	Past          string          `json:"past,omitempty"`
	IsError       bool            `json:"isError,omitempty"`
	Response      string          `json:"response,omitempty"`
	Answers       map[string]any  `json:"answers,omitempty"`
	Request       json.RawMessage `json:"request,omitempty"`
	ToolCallID    string          `json:"toolCallId,omitempty"`
	Description   string          `json:"description,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	Aborted       bool            `json:"aborted,omitempty"`
	Answer        string          `json:"answer,omitempty"`
	Error         string          `json:"error,omitempty"`
	DurationMs    int64           `json:"durationMs,omitempty"`
	Usage         *Usage          `json:"usage,omitempty"`
	ContextWindow int64           `json:"contextWindow,omitempty"`
	Key           string          `json:"key,omitempty"`
	Wait          bool            `json:"wait,omitempty"`
	N             int             `json:"n,omitempty"`
	OK            bool            `json:"ok,omitempty"`
	Epoch         string          `json:"epoch,omitempty"`
}

// Usage is one model request's token counts, in the harness's own API's terms (uncached input separately from cache reads and writes).
type Usage struct {
	InputTokens      int64  `json:"inputTokens"`
	OutputTokens     int64  `json:"outputTokens"`
	CacheReadTokens  int64  `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64  `json:"cacheWriteTokens,omitempty"`
	Model            string `json:"model,omitempty"`
	ContextWindow    int64  `json:"contextWindow,omitempty"`
}

// Events takes what the extension sent, in order. boot is the extension's load: one the helper did not see before counts its events
// from 1 again (a reload, a restarted TUI). lost says the extension dropped that many events it could not send (the helper was away too long).
func (h *Host) Events(boot string, lost int, events []Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.touched()
	h.extUp = true
	h.noteBootLocked(boot)
	if lost > 0 && h.live != nil {
		// what the chat has of the turn is not all of it: the turn ends here, the next events start the next one
		h.live.failure = fmt.Sprintf("egzo lost %d of the harness's events", lost)
		h.endLocked("error", 0, "")
	}
	for _, e := range events {
		if e.Seq != 0 && e.Seq <= h.extSeq {
			continue // sent again: the answer to the request that carried it was lost
		}
		h.extSeq = max(h.extSeq, e.Seq)
		h.eventLocked(e)
	}
}

// usageReport is one chat/usage report: the input tokens of the latest model call (uncached plus cache read and write), the turn's output
// so far, and the model. The model's context window, when known, goes in the usage report's _meta (AHP's place for well-known extra keys).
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
		if e.Provider != "" && e.Provider != h.provider {
			h.provider = e.Provider
			h.saveLocked()
		}
		if e.Title != "" {
			h.setTitleLocked(e.Title)
		}
		// the TUI (re)started: a turn the chat has open ended with the TUI that ran it
		if h.live != nil && h.live.bound {
			h.endLocked("cancelled", 0, "")
		}
		h.dropSteeringLocked("")
	case "title":
		title := e.Title
		if title == "" {
			title = e.Text
		}
		if title != "" {
			h.setTitleLocked(title)
		}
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
				// the harness gave the model the steering message with this request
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
			display := e.Display
			if display == "" {
				display = e.Name
			}
			tc := map[string]any{"toolCallId": e.ID, "toolName": e.Name, "displayName": display, "status": "streaming"}
			t.tools[e.ID] = tc
			t.parts = append(t.parts, map[string]any{"kind": "toolCall", "toolCall": tc})
			h.chat(map[string]any{"type": "chat/toolCallStart", "turnId": t.id, "toolCallId": e.ID, "toolName": e.Name, "displayName": display})
		}
	case "input":
		if t := h.turnLocked(e); t != nil && e.JSON != "" {
			if tc := t.tools[e.ID]; tc != nil && tc["status"] == "streaming" {
				partial, _ := tc["partialInput"].(string)
				tc["partialInput"] = partial + e.JSON
				h.chat(map[string]any{"type": "chat/toolCallDelta", "turnId": t.id, "toolCallId": e.ID, "content": e.JSON})
			}
		}
	case "usage":
		if t := h.turnLocked(e); t != nil && e.Usage != nil {
			u := e.Usage
			t.output += u.OutputTokens
			totalInput := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
			window := e.ContextWindow
			if window == 0 {
				window = u.ContextWindow
			}
			t.usage = usageReport(totalInput, t.output, u.CacheReadTokens, u.Model, window)
			h.chat(map[string]any{"type": "chat/usage", "turnId": t.id, "usage": t.usage})
		}
	case "toolCall":
		if e.AgentID != "" && h.agents[e.AgentID] != nil && h.live == nil {
			h.backgroundTurnLocked(e.AgentID) // a subagent at work while the harness is idle
		}
		if e.AgentID == "" || h.subagentLocked(e.AgentID) != nil {
			h.toolCallLocked(e)
		}
	case "toolResult":
		h.resultLocked(e.ID, e.Text, e.IsError, e.Response, e.Answers)
	case "inputRequest":
		h.inputRequestLocked(e.ID, e.Request)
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
		// the main loop's tool calls, and those of the subagents it started (shown in its turn), wait in the chat too; any other is
		// the TUI's dialog's alone
		if e.AgentID != "" && h.subagentLocked(e.AgentID) == nil {
			h.goneLocked(e.ID)
			return
		}
		h.permissionLocked(e.ID)
	case "turnEnd":
		if e.AgentID == "" {
			h.turnEndLocked(e)
		} else if h.live != nil && h.live.background == e.AgentID {
			h.endLocked("complete", 0, "") // the subagent whose work it showed is done
		}
	case "key":
		if e.Key == "" {
			return
		}
		if e.Wait && h.waitingLocked() {
			h.pendingKeys = append(h.pendingKeys, keyPress{Key: e.Key, Wait: true})
			return
		}
		h.pressKeyLocked(e.Key)
	case "commandResult":
		if e.Epoch != "" && e.Epoch != h.epoch {
			return // the answer to a command of a helper that is gone
		}
		if done := h.results[e.N]; done != nil {
			select {
			case done <- commandResult{OK: e.OK, Error: e.Error}:
			default:
			}
		}
		h.doneCommandLocked(e.N)
	case "sessionEnd":
		// the harness says its session ended (a /clear too): the turn that runs with it is over
		if h.live != nil && h.live.bound {
			h.endLocked("cancelled", 0, "")
		}
		h.dropSteeringLocked("")
	}
}

// turnLocked is the chat's turn an event of the main loop is about: the one that runs, if the harness runs it.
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

// promptLocked is a prompt the harness took. Submitted during a turn, it is steering: the harness gives it to the model with the turn's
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
		return // one at a time in the chat: the harness takes them all
	}
	// typed in the terminal during the turn
	h.steering = &pendingMessage{ID: "steer-" + newID(), Text: e.Text, taken: true, step: h.live.step}
	h.chat(map[string]any{"type": "chat/pendingMessageSet", "kind": "steering", "id": h.steering.ID, "message": userMessage(e.Text)})
}

func (h *Host) turnStartLocked(e Event) {
	h.origin = ""
	if t := h.live; t != nil && !t.bound {
		// the turn a client started: the harness took its prompt
		t.bound, t.cc, t.started = true, e.TurnID, h.cfg.Now()
		return
	}
	var carried []map[string]any
	if h.live != nil {
		// a subagent's turn while the harness was idle, or one whose end was missed: the harness started another
		carried = h.finishLocked("complete", 0, "", true)
	}
	defer func() { h.adoptLocked(carried) }()
	text := e.Text
	id := e.TurnID
	if id == "" {
		id = newID()
	}
	action := map[string]any{"type": "chat/turnStarted", "turnId": id, "message": userMessage(text)}
	if h.steering != nil && sameText(h.steering.Text, e.Text) {
		// a steering message the turn before did not take: the harness starts this turn with it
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

// subagentLocked is a subagent the main loop started, while a turn runs to show its work in (a subagent may outlive the turn that
// started it); nil for any other loop.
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
	display, invocation, past := e.Display, e.Invocation, e.Past
	if display == "" {
		display = e.Tool
	}
	if invocation == "" {
		invocation = e.Tool
	}
	if past == "" {
		past = e.Tool
	}
	words := toolWords{display, invocation, past}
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
	case "cancelled", "cancelled_by_user", "aborted":
		state = "cancelled"
	case "error", "refusal", "failed":
		state = "error"
		message := strings.TrimSpace(e.Error)
		if message == "" {
			message = strings.TrimSpace(e.Answer)
		}
		if message == "" {
			message = "the harness stopped on an error"
		}
		t.failure = message
	}
	h.adoptLocked(h.finishLocked(state, e.DurationMs, "", true))
}
