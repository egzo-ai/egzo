// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package claudeahp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The events below have the shapes egzo's mod (mod/hooks/register.ts) sends, as it sent them against Claude Code 2.1.329's TUI.

// mod stands in for egzo's mod: it sends events, and does what the Host asks of the TUI (it fills the prompt box, or refuses to while it
// is told a dialog is open).
type mod struct {
	h      *Host
	boot   string
	mu     sync.Mutex
	seq    int
	fills  []string
	refuse int
	cancel context.CancelFunc
}

func newMod(t *testing.T, h *Host) *mod {
	ctx, cancel := context.WithCancel(context.Background())
	m := &mod{h: h, boot: "boot-1", cancel: cancel}
	t.Cleanup(cancel)
	go func() {
		after := 0
		for ctx.Err() == nil {
			for _, c := range h.Commands(ctx, after) {
				after = c.N
				m.mu.Lock()
				ok := m.refuse == 0
				if ok {
					m.fills = append(m.fills, c.Text)
				} else {
					m.refuse--
				}
				m.mu.Unlock()
				m.send(Event{Kind: "filled", N: c.N, OK: ok})
			}
		}
	}()
	return m
}

func (m *mod) send(events ...Event) {
	m.mu.Lock()
	for i := range events {
		m.seq++
		events[i].Seq = m.seq
	}
	m.mu.Unlock()
	m.h.Events(m.boot, 0, events)
}

func (m *mod) filled() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.fills...)
}

func input(v map[string]any) json.RawMessage {
	out, _ := json.Marshal(v)
	return out
}

func usage(out int64) *struct {
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	Model                    string `json:"model"`
} {
	return &struct {
		InputTokens              int64  `json:"input_tokens"`
		OutputTokens             int64  `json:"output_tokens"`
		CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
		Model                    string `json:"model"`
	}{100, out, 50, 10, "claude-opus-5-5"}
}

// typedTurn is a turn a person started in the terminal, as the mod tells it.
func typedTurn(m *mod, cc, text string) {
	m.send(Event{Kind: "prompt", Text: text, Origin: "composer"}, Event{Kind: "turnStart", TurnID: cc, Text: text},
		Event{Kind: "step", TurnID: cc, Step: 0})
}

func activeTurn(t *testing.T, h *Host) map[string]any {
	t.Helper()
	active, _ := chatState(t, h)["activeTurn"].(map[string]any)
	return active
}

func toolCall(t *testing.T, h *Host, id string) map[string]any {
	t.Helper()
	active := activeTurn(t, h)
	if active == nil {
		return nil
	}
	for _, p := range active["responseParts"].([]any) {
		if tc, ok := p.(map[string]any)["toolCall"].(map[string]any); ok && tc["toolCallId"] == id {
			return tc
		}
	}
	return nil
}

func lastAction(h *Host) envelope {
	log := actions(h)
	return log[len(log)-1]
}

func TestTheModStreamsATurnAsItHappens(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "run the tests")
	m.send(
		Event{Kind: "thinking", TurnID: "cc-1", Step: 0, Block: 0, Text: "I should "},
		Event{Kind: "thinking", TurnID: "cc-1", Step: 0, Block: 0, Text: "run them."},
		Event{Kind: "text", TurnID: "cc-1", Step: 0, Block: 1, Text: "Runn"},
		Event{Kind: "text", TurnID: "cc-1", Step: 0, Block: 1, Text: "ing them."},
		Event{Kind: "tool", TurnID: "cc-1", Step: 0, Block: 2, ID: "toolu_1", Name: "Bash"},
		Event{Kind: "input", TurnID: "cc-1", Step: 0, Block: 2, ID: "toolu_1", JSON: `{"command": "go test`},
		Event{Kind: "input", TurnID: "cc-1", Step: 0, Block: 2, ID: "toolu_1", JSON: ` ./..."}`},
		Event{Kind: "stop", TurnID: "cc-1", Step: 0, Usage: usage(20)},
	)
	// mid-stream, the chat has what streamed so far
	tc := toolCall(t, h, "toolu_1")
	if tc == nil || tc["status"] != "streaming" || tc["partialInput"] != `{"command": "go test ./..."}` {
		t.Fatalf("the tool call's arguments stream: %v", tc)
	}
	parts := activeTurn(t, h)["responseParts"].([]any)
	if parts[0].(map[string]any)["content"] != "I should run them." || parts[1].(map[string]any)["content"] != "Running them." {
		t.Fatalf("parts = %v", parts)
	}
	m.send(
		Event{Kind: "toolCall", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "go test ./..."})},
		Event{Kind: "toolResult", ID: "toolu_1", Tool: "Bash", Text: "ok\tegzo\t0.4s"},
		Event{Kind: "step", TurnID: "cc-1", Step: 1},
		Event{Kind: "text", TurnID: "cc-1", Step: 1, Block: 0, Text: "They **pass**."},
		Event{Kind: "stop", TurnID: "cc-1", Step: 1, Usage: usage(20)},
		Event{Kind: "turnEnd", TurnID: "cc-1", Reason: "answer", DurationMs: 3200},
	)
	got := strings.Join(types(h), " ")
	want := "chat/turnStarted session/titleChanged chat/responsePart chat/reasoning chat/responsePart chat/delta chat/toolCallStart " +
		"chat/toolCallDelta chat/toolCallDelta chat/usage chat/toolCallReady chat/toolCallComplete chat/responsePart chat/usage chat/turnComplete"
	if got != want {
		t.Fatalf("actions:\n got %s\nwant %s", got, want)
	}
	state := chatState(t, h)
	turn := state["turns"].([]any)[0].(map[string]any)
	if turn["id"] != "cc-1" || turn["state"] != "complete" || turn["duration"] != float64(3200) || turn["message"].(map[string]any)["text"] != "run the tests" {
		t.Errorf("turn = %v", turn)
	}
	parts = turn["responseParts"].([]any)
	var kinds []string
	for _, p := range parts {
		kinds = append(kinds, p.(map[string]any)["kind"].(string))
	}
	if strings.Join(kinds, ",") != "reasoning,markdown,toolCall,markdown" {
		t.Errorf("parts = %v", kinds)
	}
	tc = parts[2].(map[string]any)["toolCall"].(map[string]any)
	if tc["status"] != "completed" || tc["success"] != true || tc["displayName"] != "Shell" || tc["pastTenseMessage"] != "Ran `go test ./...`" ||
		tc["toolInput"] != `{"command":"go test ./..."}` || tc["partialInput"] != nil {
		t.Errorf("tool call = %v", tc)
	}
	if u := turn["usage"].(map[string]any); u["outputTokens"] != float64(40) || u["inputTokens"] != float64(160) || u["model"] != "claude-opus-5-5" {
		t.Errorf("usage = %v", u)
	}
	// a delta names the part it adds to
	for _, e := range actions(h) {
		if e.Action["type"] == "chat/delta" && (e.Action["partId"] != "cc-1-0-1" || e.Action["content"] != "ing them.") {
			t.Errorf("delta = %v", e.Action)
		}
	}
}

func TestOnceTheModIsThereTheTranscriptGivesTheTitleOnly(t *testing.T) {
	h, _ := newHost(t)
	h.Apply(prompt("u1", "from before the restart", 1))
	h.Apply(turnDuration(100, 2))
	m := newMod(t, h)
	m.send(Event{Kind: "ready", Session: testSession})
	h.Apply(prompt("u2", "read again by the transcript", 3))
	h.Apply(line(map[string]any{"type": "ai-title", "aiTitle": "Fix the parser"}))
	state := chatState(t, h)
	if len(state["turns"].([]any)) != 1 || state["activeTurn"] != nil {
		t.Errorf("the transcript's prompt is not taken twice: %v", state)
	}
	if state["title"] != "Fix the parser" {
		t.Errorf("title = %v", state["title"])
	}
}

func TestAPromptFromAClientIsPutInThePromptBoxAndSubmitted(t *testing.T) {
	h, ty := newHost(t)
	m := newMod(t, h)
	m.refuse = 2 // a dialog is open, then it is not
	origin := map[string]any{"clientId": "hub", "clientSeq": 1}
	h.Dispatch(map[string]any{"type": "chat/turnStarted", "turnId": "hub-1", "message": map[string]any{"text": "say hello", "origin": map[string]any{"kind": "user"}}}, origin)
	eventually(t, "Enter is pressed", func() bool { e, _ := ty.count(); return e == 1 })
	if got := m.filled(); len(got) != 1 || got[0] != "say hello" {
		t.Errorf("filled %v", got)
	}
	log := actions(h)
	if log[0].Action["type"] != "chat/turnStarted" || log[0].Action["turnId"] != "hub-1" || log[0].Origin["clientId"] != "hub" {
		t.Fatalf("the client's turn is echoed with its origin: %v", log)
	}
	// a second prompt while it runs is refused, as opencode-ahp refuses it
	h.Dispatch(map[string]any{"type": "chat/turnStarted", "turnId": "hub-2", "message": map[string]any{"text": "and this"}}, origin)
	// Claude Code takes the prompt: it is the same turn, not a new one
	typedTurn(m, "cc-1", "say hello")
	m.send(Event{Kind: "text", TurnID: "cc-1", Step: 0, Block: 0, Text: "Hello!"}, Event{Kind: "turnEnd", TurnID: "cc-1", Reason: "answer"})
	if got := strings.Join(types(h), " "); got != "chat/turnStarted session/titleChanged chat/turnStarted (rejected) chat/responsePart chat/turnComplete" {
		t.Fatalf("actions = %s", got)
	}
	turns := chatState(t, h)["turns"].([]any)
	if len(turns) != 1 || turns[0].(map[string]any)["id"] != "hub-1" {
		t.Errorf("turns = %v", turns)
	}
}

func TestAPromptNobodyPutsInThePromptBoxEndsInAnError(t *testing.T) {
	h, ty := newHost(t)
	h.cfg.FillWait = 300 * time.Millisecond // no mod
	h.Dispatch(map[string]any{"type": "chat/turnStarted", "turnId": "hub-1", "message": map[string]any{"text": "say hello"}}, nil)
	eventually(t, "the turn fails", func() bool { return len(chatState(t, h)["turns"].([]any)) == 1 })
	turn := chatState(t, h)["turns"].([]any)[0].(map[string]any)
	if turn["state"] != "error" || !strings.Contains(fmt.Sprint(turn["responseParts"]), "prompt box") {
		t.Errorf("turn = %v", turn)
	}
	if e, _ := ty.count(); e != 0 {
		t.Error("Enter is not pressed on an empty box")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.commands) != 0 {
		t.Errorf("a command too late is forgotten: %v", h.commands)
	}
}

func TestAPromptClaudeCodeStartsNoTurnForEndsAWhileLater(t *testing.T) {
	h, _ := newHost(t)
	unstartedTurn = 100 * time.Millisecond
	defer func() { unstartedTurn = 30 * time.Second }()
	newMod(t, h)
	h.Dispatch(map[string]any{"type": "chat/turnStarted", "turnId": "hub-1", "message": map[string]any{"text": "/help"}}, nil)
	eventually(t, "the turn ends", func() bool { return chatState(t, h)["activeTurn"] == nil })
	if turn := chatState(t, h)["turns"].([]any)[0].(map[string]any); turn["state"] != "complete" {
		t.Errorf("turn = %v", turn)
	}
}

func TestSteeringFromAClientIsSubmittedDuringTheTurnAndTakenAtItsNextStep(t *testing.T) {
	h, ty := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	h.Dispatch(map[string]any{"type": "chat/pendingMessageSet", "kind": "steering", "id": "s1",
		"message": map[string]any{"text": "also mention cats"}}, map[string]any{"clientId": "hub"})
	eventually(t, "it is submitted", func() bool { e, _ := ty.count(); return e == 1 })
	if chatState(t, h)["steeringMessage"] == nil {
		t.Fatal("it waits as the steering message")
	}
	// Claude Code took it during the turn: the Host's own, no new steering message
	m.send(Event{Kind: "prompt", Text: "also mention cats", Origin: "composer", TurnID: "cc-1"})
	if chatState(t, h)["steeringMessage"] == nil {
		t.Fatal("not given to the model yet")
	}
	m.send(Event{Kind: "step", TurnID: "cc-1", Step: 1})
	if got := strings.Join(types(h), " "); got != "chat/turnStarted session/titleChanged chat/pendingMessageSet chat/pendingMessageRemoved" {
		t.Fatalf("actions = %v", got)
	}
	if last := lastAction(h).Action; last["kind"] != "steering" || last["id"] != "s1" {
		t.Errorf("removed = %v", last)
	}
}

func TestSteeringTypedInTheTerminalIsShownToo(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	m.send(Event{Kind: "prompt", Text: "use tabs", Origin: "composer", TurnID: "cc-1"})
	steering, _ := chatState(t, h)["steeringMessage"].(map[string]any)
	if steering == nil || steering["message"].(map[string]any)["text"] != "use tabs" {
		t.Fatalf("steering = %v", steering)
	}
	m.send(Event{Kind: "step", TurnID: "cc-1", Step: 1})
	if chatState(t, h)["steeringMessage"] != nil {
		t.Error("taken")
	}
}

// A steering message the turn did not take: Claude Code starts the next turn with it.
func TestSteeringNotTakenStartsTheNextTurn(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	m.send(Event{Kind: "prompt", Text: "use tabs", Origin: "composer", TurnID: "cc-1"},
		Event{Kind: "turnEnd", TurnID: "cc-1", Reason: "answer"},
		Event{Kind: "turnStart", TurnID: "cc-2", Text: "use tabs"})
	if last := lastAction(h).Action; last["type"] != "chat/turnStarted" || last["queuedMessageId"] == nil {
		t.Fatalf("the next turn starts from the steering message: %v", last)
	}
	if chatState(t, h)["steeringMessage"] != nil {
		t.Error("it is no longer pending")
	}
}

func TestEnterWaitsForAnApprovalToBeGiven(t *testing.T) {
	h, ty := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "clean up")
	m.send(Event{Kind: "toolCall", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "rm -rf build"})},
		Event{Kind: "permission", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "rm -rf build"})})
	h.Dispatch(map[string]any{"type": "chat/pendingMessageSet", "kind": "steering", "id": "s1", "message": map[string]any{"text": "careful"}}, nil)
	eventually(t, "it is in the prompt box", func() bool { return len(m.filled()) == 1 })
	time.Sleep(300 * time.Millisecond)
	if e, _ := ty.count(); e != 0 {
		t.Fatal("Enter would answer the dialog")
	}
	m.send(Event{Kind: "toolResult", ID: "toolu_1", Tool: "Bash"}) // approved in the TUI
	eventually(t, "Enter once the dialog is gone", func() bool { e, _ := ty.count(); return e == 1 })
}

func TestAQueuedMessageWaitsForTheTurnAndThenStartsOne(t *testing.T) {
	h, ty := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	h.Dispatch(map[string]any{"type": "chat/pendingMessageSet", "kind": "queued", "id": "q1", "message": map[string]any{"text": "then this"}}, nil)
	h.Dispatch(map[string]any{"type": "chat/pendingMessageSet", "kind": "queued", "id": "q2", "message": map[string]any{"text": "not this"}}, nil)
	h.Dispatch(map[string]any{"type": "chat/pendingMessageRemoved", "kind": "queued", "id": "q2"}, nil)
	time.Sleep(100 * time.Millisecond)
	if len(m.filled()) != 0 {
		t.Fatal("nothing is submitted while the turn runs")
	}
	if queued := chatState(t, h)["queuedMessages"].([]any); len(queued) != 1 {
		t.Fatalf("queued = %v", queued)
	}
	m.send(Event{Kind: "turnEnd", TurnID: "cc-1", Reason: "answer"})
	eventually(t, "the queued message is submitted", func() bool { e, _ := ty.count(); return e == 1 })
	if got := m.filled(); got[0] != "then this" {
		t.Errorf("filled %v", got)
	}
	state := chatState(t, h)
	if state["activeTurn"] == nil || state["queuedMessages"] != nil {
		t.Fatalf("state = %v", state)
	}
	if started := lastAction(h).Action; started["type"] != "chat/turnStarted" || started["queuedMessageId"] != "q1" {
		t.Errorf("started = %v", started)
	}
}

func TestCancellingPressesEscAndTheModSaysWhenItStopped(t *testing.T) {
	h, ty := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	h.Dispatch(map[string]any{"type": "chat/turnCancelled", "turnId": "cc-1"}, nil)
	eventually(t, "Esc", func() bool { _, i := ty.count(); return i == 1 })
	if chatState(t, h)["activeTurn"] == nil {
		t.Fatal("the turn runs until Claude Code says it stopped")
	}
	m.send(Event{Kind: "turnEnd", TurnID: "cc-1", Reason: "aborted", Aborted: true, DurationMs: 1500})
	turn := chatState(t, h)["turns"].([]any)[0].(map[string]any)
	if turn["state"] != "cancelled" || turn["duration"] != float64(1500) {
		t.Fatalf("turn = %v", turn)
	}
	h.Dispatch(map[string]any{"type": "chat/turnCancelled", "turnId": "cc-1"}, nil)
	if got := types(h); got[len(got)-1] != "chat/turnCancelled (rejected)" {
		t.Errorf("a turn that does not run cannot be cancelled: %v", got)
	}
}

func TestATurnThatFailsOrIsRefusedEndsInAnError(t *testing.T) {
	for reason, want := range map[string]string{"error": "API Error: 529 Overloaded", "refusal": "refused to answer: unsafe"} {
		t.Run(reason, func(t *testing.T) {
			h, _ := newHost(t)
			m := newMod(t, h)
			typedTurn(m, "cc-1", "hello")
			e := Event{Kind: "turnEnd", TurnID: "cc-1", Reason: reason, Answer: "API Error: 529 Overloaded"}
			if reason == "refusal" {
				e.Refusal = &struct {
					Explanation string `json:"explanation"`
				}{"unsafe"}
			}
			m.send(e)
			turn := chatState(t, h)["turns"].([]any)[0].(map[string]any)
			if turn["state"] != "error" || !strings.Contains(fmt.Sprint(turn["responseParts"]), want) {
				t.Errorf("turn = %v", turn)
			}
		})
	}
}

func answerOf(h *Host, id string, wait time.Duration) chan [2]any {
	out := make(chan [2]any, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		d, gone := h.Answer(ctx, id)
		out <- [2]any{d, gone}
	}()
	return out
}

func TestAToolCallWaitsForAnApprovalInTheChat(t *testing.T) {
	for _, approved := range []bool{true, false} {
		t.Run(fmt.Sprint("approved=", approved), func(t *testing.T) {
			h, _ := newHost(t)
			m := newMod(t, h)
			typedTurn(m, "cc-1", "clean up")
			// the mod asks for the answer before its permission event arrived: the answer waits for it
			got := answerOf(h, "toolu_1", 5*time.Second)
			m.send(Event{Kind: "toolCall", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "rm -rf build"})},
				Event{Kind: "permission", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "rm -rf build"})})
			if tc := toolCall(t, h, "toolu_1"); tc["status"] != "pending-confirmation" || tc["confirmationTitle"] != "Allow Shell?" {
				t.Fatalf("tool call = %v", tc)
			}
			if s := chatState(t, h)["status"]; s != float64(statusInputNeeded) {
				t.Errorf("the chat waits for the person: status %v", s)
			}
			action := map[string]any{"type": "chat/toolCallConfirmed", "turnId": "cc-1", "toolCallId": "toolu_1", "approved": approved}
			if approved {
				action["confirmed"] = "user-action"
			} else {
				action["reason"], action["reasonMessage"] = "denied", "not the build dir"
			}
			h.Dispatch(action, map[string]any{"clientId": "hub"})
			answer := <-got
			decision, _ := answer[0].(map[string]any)
			if approved && decision["behavior"] != "allow" {
				t.Errorf("decision = %v", answer)
			}
			if !approved && (decision["behavior"] != "deny" || decision["message"] != "not the build dir") {
				t.Errorf("decision = %v", answer)
			}
			want := map[bool]string{true: "running", false: "cancelled"}[approved]
			if tc := toolCall(t, h, "toolu_1"); tc["status"] != want {
				t.Errorf("tool call = %v", tc)
			}
			h.Dispatch(action, nil)
			if got := types(h); got[len(got)-1] != "chat/toolCallConfirmed (rejected)" {
				t.Errorf("a second answer has nothing to answer: %v", got)
			}
		})
	}
}

func TestAnApprovalGivenInTheTerminalLetsTheModGo(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "clean up")
	m.send(Event{Kind: "toolCall", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "rm -rf build"})},
		Event{Kind: "permission", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "rm -rf build"})})
	got := answerOf(h, "toolu_1", 5*time.Second)
	m.send(Event{Kind: "toolResult", ID: "toolu_1", Tool: "Bash", Text: ""})
	select {
	case answer := <-got:
		if answer[0] != nil && answer[0].(map[string]any) != nil || answer[1] != true {
			t.Errorf("the TUI decided: gone, got %v", answer)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the mod still waits")
	}
	if tc := toolCall(t, h, "toolu_1"); tc["status"] != "completed" {
		t.Errorf("tool call = %v", tc)
	}
	// asked again (the mod's request was cut): still gone
	if _, gone := h.Answer(context.Background(), "toolu_1"); !gone {
		t.Error("gone stays gone")
	}
}

func TestASubagentsApprovalIsTheTUIs(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "clean up")
	m.send(Event{Kind: "permission", ID: "toolu_s", Tool: "Bash", AgentID: "a1", Input: input(map[string]any{"command": "ls"})})
	if _, gone := h.Answer(context.Background(), "toolu_s"); !gone {
		t.Error("nothing asks it in the chat")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if d, gone := h.Answer(ctx, "toolu_unknown"); d != nil || gone {
		t.Error("an approval the mod has not told of yet is waited for")
	}
}

func TestAQuestionIsAskedInTheChatAndItsAnswersGoBackToClaudeCode(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	questions := map[string]any{"questions": []any{
		map[string]any{"question": "Which color?", "header": "Color", "multiSelect": false,
			"options": []any{map[string]any{"label": "Red", "description": "warm"}, map[string]any{"label": "Blue", "description": "cool"}}},
		map[string]any{"question": "Which sizes?", "header": "Size", "multiSelect": true,
			"options": []any{map[string]any{"label": "S"}, map[string]any{"label": "M"}, map[string]any{"label": "L"}}},
	}}
	typedTurn(m, "cc-1", "ask me")
	m.send(Event{Kind: "toolCall", ID: "toolu_q", Tool: "AskUserQuestion", Input: input(questions)},
		Event{Kind: "permission", ID: "toolu_q", Tool: "AskUserQuestion", Input: input(questions)})
	if chatState(t, h)["status"] != float64(statusInputNeeded) {
		t.Fatal("it is asked")
	}
	var request map[string]any
	for _, e := range actions(h) {
		if e.Action["type"] == "chat/inputRequested" {
			request = e.Action["request"].(map[string]any)
		}
	}
	qs, _ := request["questions"].([]any)
	if request["id"] != "toolu_q" || len(qs) != 2 || qs[0].(map[string]any)["kind"] != "single-select" || qs[1].(map[string]any)["kind"] != "multi-select" {
		t.Fatalf("request = %v", request)
	}
	got := answerOf(h, "toolu_q", 5*time.Second)
	h.Dispatch(map[string]any{"type": "chat/inputCompleted", "requestId": "toolu_q", "response": "accept", "answers": map[string]any{
		"q0": map[string]any{"state": "submitted", "value": map[string]any{"kind": "selected", "value": "q0o1"}},
		"q1": map[string]any{"state": "submitted", "value": map[string]any{"kind": "selected-many", "value": []any{"q1o0", "q1o2"}, "freeformValues": []any{"XL"}}},
	}}, map[string]any{"clientId": "hub"})
	decision := (<-got)[0].(map[string]any)
	data, _ := json.Marshal(decision)
	var d struct {
		Behavior     string `json:"behavior"`
		UpdatedInput struct {
			Questions []any             `json:"questions"`
			Answers   map[string]string `json:"answers"`
		} `json:"updatedInput"`
	}
	_ = json.Unmarshal(data, &d)
	if d.Behavior != "allow" || len(d.UpdatedInput.Questions) != 2 || d.UpdatedInput.Answers["Which color?"] != "Blue" ||
		d.UpdatedInput.Answers["Which sizes?"] != "S, L, XL" {
		t.Errorf("decision = %s", data)
	}
}

func TestAQuestionAnsweredInTheTerminalIsShownAnswered(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	questions := map[string]any{"questions": []any{map[string]any{"question": "Which color?", "header": "Color",
		"options": []any{map[string]any{"label": "Red"}, map[string]any{"label": "Blue"}}}}}
	typedTurn(m, "cc-1", "ask me")
	m.send(Event{Kind: "toolCall", ID: "toolu_q", Tool: "AskUserQuestion", Input: input(questions)},
		Event{Kind: "permission", ID: "toolu_q", Tool: "AskUserQuestion", Input: input(questions)},
		Event{Kind: "toolResult", ID: "toolu_q", Tool: "AskUserQuestion", Text: `Your questions have been answered: "Which color?"="Red".`,
			Record: input(map[string]any{"questions": questions["questions"], "answers": map[string]any{"Which color?": "Red"}})})
	var completed map[string]any
	for _, e := range actions(h) {
		if e.Action["type"] == "chat/inputCompleted" {
			completed = e.Action
		}
	}
	if completed == nil || completed["response"] != "accept" || !strings.Contains(fmt.Sprint(completed["answers"]), "q0o0") {
		t.Errorf("completed = %v", completed)
	}
	if chatState(t, h)["status"] != float64(statusInProgress) {
		t.Error("the chat no longer waits")
	}
}

func TestTheUsageReportCarriesTheModelsContextWindowAndASubagentsStepDoesNotChangeIt(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "look around")
	// the main conversation's step sends its usage with the model's context window
	m.send(Event{Kind: "stop", TurnID: "cc-1", Step: 0, Usage: usage(20), ContextWindow: 200000})
	active := activeTurn(t, h)
	u, _ := active["usage"].(map[string]any)
	meta, _ := u["_meta"].(map[string]any)
	if meta == nil || meta["contextWindow"] != float64(200000) {
		t.Fatalf("the usage report carries the context window in _meta: %v", u)
	}
	// a subagent's step has usage too, but it is not the main conversation's context
	count := func() int {
		n := 0
		for _, a := range actions(h) {
			if a.Action["type"] == "chat/usage" {
				n++
			}
		}
		return n
	}
	before := count()
	m.send(
		Event{Kind: "turnStart", TurnID: "sub-1", AgentID: "a1", Text: "..."},
		Event{Kind: "step", TurnID: "sub-1", AgentID: "a1", Step: 0},
		Event{Kind: "stop", TurnID: "sub-1", AgentID: "a1", Step: 0, Usage: usage(20), ContextWindow: 1000},
		Event{Kind: "turnEnd", TurnID: "sub-1", AgentID: "a1", Reason: "answer"},
	)
	if got := count(); got != before {
		t.Errorf("a subagent's stop sent %d usage reports", got-before)
	}
	if u := activeTurn(t, h)["usage"].(map[string]any); u["inputTokens"] != float64(160) || u["_meta"].(map[string]any)["contextWindow"] != float64(200000) {
		t.Errorf("the main conversation's usage changed: %v", u)
	}
}

func TestASubagentsToolCallsAreShownInTheTurnAndWaitForApprovalsThere(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "look around")
	m.send(
		Event{Kind: "toolCall", ID: "toolu_t", Tool: "Task", Input: input(map[string]any{"description": "Explore the parser", "prompt": "..."})},
		Event{Kind: "agent", ToolCallID: "toolu_t", AgentID: "a1", Description: "Explore the parser"},
		Event{Kind: "turnStart", TurnID: "sub-1", AgentID: "a1", Text: "..."},
		Event{Kind: "step", TurnID: "sub-1", AgentID: "a1", Step: 0},
		Event{Kind: "text", TurnID: "sub-1", AgentID: "a1", Step: 0, Block: 0, Text: "not the main chat's"},
		Event{Kind: "toolCall", ID: "toolu_s1", Tool: "Read", AgentID: "a1", Input: input(map[string]any{"file_path": "/w/parser.go"})},
		Event{Kind: "toolResult", ID: "toolu_s1", Tool: "Read", AgentID: "a1", Text: "package parser"},
		Event{Kind: "toolCall", ID: "toolu_s2", Tool: "Bash", AgentID: "a1", Input: input(map[string]any{"command": "rm -rf build"})},
		Event{Kind: "permission", ID: "toolu_s2", Tool: "Bash", AgentID: "a1", Input: input(map[string]any{"command": "rm -rf build"})},
		// a fork of Claude Code's own, which the main loop did not start: not the chat's
		Event{Kind: "toolCall", ID: "toolu_x", Tool: "Read", AgentID: "compact-1", Input: input(map[string]any{"file_path": "/x"})},
		Event{Kind: "permission", ID: "toolu_x", Tool: "Read", AgentID: "compact-1"},
	)
	active := activeTurn(t, h)
	if active["id"] != "cc-1" || len(active["responseParts"].([]any)) != 3 {
		t.Fatalf("a subagent's turn and text are not the main chat's, its tool calls are: %v", active)
	}
	read := toolCall(t, h, "toolu_s1")
	meta, _ := read["_meta"].(map[string]any)
	if read["status"] != "completed" || read["displayName"] != "Explore the parser › Read file" || meta == nil ||
		meta["subagent"].(map[string]any)["toolCallId"] != "toolu_t" {
		t.Errorf("the subagent's tool call says whose it is: %v", read)
	}
	if tc := toolCall(t, h, "toolu_s2"); tc["status"] != "pending-confirmation" {
		t.Errorf("its approval waits in the chat: %v", tc)
	}
	if _, gone := h.Answer(context.Background(), "toolu_x"); !gone {
		t.Error("another loop's approval is the TUI's")
	}
	got := answerOf(h, "toolu_s2", 5*time.Second)
	h.Dispatch(map[string]any{"type": "chat/toolCallConfirmed", "turnId": "cc-1", "toolCallId": "toolu_s2", "approved": true}, nil)
	if d := (<-got)[0].(map[string]any); d["behavior"] != "allow" {
		t.Errorf("decision = %v", d)
	}
	m.send(Event{Kind: "turnEnd", TurnID: "sub-1", AgentID: "a1", Reason: "answer"})
	if activeTurn(t, h) == nil {
		t.Fatal("the subagent's end is not the turn's")
	}
}

func TestATUIThatRestartsEndsTheTurnItLeftOpen(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	m.boot = "boot-2"
	m.seq = 0
	m.send(Event{Kind: "ready", Session: testSession})
	turns := chatState(t, h)["turns"].([]any)
	if len(turns) != 1 || turns[0].(map[string]any)["state"] != "cancelled" {
		t.Errorf("turns = %v", turns)
	}
	// the new load counts from 1: its events are taken; one sent again is not
	typedTurn(m, "cc-2", "again")
	h.Events("boot-2", 0, []Event{{Seq: 1, Kind: "turnStart", TurnID: "cc-9", Text: "sent again"}})
	if active := activeTurn(t, h); active == nil || active["id"] != "cc-2" {
		t.Errorf("active = %v", active)
	}
}

func TestEventsTheModLostEndTheTurn(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "slow work")
	h.Events(m.boot, 12, nil)
	turn := chatState(t, h)["turns"].([]any)[0].(map[string]any)
	if turn["state"] != "error" || !strings.Contains(fmt.Sprint(turn["responseParts"]), "lost 12") {
		t.Errorf("turn = %v", turn)
	}
}

func TestABackgroundTasksNotificationIsShownByItsSummary(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	notification := "<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<summary>Background command \"make\" completed</summary>\n</task-notification>"
	m.send(Event{Kind: "prompt", Text: notification, Origin: "task-notification"}, Event{Kind: "turnStart", TurnID: "cc-1", Text: notification})
	if got := activeTurn(t, h)["message"].(map[string]any)["text"]; got != `Background task: Background command "make" completed` {
		t.Errorf("message = %v", got)
	}
}

// Claude Code runs a subagent in the background: the turn that started it may end before it does. Its open tool calls, and the approvals
// they wait for, go on in a turn of their own, which its end ends.
func TestASubagentsWorkGoesOnPastTheTurnThatStartedIt(t *testing.T) {
	h, _ := newHost(t)
	m := newMod(t, h)
	typedTurn(m, "cc-1", "look around")
	m.send(
		Event{Kind: "toolCall", ID: "toolu_t", Tool: "Agent", Input: input(map[string]any{"description": "Explore", "prompt": "..."})},
		Event{Kind: "agent", ToolCallID: "toolu_t", AgentID: "a1", Description: "Explore"},
		Event{Kind: "toolResult", ID: "toolu_t", Tool: "Agent", Text: "Async agent launched successfully."},
		Event{Kind: "toolCall", ID: "toolu_s1", Tool: "Bash", AgentID: "a1", Input: input(map[string]any{"command": "touch x"})},
		Event{Kind: "permission", ID: "toolu_s1", Tool: "Bash", AgentID: "a1", Input: input(map[string]any{"command": "touch x"})},
		Event{Kind: "turnEnd", TurnID: "cc-1", Reason: "answer"},
	)
	state := chatState(t, h)
	active, _ := state["activeTurn"].(map[string]any)
	if len(state["turns"].([]any)) != 1 || active == nil || active["message"].(map[string]any)["text"] != "Subagent at work: Explore" {
		t.Fatalf("the subagent's work goes on in a turn of its own: %v", state)
	}
	if tc := toolCall(t, h, "toolu_s1"); tc["status"] != "pending-confirmation" {
		t.Fatalf("its approval still waits: %v", tc)
	}
	got := answerOf(h, "toolu_s1", 5*time.Second)
	h.Dispatch(map[string]any{"type": "chat/toolCallConfirmed", "turnId": active["id"], "toolCallId": "toolu_s1", "approved": true}, nil)
	if d := (<-got)[0].(map[string]any); d["behavior"] != "allow" {
		t.Errorf("decision = %v", d)
	}
	m.send(Event{Kind: "toolResult", ID: "toolu_s1", Tool: "Bash", AgentID: "a1", Text: ""},
		Event{Kind: "turnEnd", TurnID: "sub-1", AgentID: "a1", Reason: "answer"})
	state = chatState(t, h)
	if state["activeTurn"] != nil || len(state["turns"].([]any)) != 2 {
		t.Fatalf("the subagent's end ends it: %v", state)
	}
	// a subagent at work while Claude Code is idle has a turn too; a prompt makes way for it
	m.send(Event{Kind: "toolCall", ID: "toolu_s2", Tool: "Read", AgentID: "a1", Input: input(map[string]any{"file_path": "/x"})})
	if active := activeTurn(t, h); active == nil || toolCall(t, h, "toolu_s2") == nil {
		t.Fatalf("active = %v", active)
	}
	h.Dispatch(map[string]any{"type": "chat/turnStarted", "turnId": "hub-1", "message": map[string]any{"text": "and now?"}}, nil)
	if active := activeTurn(t, h); active["id"] != "hub-1" || toolCall(t, h, "toolu_s2") == nil {
		t.Errorf("the hub's turn takes the subagent's open tool call: %v", active)
	}
}
