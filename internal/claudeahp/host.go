// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package claudeahp is Claude Code's AHP adapter: an AHP server (https://github.com/microsoft/agent-host-protocol) that runs next to
// Claude Code's TUI, inside the agent's container, and serves the chat of the agent's main session, the way egzo's fork of opencode-ahp
// does inside OpenCode. On the wire it is the same: `egzo agent ahp`, the link's filter and the hub's Rich UI do not know which one they
// talk to.
//
// Claude Code has no server of its own to ask. The adapter has two halves, and uses for each part of the chat the best way Claude Code
// offers to reach it:
//
//   - egzo's mod (mod/, events.go), loaded into the TUI's own process with --plugin-dir: what happens in the session as it happens. The
//     model's answer, thinking and tool arguments as they stream, the turns, every prompt and where it came from (steering included), the
//     tool calls and their results, the subagents, and Claude Code's PermissionRequest, which makes a tool call wait for an approval (an
//     AskUserQuestion for its answers) in the chat and in the TUI at once: the first answer wins. The mod also puts the hub's prompts in the
//     TUI's prompt box.
//   - the session's transcript (transcript.go), read when the adapter starts: the chat so far, so a restart gives the same chat back. It is
//     followed afterwards for the session's title only, which nothing else tells.
//   - the TUI itself, through the session holder: Enter submits what the mod put in the prompt box, so Claude Code takes it as typed (a turn,
//     or steering in a running one, with no label), and Esc stops a turn (and the tools it runs).
//
// The mod's API is not a stable contract of Claude Code's yet: the specs (specs/harness/test_harness_claude_ahp.py) drive the real TUI
// against a scripted model through all of it, so a new Claude Code release is tested before egzo's image takes it.
package claudeahp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/ahp"
)

// Typer is the way to Claude Code's TUI keys: Enter submits the prompt box, Esc stops a turn.
type Typer interface {
	// Enter presses Enter.
	Enter() error
	// Interrupt presses the TUI's interrupt key.
	Interrupt() error
}

// Config is what a Host serves.
type Config struct {
	// Session is Claude Code's id of the agent's main session: the one the TUI was started on (--session-id, --resume).
	Session string
	// Typer reaches the TUI's keys; nil turns down what needs it.
	Typer Typer
	// FillWait is how long a prompt waits for the mod to put it in the prompt box (the TUI starting, a dialog open); 0 is a minute and a
	// half for a prompt, ten minutes for steering, which waits for an approval to be given.
	FillWait time.Duration
	// Version is the adapter's, for initialize.
	Version string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Host is the AHP server of one main session: its chat, its connections, and the actions it sent, for clients that reconnect.
type Host struct {
	cfg  Config
	main ahp.MainSession

	mu      sync.Mutex
	title   string
	created string
	turns   []map[string]any // finished, as a snapshot holds them
	live    *turn
	// steering is the message for the turn that runs that Claude Code has not taken yet: the hub's, or one typed in the terminal
	steering *pendingMessage
	// queued are the hub's messages for after the turn that runs, kept here and typed when it ends
	queued []pendingMessage
	seq    int
	log    []envelope
	conns  map[*conn]struct{}
	// clients are the clientIds that initialized or reconnected: one known gets what it missed, an unknown one a snapshot
	clients map[string]bool
	// waits are the answers the mod waits for, by tool call id: an approval (chat/toolCallConfirmed) or answers (chat/inputCompleted);
	// gone are the tool calls it may still ask about that nothing will answer here any more (answered in the TUI, a subagent's)
	waits map[string]*waiter
	gone  map[string]bool
	// answered are the waits a client answered that the mod has not collected the answer of yet
	answered map[string]*waiter
	// changed is closed, and made anew, whenever the chat changes: what waits for a wait to be there wakes up
	changed chan struct{}
	// typing carries what is to be done in the TUI, in order
	typing chan func()

	// the mod: whether it reached the adapter, the load it is (its boot) and the last of its events taken, the commands that wait for it
	// (each until it says it did it), and what each fill came to
	modUp    bool
	lastFill string
	modBoot  string
	modSeq   int
	commands []command
	commandN int
	filled   map[int]chan bool
	// agents are the subagents of the main loop by id: their tool calls are shown in the turn
	agents map[string]*subagent
	// origin is where the prompt of the next turn came from (the mod's prompt event comes before its turn's start)
	origin string
}

// command is something the mod is to do in the TUI: fill puts a prompt in the prompt box.
type command struct {
	N    int    `json:"n"`
	Op   string `json:"op"`
	Text string `json:"text,omitempty"`
}

// subagent is a subagent of the main loop: the tool call that started it, in the turn it runs in, and what it was asked to do.
type subagent struct {
	toolCallID  string
	turnID      string
	description string
}

// waiter is an approval or a question the mod waits on: it gets the client's answer, or gone closes when there is nothing to answer any
// more (the tool call has its result, the turn ended).
type waiter struct {
	answer chan map[string]json.RawMessage
	gone   chan struct{}
	// question is an AskUserQuestion's, ask its questions and input its tool input (what the answers go into)
	question bool
	ask      askInput
	input    json.RawMessage
}

func newWaiter() *waiter {
	return &waiter{answer: make(chan map[string]json.RawMessage, 1), gone: make(chan struct{})}
}

// dropWaitLocked forgets the wait of a tool call, and lets the mod go.
func (h *Host) dropWaitLocked(id string) {
	if w := h.waits[id]; w != nil {
		delete(h.waits, id)
		close(w.gone)
	}
	delete(h.answered, id)
	h.goneLocked(id)
}

// goneLocked says nothing will answer an approval of that tool call here.
func (h *Host) goneLocked(id string) {
	if len(h.gone) > 4096 {
		h.gone = map[string]bool{}
	}
	h.gone[id] = true
}

// pendingMessage is a steering or queued message: AHP's PendingMessage.
type pendingMessage struct {
	ID      string
	Text    string
	FromHub bool
	// taken says Claude Code has it (it was submitted during the turn), at step: it reaches the model with the step after that one, or
	// starts the next turn if the turn ends first
	taken bool
	step  int
}

// envelope is AHP's ActionEnvelope.
type envelope struct {
	Channel         string         `json:"channel"`
	Action          map[string]any `json:"action"`
	ServerSeq       int            `json:"serverSeq"`
	Origin          map[string]any `json:"origin,omitempty"`
	RejectionReason string         `json:"rejectionReason,omitempty"`
}

// keptEnvelopes is how many actions a Host keeps for replays; a client that missed more gets snapshots.
const keptEnvelopes = 4096

// turn is the turn that runs.
type turn struct {
	id        string
	text      string
	startedAt string
	started   time.Time
	parts     []map[string]any
	usage     map[string]any
	// bound says Claude Code started it (cc is its turn id there): a turn a client started is live from the moment it is sent
	bound bool
	cc    string
	// background is the subagent a turn shows the work of, when Claude Code itself is idle (backgroundTurnLocked)
	background string
	// step is the model request that runs; blocks are the parts of the streaming ones, by step and content block, and streamed the tool
	// calls whose arguments stream, by id
	step   int
	blocks map[string]map[string]any
	// tools are its tool calls, by id: the toolCall object inside its part
	tools map[string]map[string]any
	// past is what each tool call did, in words, for when it completes
	past map[string]string
	// asked are the tool calls a hook asked about, and asks the questions (AskUserQuestion) by tool call id
	asked map[string]bool
	asks  map[string]askInput
	// counted are the API messages whose usage is in usage
	counted map[string]bool
	output  int64
	// failure is the API error Claude Code reported, if the turn ended on one
	failure string
}

func (t *turn) json(state string, duration int64) map[string]any {
	parts := make([]any, 0, len(t.parts))
	for _, p := range t.parts {
		parts = append(parts, p)
	}
	out := map[string]any{"id": t.id, "message": userMessage(t.text), "startedAt": t.startedAt, "responseParts": parts}
	if t.usage != nil {
		out["usage"] = t.usage
	}
	if state != "" {
		out["state"] = state
		out["duration"] = duration
	}
	return out
}

func userMessage(text string) map[string]any {
	return map[string]any{"text": text, "origin": map[string]any{"kind": "user"}}
}

// New makes the Host of a main session.
func New(cfg Config) *Host {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	h := &Host{
		cfg:      cfg,
		main:     ahp.SessionURIs(cfg.Session),
		created:  cfg.Now().UTC().Format(time.RFC3339),
		conns:    map[*conn]struct{}{},
		clients:  map[string]bool{},
		waits:    map[string]*waiter{},
		gone:     map[string]bool{},
		answered: map[string]*waiter{},
		changed:  make(chan struct{}),
		typing:   make(chan func(), 1024),
		filled:   map[int]chan bool{},
		agents:   map[string]*subagent{},
	}
	go func() {
		for job := range h.typing {
			job()
		}
	}()
	return h
}

// Main is the main session's URIs.
func (h *Host) Main() ahp.MainSession { return h.main }

func (h *Host) now() string { return h.cfg.Now().UTC().Format(time.RFC3339Nano) }

// publish sends an action of a channel to every connection subscribed to it, as an envelope with the next serverSeq. h.mu is held.
func (h *Host) publish(channel string, action map[string]any, origin map[string]any, rejection string) {
	h.seq++
	e := envelope{Channel: channel, Action: action, ServerSeq: h.seq, Origin: origin, RejectionReason: rejection}
	h.log = append(h.log, e)
	if len(h.log) > keptEnvelopes {
		h.log = append([]envelope{}, h.log[len(h.log)-keptEnvelopes/2:]...)
	}
	note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "action", "params": e})
	for c := range h.conns {
		if c.subscribed(channel) {
			c.send(note)
		}
	}
}

// chat publishes an action of the main chat. h.mu is held.
func (h *Host) chat(action map[string]any) { h.publish(h.main.Chat, action, nil, "") }

// touched wakes up what waits for the chat to change. h.mu is held.
func (h *Host) touched() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// ─── Snapshots ──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────

// AHP's SessionStatus: idle, in progress, waiting for the person.
const (
	statusIdle        = 1
	statusInProgress  = 1 << 3
	statusInputNeeded = 1<<3 | 1<<4
)

func (h *Host) statusLocked() int {
	if h.live == nil {
		return statusIdle
	}
	for _, p := range h.live.parts {
		if p["kind"] == "inputRequest" && p["response"] == nil {
			return statusInputNeeded
		}
		if tc, ok := p["toolCall"].(map[string]any); ok && tc["status"] == "pending-confirmation" {
			return statusInputNeeded
		}
	}
	return statusInProgress
}

func (h *Host) titleLocked() string {
	if h.title != "" {
		return h.title
	}
	return "Claude Code"
}

// snapshotLocked is the state of a channel, as a subscribe answers it; nil for a channel the Host does not serve.
func (h *Host) snapshotLocked(channel string) map[string]any {
	var state map[string]any
	switch channel {
	case h.main.Chat:
		turns := make([]any, 0, len(h.turns))
		for _, t := range h.turns {
			turns = append(turns, t)
		}
		state = map[string]any{"resource": h.main.Chat, "title": h.titleLocked(), "status": h.statusLocked(), "modifiedAt": h.now(), "turns": turns}
		if h.live != nil {
			state["activeTurn"] = h.live.json("", 0)
		}
		if h.steering != nil {
			state["steeringMessage"] = map[string]any{"id": h.steering.ID, "message": userMessage(h.steering.Text)}
		}
		if len(h.queued) > 0 {
			queued := []any{}
			for _, q := range h.queued {
				queued = append(queued, map[string]any{"id": q.ID, "message": userMessage(q.Text)})
			}
			state["queuedMessages"] = queued
		}
	case h.main.Session:
		state = map[string]any{"resource": h.main.Session, "provider": "claude-code", "title": h.titleLocked(), "status": h.statusLocked(),
			"createdAt": h.created, "modifiedAt": h.now(), "lifecycle": "ready", "activeClients": []any{}, "chats": []any{},
			"defaultChat": h.main.Chat}
	case ahp.RootChannel:
		state = map[string]any{"agents": []any{map[string]any{"provider": "claude-code", "displayName": "Claude Code", "description": "Claude Code, through egzo"}}}
	default:
		return nil
	}
	return map[string]any{"resource": channel, "state": state, "fromSeq": h.seq}
}

func (h *Host) summaryLocked() map[string]any {
	return map[string]any{"resource": h.main.Session, "provider": "claude-code", "title": h.titleLocked(), "status": h.statusLocked(),
		"createdAt": h.created, "modifiedAt": h.now(), "defaultChat": h.main.Chat}
}

// ─── The transcript ─────────────────────────────────────────────────────────────────────────────────────────────────────────────────────

// Apply takes one line of the main session's transcript into the chat.
func (h *Host) Apply(line []byte) {
	e, ok := parseEntry(line)
	if !ok || e.IsSidechain {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.touched()
	if h.modUp && e.Type != "ai-title" && e.Type != "custom-title" {
		return // the mod tells the rest as it happens
	}
	switch e.Type {
	case "user":
		kind, text, results := classifyUser(e)
		switch kind {
		case userPrompt:
			h.promptedLocked(text, e)
		case userResults:
			for _, b := range results {
				h.resultLocked(b.ToolUseID, resultText(b.Content), b.IsError, e.ToolUseResult)
			}
		case userInterrupt:
			h.endLocked("cancelled", 0, e.Timestamp)
		}
	case "assistant":
		h.assistantLocked(e)
	case "queue-operation":
		h.queueLocked(e)
	case "system":
		// the end of the turn whose prompt the transcript has: not of a turn a client started that Claude Code has not taken yet, nor of
		// one that started after it (Claude Code writes it once the Stop hooks are done, and a prompt can be typed meanwhile)
		if e.Subtype == "turn_duration" && h.live != nil && h.live.bound {
			if at, err := time.Parse(time.RFC3339Nano, e.Timestamp); err != nil || !at.Before(h.live.started) {
				h.endLocked("complete", e.DurationMs, e.Timestamp)
			}
		}
	case "ai-title":
		if e.AITitle != "" {
			h.setTitleLocked(e.AITitle)
		}
	case "custom-title":
		if e.CustomTitle != "" {
			h.setTitleLocked(e.CustomTitle)
		}
	}
}

func (h *Host) setTitleLocked(title string) {
	title = clip(oneLine(title), 120)
	if title == "" || title == h.title {
		return
	}
	h.title = title
	h.publish(h.main.Session, map[string]any{"type": "session/titleChanged", "title": title}, nil, "")
}

func sameText(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}

// promptedLocked is a prompt in the transcript: the turn a client started and typed, or a new one (typed in the terminal, by egzo, or a
// steering message the turn before did not take).
func (h *Host) promptedLocked(text string, e entry) {
	if h.live != nil && !h.live.bound {
		h.live.bound = true
		if at, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil {
			h.live.started = at
		}
		return
	}
	if h.live != nil {
		// the end of the turn before was missed: it is over, since Claude Code took a new prompt
		h.endLocked("complete", 0, e.Timestamp)
	}
	id := "turn-" + e.UUID
	if e.UUID == "" {
		id = newID()
	}
	action := map[string]any{"type": "chat/turnStarted", "turnId": id, "message": userMessage(text)}
	if h.steering != nil && sameText(h.steering.Text, text) {
		action["queuedMessageId"] = h.steering.ID
		h.steering = nil
	}
	h.startLocked(id, text, e.Timestamp, action, nil)
	h.live.bound = true
}

// startLocked makes id the turn that runs, and says so with action (chat/turnStarted, as a client sent it or as the Host made it).
func (h *Host) startLocked(id, text, at string, action map[string]any, origin map[string]any) {
	started := h.cfg.Now()
	if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
		started = t
	} else {
		at = h.now()
	}
	h.live = &turn{id: id, text: text, startedAt: at, started: started, tools: map[string]map[string]any{}, past: map[string]string{},
		asked: map[string]bool{}, asks: map[string]askInput{}, counted: map[string]bool{}, blocks: map[string]map[string]any{}}
	action["startedAt"] = at
	h.publish(h.main.Chat, action, origin, "")
	if h.title == "" {
		h.setTitleLocked(text)
	}
}

func (h *Host) assistantLocked(e entry) {
	t := h.live
	if t == nil || e.Message == nil {
		return
	}
	if u := e.Message.Usage; u != nil && e.Message.ID != "" && !t.counted[e.Message.ID] {
		t.counted[e.Message.ID] = true
		t.output += u.OutputTokens
		t.usage = map[string]any{"inputTokens": u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens, "outputTokens": t.output,
			"cacheReadTokens": u.CacheReadInputTokens, "model": e.Message.Model}
		h.chat(map[string]any{"type": "chat/usage", "turnId": t.id, "usage": t.usage})
	}
	for i, b := range e.Message.blocks() {
		partID := e.UUID + "-" + string(rune('a'+i%26))
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			if e.IsAPIErrorMessage {
				t.failure = b.Text
				continue
			}
			h.partLocked(map[string]any{"kind": "markdown", "id": partID, "content": b.Text})
		case "thinking":
			if strings.TrimSpace(b.Thinking) == "" {
				continue // Claude Code keeps only the signature of thinking it does not show
			}
			h.partLocked(map[string]any{"kind": "reasoning", "id": partID, "content": b.Thinking})
		case "tool_use":
			if b.ID == "" || t.tools[b.ID] != nil {
				continue
			}
			words := describeTool(b.Name, b.Input)
			input := string(b.Input)
			if input == "" {
				input = "{}"
			}
			tc := map[string]any{"toolCallId": b.ID, "toolName": b.Name, "displayName": words.display, "status": "running",
				"invocationMessage": words.invocation, "toolInput": input, "confirmed": "not-needed"}
			t.tools[b.ID] = tc
			t.past[b.ID] = words.past
			t.parts = append(t.parts, map[string]any{"kind": "toolCall", "toolCall": tc})
			h.chat(map[string]any{"type": "chat/toolCallStart", "turnId": t.id, "toolCallId": b.ID, "toolName": b.Name, "displayName": words.display})
			h.chat(map[string]any{"type": "chat/toolCallReady", "turnId": t.id, "toolCallId": b.ID, "invocationMessage": words.invocation,
				"toolInput": input, "confirmed": "not-needed"})
		}
	}
}

func (h *Host) partLocked(part map[string]any) {
	h.live.parts = append(h.live.parts, part)
	h.chat(map[string]any{"type": "chat/responsePart", "turnId": h.live.id, "part": part})
}

func (h *Host) resultLocked(id, text string, isError bool, record json.RawMessage) {
	h.dropWaitLocked(id)
	t := h.live
	if t == nil {
		return
	}
	tc := t.tools[id]
	if tc == nil {
		return
	}
	if ask, ok := t.asks[id]; ok {
		h.answeredLocked(id, ask, record, isError)
	}
	status := tc["status"]
	if status != "running" && status != "pending-confirmation" && status != "streaming" {
		return
	}
	text = clipResult(text)
	result := map[string]any{"success": !isError, "pastTenseMessage": t.past[id]}
	if text != "" {
		result["content"] = []any{map[string]any{"type": "text", "text": text}}
	}
	if isError {
		result["error"] = map[string]any{"message": clip(oneLine(text), 300)}
	}
	if status == "pending-confirmation" {
		tc["confirmed"] = "not-needed"
	}
	tc["status"] = "completed"
	delete(tc, "partialInput")
	for k, v := range result {
		tc[k] = v
	}
	h.chat(map[string]any{"type": "chat/toolCallComplete", "turnId": t.id, "toolCallId": id, "result": result})
}

// answeredLocked closes the question a tool call asked, with what the TUI says was answered, if the chat did not answer it.
func (h *Host) answeredLocked(id string, ask askInput, record json.RawMessage, failed bool) {
	for _, p := range h.live.parts {
		request, _ := p["request"].(map[string]any)
		if p["kind"] != "inputRequest" || request == nil || request["id"] != id || p["response"] != nil {
			continue
		}
		response := "accept"
		if failed {
			response = "cancel"
		}
		p["response"] = response
		action := map[string]any{"type": "chat/inputCompleted", "turnId": h.live.id, "requestId": id, "response": response}
		if answers := answersOf(ask, record); answers != nil {
			action["answers"] = answers
			request["answers"] = answers
		}
		h.chat(action)
	}
}

func (h *Host) queueLocked(e entry) {
	if h.live == nil || strings.TrimSpace(e.Content) == "" {
		return
	}
	switch e.Operation {
	case "enqueue":
		if h.steering != nil && sameText(h.steering.Text, e.Content) {
			return // the hub's, typed by the Host
		}
		// typed in the terminal during the turn: Claude Code takes it at the turn's next step, as steering
		h.steering = &pendingMessage{ID: "steer-" + newID(), Text: e.Content}
		h.chat(map[string]any{"type": "chat/pendingMessageSet", "kind": "steering", "id": h.steering.ID, "message": userMessage(e.Content)})
	case "remove":
		if e.Reason == "absorbed_mid_turn" && h.steering != nil && sameText(h.steering.Text, e.Content) {
			h.chat(map[string]any{"type": "chat/pendingMessageRemoved", "kind": "steering", "id": h.steering.ID})
			h.steering = nil
		}
	}
}

// endLocked ends the turn that runs: complete, cancelled or error. duration 0 is measured, up to at when it is a timestamp.
func (h *Host) endLocked(state string, duration int64, at string) {
	h.finishLocked(state, duration, at, false)
}

// finishLocked ends the turn that runs. With carry, the tool calls of subagents still open in it are not forgotten but handed back:
// Claude Code runs a subagent in the background, past the turn that started it, and the caller shows them in the next turn
// (adoptLocked). The turn that ended has them as the reducer leaves them, cancelled.
func (h *Host) finishLocked(state string, duration int64, at string, carry bool) (carried []map[string]any) {
	t := h.live
	if t == nil {
		return nil
	}
	if duration <= 0 {
		end := h.cfg.Now()
		if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil {
			end = parsed
		}
		duration = max(0, end.Sub(t.started).Milliseconds())
	}
	if state == "complete" && t.failure != "" {
		state = "error"
	}
	// what the reducer does to the tool calls and questions left open
	for i, p := range t.parts {
		tc, ok := p["toolCall"].(map[string]any)
		if !ok || tc["status"] == "completed" || tc["status"] == "cancelled" {
			continue
		}
		if _, sub := tc["_meta"].(map[string]any); sub && carry && tc["status"] != "streaming" {
			carried = append(carried, tc)
			cancelled := map[string]any{}
			for k, v := range tc {
				cancelled[k] = v
			}
			tc = cancelled
			t.parts[i] = map[string]any{"kind": "toolCall", "toolCall": tc}
		}
		tc["status"], tc["reason"] = "cancelled", "skipped"
	}
	switch state {
	case "complete":
		h.chat(map[string]any{"type": "chat/turnComplete", "turnId": t.id, "duration": duration})
	case "cancelled":
		h.chat(map[string]any{"type": "chat/turnCancelled", "turnId": t.id, "duration": duration})
	default:
		message := t.failure
		if message == "" {
			message = "Claude Code stopped on an error"
		}
		errorPart := map[string]any{"kind": "error", "error": map[string]any{"errorType": "ClaudeCodeError", "message": message}}
		h.chat(map[string]any{"type": "chat/error", "turnId": t.id, "duration": duration, "part": errorPart})
		t.parts = append(t.parts, errorPart)
	}
	h.turns = append(h.turns, t.json(state, duration))
	h.live = nil
	kept := map[string]bool{}
	for _, tc := range carried {
		id, _ := tc["toolCallId"].(string)
		kept[id] = true
	}
	for id := range t.tools {
		if !kept[id] {
			h.dropWaitLocked(id)
		}
	}
	// a steering message the turn did not take becomes the next turn's prompt in Claude Code: it waits for it. Otherwise the hub's next
	// queued message starts a turn now.
	if h.steering == nil && len(h.queued) > 0 {
		next := h.queued[0]
		h.queued = h.queued[1:]
		id := newID()
		h.typeTurnLocked(id, next.Text, map[string]any{"type": "chat/turnStarted", "turnId": id, "message": userMessage(next.Text),
			"queuedMessageId": next.ID}, nil)
	}
	return carried
}

// adoptLocked shows subagents' tool calls a turn that ended left open in the turn that runs, or in a turn of their own when none runs.
func (h *Host) adoptLocked(calls []map[string]any) {
	if len(calls) == 0 {
		return
	}
	if h.live == nil {
		meta, _ := calls[0]["_meta"].(map[string]any)
		sub, _ := meta["subagent"].(map[string]any)
		agentID, _ := sub["agentId"].(string)
		h.backgroundTurnLocked(agentID)
	}
	t := h.live
	for _, tc := range calls {
		id, _ := tc["toolCallId"].(string)
		t.tools[id] = tc
		t.parts = append(t.parts, map[string]any{"kind": "toolCall", "toolCall": tc})
		h.chat(map[string]any{"type": "chat/toolCallStart", "turnId": t.id, "toolCallId": id, "toolName": tc["toolName"], "displayName": tc["displayName"],
			"_meta": tc["_meta"]})
		ready := map[string]any{"type": "chat/toolCallReady", "turnId": t.id, "toolCallId": id, "invocationMessage": tc["invocationMessage"],
			"toolInput": tc["toolInput"]}
		if tc["status"] == "pending-confirmation" {
			ready["confirmationTitle"] = tc["confirmationTitle"]
		} else {
			ready["confirmed"] = tc["confirmed"]
		}
		h.chat(ready)
	}
}

// backgroundTurnLocked starts a turn for the work of a subagent running in the background while Claude Code is idle: its tool calls,
// and the approvals they wait for, have a turn to be shown in. The subagent's end ends it, and so does a new prompt.
func (h *Host) backgroundTurnLocked(agentID string) {
	description := "Subagent"
	if a := h.agents[agentID]; a != nil {
		description = a.description
	}
	id := newID()
	text := "Subagent at work: " + description
	h.startLocked(id, text, "", map[string]any{"type": "chat/turnStarted", "turnId": id, "message": userMessage(text)}, nil)
	h.live.bound, h.live.cc, h.live.background = true, "background:"+agentID, agentID
}

// ─── Approvals and questions ───────────────────────────────────────────────────────────────────────────────────────────────────────────

// decisionAllow and decisionDeny are a PermissionRequest's answers, as the mod returns them to Claude Code.
func decisionAllow(updatedInput map[string]any) map[string]any {
	decision := map[string]any{"behavior": "allow"}
	if updatedInput != nil {
		decision["updatedInput"] = updatedInput
	}
	return decision
}

func decisionDeny(message string) map[string]any {
	return map[string]any{"behavior": "deny", "message": message}
}

// permissionLocked is Claude Code's PermissionRequest about a tool call of the main loop, which the mod waits on: Claude Code shows its
// dialog in the TUI meanwhile, and the first answer wins. The tool call waits for an approval in the chat (an AskUserQuestion for its
// answers).
func (h *Host) permissionLocked(id, tool string, input json.RawMessage) {
	t := h.live
	tc := map[string]any(nil)
	if t != nil {
		tc = t.tools[id]
	}
	if tc == nil || h.waits[id] != nil || t.asked[id] {
		h.goneLocked(id)
		return
	}
	t.asked[id] = true
	w := newWaiter()
	w.input = input
	if tool == "AskUserQuestion" {
		request, parsed, ok := inputRequest(id, input)
		if !ok {
			h.goneLocked(id)
			return
		}
		w.question, w.ask = true, parsed
		t.asks[id] = parsed
		t.parts = append(t.parts, map[string]any{"kind": "inputRequest", "request": request})
		h.chat(map[string]any{"type": "chat/inputRequested", "turnId": t.id, "request": request})
	} else {
		display, _ := tc["displayName"].(string)
		tc["status"] = "pending-confirmation"
		tc["confirmationTitle"] = "Allow " + display + "?"
		delete(tc, "confirmed")
		h.chat(map[string]any{"type": "chat/toolCallReady", "turnId": t.id, "toolCallId": id, "invocationMessage": tc["invocationMessage"],
			"toolInput": tc["toolInput"], "confirmationTitle": tc["confirmationTitle"]})
	}
	h.waits[id] = w
}

// Answer is what the mod gets when it asks for the chat's answer to a tool call's approval or question: the decision (allow or deny), or
// gone when nothing will answer it here (answered in the TUI, or nothing asks it in the chat), or neither when the wait is not over before
// ctx ends (the mod asks again).
func (h *Host) Answer(ctx context.Context, id string) (decision map[string]any, gone bool) {
	h.mu.Lock()
	for h.waits[id] == nil && h.answered[id] == nil && !h.gone[id] {
		changed := h.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, false
		}
		h.mu.Lock()
	}
	w := h.waits[id]
	if w == nil {
		w = h.answered[id]
	}
	h.mu.Unlock()
	if w == nil {
		return nil, true
	}
	select {
	case got := <-w.answer:
		h.mu.Lock()
		delete(h.answered, id)
		h.mu.Unlock()
		return decisionOf(w, got), false
	case <-w.gone:
		return nil, true
	case <-ctx.Done():
		return nil, false
	}
}

// decisionOf is the client's answer (chat/toolCallConfirmed, chat/inputCompleted) as Claude Code takes it.
func decisionOf(w *waiter, got map[string]json.RawMessage) map[string]any {
	if w.question {
		var response string
		_ = json.Unmarshal(got["response"], &response)
		if response != "accept" {
			return decisionDeny("The person declined to answer, in egzo's chat.")
		}
		var answers map[string]json.RawMessage
		_ = json.Unmarshal(got["answers"], &answers)
		var input map[string]any
		_ = json.Unmarshal(w.input, &input)
		if input == nil {
			input = map[string]any{}
		}
		input["answers"] = answersFor(w.ask, answers)
		return decisionAllow(input)
	}
	var approved bool
	_ = json.Unmarshal(got["approved"], &approved)
	if approved {
		return decisionAllow(nil)
	}
	var why string
	_ = json.Unmarshal(got["reasonMessage"], &why)
	if why == "" {
		why = "The person denied this tool call, in egzo's chat."
	}
	return decisionDeny(why)
}

// waitingLocked says an approval or a question waits: its dialog is open in the TUI, and a key pressed there now would answer it.
func (h *Host) waitingLocked() bool { return len(h.waits) > 0 }

// ─── What clients ask ───────────────────────────────────────────────────────────────────────────────────────────────────────────────────

// Rejections, in the words opencode-ahp uses where it has them.
const (
	rejectBusy     = "a turn is already active; follow-up messages go via chat/pendingMessageSet"
	rejectNoTUI    = "Claude Code's terminal cannot be reached"
	rejectNoWait   = "nothing waits for that answer"
	rejectSteering = "Claude Code already has the steering message: it cannot be taken back"
)

// Dispatch is a client's chat/* action on the main chat (the link's filter lets no other through).
func (h *Host) Dispatch(action map[string]any, origin map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	str := func(key string) string {
		s, _ := action[key].(string)
		return s
	}
	reject := func(why string) { h.publish(h.main.Chat, action, origin, why) }
	text := func() string {
		m, _ := action["message"].(map[string]any)
		s, _ := m["text"].(string)
		return s
	}
	switch str("type") {
	case "chat/turnStarted":
		switch {
		case h.live != nil && h.live.background == "":
			reject(rejectBusy)
		case h.cfg.Typer == nil:
			reject(rejectNoTUI)
		case strings.TrimSpace(text()) == "" || str("turnId") == "":
			reject("a turn needs an id and a prompt")
		default:
			// Claude Code is idle: a turn that shows a subagent's work in the background makes way, its open tool calls go on in this one
			carried := h.finishLocked("complete", 0, "", true)
			h.typeTurnLocked(str("turnId"), text(), action, origin)
			h.adoptLocked(carried)
		}
	case "chat/turnCancelled":
		if h.live == nil || h.live.id != str("turnId") {
			reject("that turn does not run")
			return
		}
		if h.live.background != "" {
			h.endLocked("cancelled", 0, "") // Claude Code runs no turn to stop: the chat stops showing the subagent's work
			return
		}
		if !h.live.bound {
			h.endLocked("cancelled", 0, "")
			return
		}
		if h.cfg.Typer == nil {
			reject(rejectNoTUI)
			return
		}
		typer := h.cfg.Typer
		h.typing <- func() { _ = typer.Interrupt() } // the transcript says when Claude Code stopped
	case "chat/pendingMessageSet":
		kind, id, message := str("kind"), str("id"), text()
		switch {
		case h.cfg.Typer == nil:
			reject(rejectNoTUI)
		case id == "" || strings.TrimSpace(message) == "" || (kind != "steering" && kind != "queued"):
			reject("a pending message needs an id, a kind and a text")
		case h.live == nil:
			// no turn runs: it starts one
			h.publish(h.main.Chat, action, origin, "")
			turnID := newID()
			h.typeTurnLocked(turnID, message, map[string]any{"type": "chat/turnStarted", "turnId": turnID, "message": userMessage(message),
				"queuedMessageId": id}, nil)
		case kind == "steering":
			if h.steering != nil {
				reject("a steering message already waits for the turn's next step")
				return
			}
			h.steering = &pendingMessage{ID: id, Text: message, FromHub: true}
			h.publish(h.main.Chat, action, origin, "")
			h.typing <- func() { _ = h.submit(message, h.fillWait(10*time.Minute)) }
		default:
			h.queued = append(h.queued, pendingMessage{ID: id, Text: message, FromHub: true})
			h.publish(h.main.Chat, action, origin, "")
		}
	case "chat/pendingMessageRemoved":
		if str("kind") == "steering" {
			reject(rejectSteering)
			return
		}
		for i, q := range h.queued {
			if q.ID == str("id") {
				h.queued = append(h.queued[:i:i], h.queued[i+1:]...)
				h.publish(h.main.Chat, action, origin, "")
				return
			}
		}
		reject("no such queued message")
	case "chat/toolCallConfirmed":
		id := str("toolCallId")
		wait := h.waits[id]
		tc := map[string]any(nil)
		if h.live != nil && h.live.id == str("turnId") {
			tc = h.live.tools[id]
		}
		if wait == nil || tc == nil || tc["status"] != "pending-confirmation" {
			reject(rejectNoWait)
			return
		}
		delete(h.waits, id)
		h.answered[id] = wait
		if approved, _ := action["approved"].(bool); approved {
			tc["status"], tc["confirmed"] = "running", "user-action"
		} else {
			tc["status"], tc["reason"] = "cancelled", "denied"
			if m := str("reasonMessage"); m != "" {
				tc["reasonMessage"] = m
			}
		}
		h.publish(h.main.Chat, action, origin, "")
		wait.answer <- raw(action)
	case "chat/inputCompleted":
		id := str("requestId")
		wait := h.waits[id]
		if wait == nil || h.live == nil {
			reject(rejectNoWait)
			return
		}
		delete(h.waits, id)
		h.answered[id] = wait
		for _, p := range h.live.parts {
			request, _ := p["request"].(map[string]any)
			if p["kind"] == "inputRequest" && request != nil && request["id"] == id && p["response"] == nil {
				p["response"] = str("response")
				if answers, ok := action["answers"]; ok {
					request["answers"] = answers
				}
			}
		}
		h.publish(h.main.Chat, action, origin, "")
		wait.answer <- raw(action)
	default:
		reject(str("type") + " is not supported by Claude Code's adapter")
	}
}

// typeTurnLocked starts a turn a client asked for (or the next queued message), and submits its prompt in the TUI. The turn is live from
// now: Claude Code's start of the turn binds it. One that could not be submitted ends in an error, one Claude Code did not start a turn
// for (a slash command it ran itself) ends a while later.
func (h *Host) typeTurnLocked(id, text string, action, origin map[string]any) {
	h.startLocked(id, text, "", action, origin)
	if h.cfg.Typer == nil {
		h.live.failure = rejectNoTUI
		h.endLocked("error", 0, "")
		return
	}
	h.typing <- func() {
		err := h.submit(text, h.fillWait(90*time.Second))
		if err == nil {
			deadline := time.Now().Add(unstartedTurn)
			for time.Now().Before(deadline) {
				h.mu.Lock()
				waiting := h.live != nil && h.live.id == id && !h.live.bound
				h.mu.Unlock()
				if !waiting {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.live == nil || h.live.id != id || h.live.bound {
			return
		}
		if err != nil {
			h.live.failure = "The prompt could not be submitted in Claude Code: " + err.Error()
			h.endLocked("error", 0, "")
			return
		}
		h.endLocked("complete", 0, "")
	}
}

var errNoTUI = errors.New("no way to the terminal of Claude Code")

// unstartedTurn is how long a prompt submitted in the TUI has to start a turn.
var unstartedTurn = 30 * time.Second

func (h *Host) fillWait(fallback time.Duration) time.Duration {
	if h.cfg.FillWait > 0 {
		return h.cfg.FillWait
	}
	return fallback
}

// submit puts text in the TUI's prompt box through the mod, and presses Enter: Claude Code takes it as typed (a turn, or steering in a
// running one). It waits for the mod, and for the box to take it (the TUI starting, a dialog open), up to wait.
func (h *Host) submit(text string, wait time.Duration) error {
	typer := h.cfg.Typer
	if typer == nil {
		return errNoTUI
	}
	deadline := time.Now().Add(wait)
	for {
		if h.fill(text, time.Until(deadline)) {
			// a dialog that opened since would take the Enter: the prompt stays in the box until it is answered
			for {
				h.mu.Lock()
				waiting := h.waitingLocked()
				h.mu.Unlock()
				if !waiting {
					return typer.Enter()
				}
				if time.Now().After(deadline) {
					return errors.New("an approval waits in Claude Code's terminal")
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
		if time.Now().After(deadline) {
			h.mu.Lock()
			d := fmt.Sprintf(" [diag modUp=%v lastFill=%q]", h.modUp, h.lastFill)
			h.mu.Unlock()
			return errors.New("the prompt box of Claude Code did not take the prompt (is egzo's mod loaded?)" + d)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// fill asks the mod to put text in the prompt box, and waits for it to say whether it did.
func (h *Host) fill(text string, wait time.Duration) bool {
	h.mu.Lock()
	h.commandN++
	c := command{N: h.commandN, Op: "fill", Text: text}
	done := make(chan bool, 1)
	h.commands = append(h.commands, c)
	h.filled[c.N] = done
	h.touched()
	h.mu.Unlock()
	timer := time.NewTimer(max(wait, 0))
	defer timer.Stop()
	select {
	case ok := <-done:
		return ok
	case <-timer.C:
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.doneCommandLocked(c.N)
	select {
	case ok := <-done:
		return ok
	default:
		return false
	}
}

// doneCommandLocked forgets a command: the mod did it, or it is too late.
func (h *Host) doneCommandLocked(n int) {
	for i, c := range h.commands {
		if c.N == n {
			h.commands = append(h.commands[:i:i], h.commands[i+1:]...)
			break
		}
	}
	delete(h.filled, n)
}

// Commands is what the mod is to do: the commands after the one numbered after, waited for until ctx ends.
func (h *Host) Commands(ctx context.Context, after int) []command {
	h.mu.Lock()
	h.modUp = true
	for {
		var out []command
		for _, c := range h.commands {
			if c.N > after {
				out = append(out, c)
			}
		}
		if len(out) > 0 {
			h.mu.Unlock()
			return out
		}
		changed := h.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
		h.mu.Lock()
	}
}

func raw(action map[string]any) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range action {
		out[k], _ = json.Marshal(v)
	}
	return out
}

// newID is a random UUID.
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	x := hex.EncodeToString(b)
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}
