// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package ahphelper is the harness-agnostic AHP helper that runs inside an agent's container next to the harness's TUI. It serves the
// Agent Host Protocol (https://github.com/microsoft/agent-host-protocol) on the container's loopback for `egzo agent ahp`, the link's
// filter and the hub's Rich UI, and talks to a per-harness extension over a Unix socket.
//
// The helper knows nothing about a harness. The extension, custom to each harness, sends normalized events (prompts, turns, streaming
// text and thinking, tool calls, usage, approvals and questions) and long-polls for commands (a prompt to submit, a turn to cancel).
// The helper owns the AHP chat: turns, snapshots, replay, pending messages, approvals and the wire protocol.
package ahphelper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/ahp"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// Keys reaches the harness's TUI terminal through the session holder, for harnesses whose extensions need a key pressed there (Enter to
// submit a staged prompt, Escape to stop a turn). nil means the harness needs no terminal keys.
type Keys interface {
	// Press sends a key to the terminal: the exact bytes the terminal expects.
	Press(key string) error
}

// Config is what a Host serves.
type Config struct {
	// Session is the harness's main session id: the one the TUI was started on.
	Session string
	// Keys reaches the TUI's terminal; nil for a harness whose extension submits prompts and cancels without terminal keys.
	Keys Keys
	// PromptWait is how long a prompt waits for the extension to accept it (or a harness turn to start); 0 is 90 seconds.
	PromptWait time.Duration
	// Version is the helper's, for initialize.
	Version string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// StatePath is where the chat's finished turns and title are kept across restarts; empty keeps nothing.
	StatePath string
}

// Host is the AHP server of one main session: its chat, its connections, and the actions it sent, for clients that reconnect.
type Host struct {
	cfg  Config
	main ahp.MainSession
	// unstartedTurn, when set (by a test), replaces the package's unstartedTurn
	unstartedTurn time.Duration

	mu       sync.Mutex
	provider string
	title    string
	created  string
	turns    []map[string]any // finished, as a snapshot holds them
	live     *turn
	// steering is the message for the turn that runs that the harness has not taken yet: the hub's, or one typed in the terminal
	steering *pendingMessage
	// queued are the hub's messages for after the turn that runs, kept here and submitted when it ends
	queued []pendingMessage
	seq    int
	log    []sentEnvelope
	conns  map[*conn]struct{}
	// clients are the clientIds that initialized or reconnected: one known gets what it missed, an unknown one a snapshot
	clients map[string]bool
	// waits are the answers the extension waits for, by tool call id: an approval (chat/toolCallConfirmed) or answers (chat/inputCompleted);
	// gone are the tool calls it may still ask about that nothing will answer here any more (answered in the TUI, a subagent's)
	waits map[string]*waiter
	gone  map[string]bool
	// answered are the waits a client answered that the extension has not collected the answer of yet
	answered map[string]*waiter
	// changed is closed, and made anew, whenever the chat changes: what waits for a wait to be there wakes up
	changed chan struct{}
	// typing carries what is to be done in the TUI, in order
	typing chan func()

	// the extension: whether it reached the helper, the load it is (its boot) and the last of its events taken, the commands that wait
	// for it, their results, and the keys waiting for no dialog to be open
	extUp       bool
	extBoot     string
	extSeq      int
	epoch       string
	commands    []command
	commandN    int
	results     map[int]chan commandResult
	pendingKeys []keyPress
	// agents are the subagents of the main loop by id: their tool calls are shown in the turn
	agents map[string]*subagent
	// origin is where the prompt of the next turn came from (the extension's prompt event comes before its turn's start)
	origin string
}

// command is something the helper asks the extension to do: submit a prompt (a turn, or steering in a running one), or stop a turn.
type command struct {
	N        int    `json:"n"`
	Op       string `json:"op"` // "prompt" or "cancel"
	Text     string `json:"text,omitempty"`
	Delivery string `json:"delivery,omitempty"` // "turn" or "steer"
	TurnID   string `json:"turnId,omitempty"`
	// boot is the extension load this command is for; empty before the first load says anything. sent says the load received it.
	// Commands the old load received (and steering/cancel, which belonged to its turn) are dropped when a new load starts.
	boot      string
	sent      bool
	delivered chan struct{}
	steerID   string
}

// commandResult is the extension's answer to a command: it was accepted, or why it was not.
type commandResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// keyPress is a terminal key the extension asked the helper to send, after the current dialogs (if Wait) are gone.
type keyPress struct {
	Key  string
	Wait bool
}

// subagent is a subagent of the main loop: the tool call that started it, in the turn it runs in, and what it was asked to do.
type subagent struct {
	toolCallID  string
	turnID      string
	description string
}

// waiter is an approval or a question the extension waits on: it gets the client's answer, or gone closes when there is nothing to
// answer any more (the tool call has its result, the turn ended).
type waiter struct {
	answer chan map[string]json.RawMessage
	gone   chan struct{}
	// question is a question (AHP input request) rather than a tool-call approval
	question bool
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
	h.flushKeysLocked()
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
	// taken says the harness has it (it was submitted during the turn), at step: it reaches the model with the step after that one, or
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

// sentEnvelope is an envelope as it was sent, for replays. The text is kept, not the action: the parts and tool calls in an action are
// the live turn's own, which go on changing after it (a part grows with each delta).
type sentEnvelope struct {
	channel   string
	serverSeq int
	params    json.RawMessage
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
	// bound says the harness started it (cc is its turn id there): a turn a client started is live from the moment it is sent
	bound bool
	cc    string
	// background is the subagent a turn shows the work of, when the harness itself is idle (backgroundTurnLocked)
	background string
	// step is the model request that runs; blocks are the parts of the streaming ones, by step and content block, and streamed the tool
	// calls whose arguments stream, by id
	step   int
	blocks map[string]map[string]any
	// tools are its tool calls, by id: the toolCall object inside its part
	tools map[string]map[string]any
	// past is what each tool call did, in words, for when it completes
	past map[string]string
	// asked are the tool calls the extension asked about, by tool call id
	asked map[string]bool
	// counted are the API messages whose usage is in usage
	counted map[string]bool
	output  int64
	// failure is the API error the harness reported, if the turn ended on one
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
		provider: "egzo",
		epoch:    newID(),
		created:  cfg.Now().UTC().Format(time.RFC3339),
		conns:    map[*conn]struct{}{},
		clients:  map[string]bool{},
		waits:    map[string]*waiter{},
		gone:     map[string]bool{},
		answered: map[string]*waiter{},
		changed:  make(chan struct{}),
		typing:   make(chan func(), 1024),
		results:  map[int]chan commandResult{},
		agents:   map[string]*subagent{},
	}
	h.loadState()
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
	params, _ := json.Marshal(e)
	h.log = append(h.log, sentEnvelope{channel: channel, serverSeq: h.seq, params: params})
	if len(h.log) > keptEnvelopes {
		h.log = append([]sentEnvelope{}, h.log[len(h.log)-keptEnvelopes/2:]...)
	}
	note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "action", "params": json.RawMessage(params)})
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
	return "Agent"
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
		state = map[string]any{"resource": h.main.Session, "provider": h.provider, "title": h.titleLocked(), "status": h.statusLocked(),
			"createdAt": h.created, "modifiedAt": h.now(), "lifecycle": "ready", "activeClients": []any{}, "chats": []any{},
			"defaultChat": h.main.Chat}
	case ahp.RootChannel:
		state = map[string]any{"agents": []any{map[string]any{"provider": h.provider, "displayName": h.provider, "description": "through egzo"}}}
	default:
		return nil
	}
	return map[string]any{"resource": channel, "state": state, "fromSeq": h.seq}
}

func (h *Host) summaryLocked() map[string]any {
	return map[string]any{"resource": h.main.Session, "provider": h.provider, "title": h.titleLocked(), "status": h.statusLocked(),
		"createdAt": h.created, "modifiedAt": h.now(), "defaultChat": h.main.Chat}
}

func (h *Host) setTitleLocked(title string) {
	title = termsafe.ClipRunes(oneLine(title), 120)
	if title == "" || title == h.title {
		return
	}
	h.title = title
	h.publish(h.main.Session, map[string]any{"type": "session/titleChanged", "title": title}, nil, "")
	h.saveLocked()
}

// savedState is the part of a chat the helper keeps across a restart: its finished turns and title. The live turn and the extension's
// current state are not: the extension sends its events as they happen, and a turn that was running when the helper stopped is over.
type savedState struct {
	Session  string           `json:"session,omitempty"`
	Provider string           `json:"provider,omitempty"`
	Title    string           `json:"title,omitempty"`
	Created  string           `json:"created,omitempty"`
	Turns    []map[string]any `json:"turns,omitempty"`
}

// loadState reads StatePath, if it is there. A damaged or missing one leaves the chat empty: what people see must not keep the helper
// from starting.
func (h *Host) loadState() {
	if h.cfg.StatePath == "" {
		return
	}
	data, err := os.ReadFile(h.cfg.StatePath)
	if err != nil {
		return
	}
	var saved savedState
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	if saved.Session != "" && saved.Session != h.cfg.Session {
		return // another main session's chat
	}
	h.title, h.turns = saved.Title, saved.Turns
	if saved.Provider != "" {
		h.provider = saved.Provider
	}
	if saved.Created != "" {
		h.created = saved.Created
	}
}

// saveLocked writes the finished chat to StatePath, atomically (a temporary file renamed over it), best effort. h.mu is held.
func (h *Host) saveLocked() {
	if h.cfg.StatePath == "" {
		return
	}
	data, err := json.Marshal(savedState{Session: h.cfg.Session, Provider: h.provider, Title: h.title, Created: h.created, Turns: h.turns})
	if err != nil {
		return
	}
	dir := filepath.Dir(h.cfg.StatePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp := h.cfg.StatePath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}
	_ = os.Rename(tmp, h.cfg.StatePath)
}

func sameText(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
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
		asked: map[string]bool{}, counted: map[string]bool{}, blocks: map[string]map[string]any{}}
	action["startedAt"] = at
	h.publish(h.main.Chat, action, origin, "")
	if h.title == "" {
		h.setTitleLocked(text)
	}
}

func (h *Host) partLocked(part map[string]any) {
	h.live.parts = append(h.live.parts, part)
	h.chat(map[string]any{"type": "chat/responsePart", "turnId": h.live.id, "part": part})
}

func (h *Host) resultLocked(id, text string, isError bool, response string, answers map[string]any) {
	h.dropWaitLocked(id)
	t := h.live
	if t == nil {
		return
	}
	tc := t.tools[id]
	if tc == nil {
		return
	}
	if response != "" || answers != nil {
		h.answeredLocked(id, response, answers, isError)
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
		result["error"] = map[string]any{"message": termsafe.ClipRunes(oneLine(text), 300)}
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
	h.flushKeysLocked()
}

// answeredLocked closes the question a tool call asked, with what the TUI says was answered, if the chat did not answer it.
func (h *Host) answeredLocked(id, response string, answers map[string]any, failed bool) {
	for _, p := range h.live.parts {
		request, _ := p["request"].(map[string]any)
		if p["kind"] != "inputRequest" || request == nil || request["id"] != id || p["response"] != nil {
			continue
		}
		if response == "" {
			response = "accept"
			if failed {
				response = "cancel"
			}
		}
		p["response"] = response
		action := map[string]any{"type": "chat/inputCompleted", "turnId": h.live.id, "requestId": id, "response": response}
		if answers != nil {
			action["answers"] = answers
			request["answers"] = answers
		}
		h.chat(action)
	}
}

// endLocked ends the turn that runs: complete, cancelled or error. duration 0 is measured, up to at when it is a timestamp.
func (h *Host) endLocked(state string, duration int64, at string) {
	h.finishLocked(state, duration, at, false)
}

// finishLocked ends the turn that runs. With carry, the tool calls of subagents still open in it are not forgotten but handed back:
// A harness may run a subagent in the background, past the turn that started it, and the caller shows them in the next turn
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
			message = "the harness stopped on an error"
		}
		errorPart := map[string]any{"kind": "error", "error": map[string]any{"errorType": "HarnessError", "message": message}}
		h.chat(map[string]any{"type": "chat/error", "turnId": t.id, "duration": duration, "part": errorPart})
		t.parts = append(t.parts, errorPart)
	}
	h.turns = append(h.turns, t.json(state, duration))
	h.saveLocked()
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
	// a steering message the turn did not take becomes the next turn's prompt in the harness: it waits for it. Otherwise the hub's next
	// queued message starts a turn now.
	if h.steering == nil {
		h.startQueuedLocked()
	}
	return carried
}

// startQueuedLocked starts the hub's next queued message as a turn when none waits for a steering message. h.mu is held.
func (h *Host) startQueuedLocked() {
	if len(h.queued) == 0 {
		return
	}
	next := h.queued[0]
	h.queued = h.queued[1:]
	id := newID()
	h.typeTurnLocked(id, next.Text, map[string]any{"type": "chat/turnStarted", "turnId": id, "message": userMessage(next.Text),
		"queuedMessageId": next.ID}, nil)
}

// dropSteeringLocked removes the steering message waiting for the turn (id, or any when id is empty) and tells the chat, so a
// steering command that failed or timed out does not block the queue. h.mu is held.
func (h *Host) dropSteeringLocked(id string) {
	if h.steering == nil || (id != "" && h.steering.ID != id) {
		return
	}
	s := h.steering
	h.steering = nil
	h.chat(map[string]any{"type": "chat/pendingMessageRemoved", "kind": "steering", "id": s.ID})
	if h.live == nil {
		h.startQueuedLocked()
	}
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

// backgroundTurnLocked starts a turn for the work of a subagent running in the background while the harness is idle: its tool calls,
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

// permissionLocked is a harness's permission request about a tool call of the main loop, which the extension waits on: the harness shows
// its dialog in the TUI meanwhile, and the first answer wins. The tool call waits for an approval in the chat.
func (h *Host) permissionLocked(id string) {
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
	display, _ := tc["displayName"].(string)
	tc["status"] = "pending-confirmation"
	tc["confirmationTitle"] = "Allow " + display + "?"
	delete(tc, "confirmed")
	h.chat(map[string]any{"type": "chat/toolCallReady", "turnId": t.id, "toolCallId": id, "invocationMessage": tc["invocationMessage"],
		"toolInput": tc["toolInput"], "confirmationTitle": tc["confirmationTitle"]})
	h.waits[id] = newWaiter()
}

// inputRequestLocked is a question the harness asks about a tool call (an AHP input request, built by the extension): it waits in the
// chat for the person's answer, and in the TUI at once.
func (h *Host) inputRequestLocked(id string, request json.RawMessage) {
	t := h.live
	if t == nil || id == "" || h.waits[id] != nil || t.asked[id] {
		h.goneLocked(id)
		return
	}
	var req map[string]any
	if json.Unmarshal(request, &req) != nil || req == nil {
		h.goneLocked(id)
		return
	}
	req["id"] = id
	t.asked[id] = true
	t.parts = append(t.parts, map[string]any{"kind": "inputRequest", "request": req})
	h.chat(map[string]any{"type": "chat/inputRequested", "turnId": t.id, "request": req})
	w := newWaiter()
	w.question = true
	h.waits[id] = w
}

// Answer is what the extension gets when it asks for the chat's answer to a tool call's approval or question: the answer (approved, or
// response and answers), or gone when nothing will answer it here (answered in the TUI, or nothing asks it in the chat), or neither when
// the wait is not over before ctx ends (the extension asks again).
func (h *Host) Answer(ctx context.Context, id string) (answer map[string]any, gone bool) {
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

// decisionOf is the client's answer (chat/toolCallConfirmed, chat/inputCompleted) as the extension receives it.
func decisionOf(w *waiter, got map[string]json.RawMessage) map[string]any {
	if w.question {
		var response string
		_ = json.Unmarshal(got["response"], &response)
		out := map[string]any{"response": response}
		if raw, ok := got["answers"]; ok && len(raw) > 0 {
			var answers map[string]any
			if json.Unmarshal(raw, &answers) == nil && answers != nil {
				out["answers"] = answers
			}
		}
		return out
	}
	var approved bool
	_ = json.Unmarshal(got["approved"], &approved)
	out := map[string]any{"approved": approved}
	if !approved {
		var why string
		_ = json.Unmarshal(got["reasonMessage"], &why)
		if why == "" {
			why = "The person denied this tool call, in egzo's chat."
		}
		out["reasonMessage"] = why
	}
	return out
}

// waitingLocked says an approval or a question waits: its dialog is open in the TUI, and a key pressed there now would answer it.
func (h *Host) waitingLocked() bool { return len(h.waits) > 0 }

// pressKeyLocked sends a key to the TUI through the session holder, in order with the other keys. h.mu is held.
func (h *Host) pressKeyLocked(key string) {
	if h.cfg.Keys == nil || key == "" {
		return
	}
	keys := h.cfg.Keys
	h.typing <- func() { _ = keys.Press(key) }
}

// flushKeysLocked sends the keys that waited for the dialogs to be gone, once none is open. h.mu is held.
func (h *Host) flushKeysLocked() {
	if h.waitingLocked() || len(h.pendingKeys) == 0 {
		return
	}
	keys := h.pendingKeys
	h.pendingKeys = nil
	for _, k := range keys {
		h.pressKeyLocked(k.Key)
	}
}

// ─── What clients ask ───────────────────────────────────────────────────────────────────────────────────────────────────────────────────

// Rejections, in the words opencode-ahp uses where it has them.
const (
	rejectBusy     = "a turn is already active; follow-up messages go via chat/pendingMessageSet"
	rejectNoWait   = "nothing waits for that answer"
	rejectSteering = "the harness already has the steering message: it cannot be taken back"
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
		case strings.TrimSpace(text()) == "" || str("turnId") == "":
			reject("a turn needs an id and a prompt")
		default:
			// the harness is idle: a turn that shows a subagent's work in the background makes way, its open tool calls go on in this one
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
			h.endLocked("cancelled", 0, "") // the harness runs no turn to stop: the chat stops showing the subagent's work
			return
		}
		if !h.live.bound {
			h.endLocked("cancelled", 0, "")
			return
		}
		h.cancelLocked(h.live.id) // the harness says when it stopped
	case "chat/pendingMessageSet":
		kind, id, message := str("kind"), str("id"), text()
		switch {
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
			h.steerLocked(id, message)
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
		h.flushKeysLocked()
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
		h.flushKeysLocked()
	default:
		reject(str("type") + " is not supported by egzo's AHP helper")
	}
}

// typeTurnLocked starts a turn a client asked for (or the next queued message), and asks the extension to submit its prompt. The turn is
// live from now: the harness's start of the turn binds it. One the extension could not submit ends in an error, one the harness did not
// start a turn for (a slash command it ran itself) ends a while later.
func (h *Host) typeTurnLocked(id, text string, action, origin map[string]any) {
	h.startLocked(id, text, "", action, origin)
	n, done, delivered := h.enqueuePromptLocked(text, "turn")
	go h.awaitTurnBinding(id, n, done, delivered)
}

// steerLocked asks the extension to inject a steering message into the running turn.
func (h *Host) steerLocked(id, text string) {
	c := command{Op: "prompt", Text: text, Delivery: "steer", steerID: id}
	n, done, delivered := h.enqueueLocked(c)
	go func() {
		result, answered := h.waitCommand(done, delivered, h.promptWait(0))
		h.mu.Lock()
		h.doneCommandLocked(n)
		if !answered || !result.OK {
			h.dropSteeringLocked(id)
			h.flushKeysLocked()
		}
		h.mu.Unlock()
	}()
}

// waitCommand waits for the extension to receive command done (delivered), then for its result, each up to timeout.
func (h *Host) waitCommand(done <-chan commandResult, delivered <-chan struct{}, timeout time.Duration) (commandResult, bool) {
	select {
	case <-delivered:
	case result := <-done:
		return result, true
	case <-time.After(timeout):
		return commandResult{OK: false, Error: "the harness extension did not receive the command"}, false
	}
	select {
	case result := <-done:
		return result, true
	case <-time.After(timeout):
		return commandResult{OK: false, Error: "the harness extension did not answer"}, false
	}
}

// awaitTurnBinding waits for the extension to accept the prompt command, and then for the harness to start the turn. A prompt accepted
// but never started (a slash command the TUI ran itself) ends complete after unstartedTurn.
func (h *Host) awaitTurnBinding(id string, n int, done <-chan commandResult, delivered <-chan struct{}) {
	result, answered := h.waitCommand(done, delivered, h.promptWait(0))
	if !answered || !result.OK {
		h.mu.Lock()
		h.doneCommandLocked(n)
		if h.live != nil && h.live.id == id && !h.live.bound {
			why := result.Error
			if why == "" {
				why = "the harness extension did not answer"
			}
			h.live.failure = "the prompt could not be submitted: " + why
			h.endLocked("error", 0, "")
		}
		h.mu.Unlock()
		return
	}
	h.mu.Lock()
	h.doneCommandLocked(n)
	waiting := h.live != nil && h.live.id == id && !h.live.bound
	h.mu.Unlock()
	if !waiting {
		return
	}
	deadline := time.Now().Add(h.unstartedWait())
	for time.Now().Before(deadline) {
		h.mu.Lock()
		waiting = h.live != nil && h.live.id == id && !h.live.bound
		h.mu.Unlock()
		if !waiting {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.live != nil && h.live.id == id && !h.live.bound {
		h.endLocked("complete", 0, "")
	}
}

// unstartedTurn is how long a prompt the harness took has to start a turn.
const unstartedTurn = 30 * time.Second

// unstartedWait is unstartedTurn, or the shorter wait a test gave this Host. It is a field, not a package variable, so a test
// that shortens it does not race the goroutines an earlier test's Host left running.
func (h *Host) unstartedWait() time.Duration {
	if h.unstartedTurn > 0 {
		return h.unstartedTurn
	}
	return unstartedTurn
}

func (h *Host) promptWait(fallback time.Duration) time.Duration {
	if h.cfg.PromptWait > 0 {
		return h.cfg.PromptWait
	}
	if fallback > 0 {
		return fallback
	}
	return 90 * time.Second
}

// enqueuePromptLocked adds a prompt command for the extension to pick up, and returns its number, its result channel and the channel
// that is closed when the extension receives it.
func (h *Host) enqueuePromptLocked(text, delivery string) (int, chan commandResult, chan struct{}) {
	return h.enqueueLocked(command{Op: "prompt", Text: text, Delivery: delivery})
}

// enqueueLocked adds a command for the current extension load. h.mu is held.
func (h *Host) enqueueLocked(c command) (int, chan commandResult, chan struct{}) {
	h.commandN++
	c.N = h.commandN
	c.boot = h.extBoot
	c.delivered = make(chan struct{})
	h.commands = append(h.commands, c)
	done := make(chan commandResult, 1)
	if h.results == nil {
		h.results = map[int]chan commandResult{}
	}
	h.results[c.N] = done
	h.touched()
	return c.N, done, c.delivered
}

// cancelLocked asks the extension to stop the turn that runs.
func (h *Host) cancelLocked(turnID string) {
	n, done, delivered := h.enqueueLocked(command{Op: "cancel", TurnID: turnID})
	go func() {
		_, _ = h.waitCommand(done, delivered, h.promptWait(0))
		h.mu.Lock()
		h.doneCommandLocked(n)
		h.mu.Unlock()
	}()
}

// doneCommandLocked forgets a command: the extension accepted it, or it is too late.
func (h *Host) doneCommandLocked(n int) {
	for i, c := range h.commands {
		if c.N == n {
			h.commands = append(h.commands[:i:i], h.commands[i+1:]...)
			break
		}
	}
	delete(h.results, n)
}

// noteBootLocked records the extension load that boot names. A new load drops what belonged to the old one: commands it received,
// and steering/cancel, which no longer apply; a prompt still waiting for an extension stays for the new load. h.mu is held.
func (h *Host) noteBootLocked(boot string) {
	if boot == "" || boot == h.extBoot {
		return
	}
	old := h.extBoot
	h.extBoot, h.extSeq = boot, 0
	if old == "" {
		for i := range h.commands {
			if h.commands[i].boot == "" {
				h.commands[i].boot = boot
			}
		}
		return
	}
	kept := make([]command, 0, len(h.commands))
	var droppedSteering []string
	for _, c := range h.commands {
		if c.boot == old && (c.sent || c.Op == "cancel" || c.Delivery == "steer") {
			if done := h.results[c.N]; done != nil {
				select {
				case done <- commandResult{OK: false, Error: "the harness restarted"}:
				default:
				}
			}
			delete(h.results, c.N)
			if c.Delivery == "steer" {
				droppedSteering = append(droppedSteering, c.steerID)
			}
			continue
		}
		c.boot = boot
		kept = append(kept, c)
	}
	h.commands = kept
	h.pendingKeys = nil
	for _, id := range droppedSteering {
		h.dropSteeringLocked(id)
	}
}

// Commands is what the extension is to do: the commands after the one numbered after, waited for until ctx ends.
func (h *Host) Commands(ctx context.Context, boot string, after int) []command {
	h.mu.Lock()
	h.extUp = true
	h.noteBootLocked(boot)
	if after > h.commandN {
		after = 0 // a new helper numbers from 1 again
	}
	for {
		var out []command
		for i := range h.commands {
			c := &h.commands[i]
			if c.N > after {
				if !c.sent {
					c.sent = true
					if c.delivered != nil {
						close(c.delivered)
					}
				}
				out = append(out, *c)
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
		out[k] = json.RawMessage(mustJSON(v))
	}
	return out
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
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
