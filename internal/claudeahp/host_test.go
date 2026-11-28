// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package claudeahp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The transcript entries below have the shapes Claude Code 2.1.329 writes (recorded against its TUI), cut down to what the adapter reads.

const testSession = "53da7c51-6ec3-4ebf-ace4-de6ab06841d6"

func ts(sec int) string { return fmt.Sprintf("2026-11-28T05:00:%02d.000Z", sec) }

func line(v map[string]any) []byte {
	v["sessionId"] = testSession
	out, _ := json.Marshal(v)
	return out
}

func prompt(uuid, text string, sec int) []byte {
	return line(map[string]any{"type": "user", "uuid": uuid, "timestamp": ts(sec), "promptSource": "typed",
		"message": map[string]any{"role": "user", "content": text}})
}

func assistant(uuid, msgID string, sec int, blocks ...map[string]any) []byte {
	content := []any{}
	for _, b := range blocks {
		content = append(content, b)
	}
	return line(map[string]any{"type": "assistant", "uuid": uuid, "timestamp": ts(sec), "message": map[string]any{"id": msgID, "role": "assistant",
		"model": "claude-opus-5-5", "content": content,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 20, "cache_read_input_tokens": 50, "cache_creation_input_tokens": 10}}})
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func toolUse(id, name string, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

func toolResult(uuid, id, content string, isError bool, sec int, record any) []byte {
	v := map[string]any{"type": "user", "uuid": uuid, "timestamp": ts(sec), "message": map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": isError}}}}
	if record != nil {
		v["toolUseResult"] = record
	}
	return line(v)
}

func turnDuration(ms int64, sec int) []byte {
	return line(map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": ms, "timestamp": ts(sec)})
}

func interrupt(sec int) []byte {
	return line(map[string]any{"type": "user", "timestamp": ts(sec), "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}}})
}

// typer records the keys the Host presses in the TUI.
type typer struct {
	mu        sync.Mutex
	enters    int
	interrupt int
}

func (t *typer) Enter() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.enters++
	return nil
}

func (t *typer) Interrupt() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.interrupt++
	return nil
}

func (t *typer) count() (enters, interrupts int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.enters, t.interrupt
}

func newHost(t *testing.T) (*Host, *typer) {
	t.Helper()
	ty := &typer{}
	h := New(Config{Session: testSession, Typer: ty, FillWait: 2 * time.Second, Now: func() time.Time { return time.Date(2026, 11, 28, 5, 1, 0, 0, time.UTC) }})
	return h, ty
}

// actions is every action the Host published, with its envelope.
func actions(h *Host) []envelope {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]envelope{}, h.log...)
}

func types(h *Host) []string {
	var out []string
	for _, e := range actions(h) {
		t, _ := e.Action["type"].(string)
		if e.RejectionReason != "" {
			t += " (rejected)"
		}
		out = append(out, t)
	}
	return out
}

func chatState(t *testing.T, h *Host) map[string]any {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	snap := h.snapshotLocked(h.main.Chat)
	// through JSON, as a client gets it
	data, _ := json.Marshal(snap["state"])
	var state map[string]any
	_ = json.Unmarshal(data, &state)
	return state
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestATurnOfTheTranscriptIsATurnOfTheChat(t *testing.T) {
	h, _ := newHost(t)
	h.Apply(prompt("u1", "run the tests", 1))
	h.Apply(assistant("a1", "msg_1", 2, map[string]any{"type": "thinking", "thinking": "I should run them."}))
	h.Apply(assistant("a2", "msg_1", 2, text("Running them.")))
	h.Apply(assistant("a3", "msg_1", 2, toolUse("toolu_1", "Bash", map[string]any{"command": "go test ./...", "description": "Run the tests"})))
	h.Apply(toolResult("u2", "toolu_1", "ok\tegzo\t0.4s", false, 3, nil))
	h.Apply(assistant("a4", "msg_2", 4, text("They **pass**.")))
	h.Apply(turnDuration(3200, 5))

	got := strings.Join(types(h), " ")
	want := "chat/turnStarted session/titleChanged chat/usage chat/responsePart chat/responsePart chat/toolCallStart chat/toolCallReady " +
		"chat/toolCallComplete chat/usage chat/responsePart chat/turnComplete"
	if got != want {
		t.Fatalf("actions:\n got %s\nwant %s", got, want)
	}
	state := chatState(t, h)
	turns := state["turns"].([]any)
	if len(turns) != 1 || state["activeTurn"] != nil {
		t.Fatalf("state = %v", state)
	}
	turn := turns[0].(map[string]any)
	if turn["id"] != "turn-u1" || turn["state"] != "complete" || turn["duration"] != float64(3200) {
		t.Errorf("turn = %v", turn)
	}
	if turn["message"].(map[string]any)["text"] != "run the tests" {
		t.Errorf("message = %v", turn["message"])
	}
	parts := turn["responseParts"].([]any)
	kinds := []string{}
	for _, p := range parts {
		kinds = append(kinds, p.(map[string]any)["kind"].(string))
	}
	if strings.Join(kinds, ",") != "reasoning,markdown,toolCall,markdown" {
		t.Errorf("parts = %v", kinds)
	}
	tc := parts[2].(map[string]any)["toolCall"].(map[string]any)
	if tc["status"] != "completed" || tc["success"] != true || tc["displayName"] != "Shell" || tc["pastTenseMessage"] != "Ran `go test ./...`" ||
		tc["toolInput"] != `{"command":"go test ./...","description":"Run the tests"}` {
		t.Errorf("tool call = %v", tc)
	}
	// usage counts each API message once: two messages, 20 output tokens each; the input is the last message's context
	usage := turn["usage"].(map[string]any)
	if usage["outputTokens"] != float64(40) || usage["inputTokens"] != float64(160) || usage["cacheReadTokens"] != float64(50) ||
		usage["model"] != "claude-opus-5-5" {
		t.Errorf("usage = %v", usage)
	}
	if state["title"] != "run the tests" {
		t.Errorf("the first prompt titles the testSession until Claude Code names it: %v", state["title"])
	}
	h.Apply(line(map[string]any{"type": "ai-title", "aiTitle": "Run the test suite"}))
	if chatState(t, h)["title"] != "Run the test suite" {
		t.Error("Claude Code's title is taken")
	}
}

func TestWhatIsNotTheChatIsLeftOut(t *testing.T) {
	h, _ := newHost(t)
	for _, l := range [][]byte{
		line(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"role": "user", "content": "Caveat: ..."}}),
		line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "<command-name>/model</command-name>"}}),
		line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "<local-command-stdout>Set model</local-command-stdout>"}}),
		line(map[string]any{"type": "user", "isSidechain": true, "message": map[string]any{"role": "user", "content": "a subagent's prompt"}}),
		line(map[string]any{"type": "user", "isCompactSummary": true, "message": map[string]any{"role": "user", "content": "Summary..."}}),
		line(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "date", "date": "2026-11-28"}}),
		line(map[string]any{"type": "permission-mode", "permissionMode": "default"}),
		[]byte("not json"),
	} {
		h.Apply(l)
	}
	if got := types(h); len(got) != 0 {
		t.Errorf("actions = %v", got)
	}
}

func TestAnInterruptCancelsTheTurnAndAnAPIErrorFailsIt(t *testing.T) {
	h, _ := newHost(t)
	h.Apply(prompt("u1", "slow work", 1))
	h.Apply(assistant("a1", "msg_1", 2, toolUse("toolu_1", "Bash", map[string]any{"command": "sleep 60"})))
	h.Apply(toolResult("u2", "toolu_1", "The user doesn't want to proceed with this tool use.", true, 4, nil))
	h.Apply(interrupt(4))
	h.Apply(prompt("u3", "say hello", 6))
	h.Apply(line(map[string]any{"type": "assistant", "uuid": "a2", "timestamp": ts(7), "isApiErrorMessage": true,
		"message": map[string]any{"id": "e1", "role": "assistant", "content": []any{text("API Error: 529 Overloaded")}}}))
	h.Apply(turnDuration(900, 8))

	turns := chatState(t, h)["turns"].([]any)
	if len(turns) != 2 {
		t.Fatalf("turns = %v", turns)
	}
	first, second := turns[0].(map[string]any), turns[1].(map[string]any)
	if first["state"] != "cancelled" || first["duration"] != float64(3000) {
		t.Errorf("first = %v", first)
	}
	if second["state"] != "error" {
		t.Fatalf("second = %v", second)
	}
	parts := second["responseParts"].([]any)
	last := parts[len(parts)-1].(map[string]any)
	if last["kind"] != "error" || !strings.Contains(fmt.Sprint(last["error"]), "529 Overloaded") {
		t.Errorf("the error is the turn's last part: %v", parts)
	}
}

func TestActionsTheAdapterDoesNotTakeAreRejected(t *testing.T) {
	h, _ := newHost(t)
	h.Dispatch(map[string]any{"type": "chat/draftChanged", "draft": "x"}, nil)
	h.Dispatch(map[string]any{"type": "chat/inputCompleted", "requestId": "nothing", "response": "accept"}, nil)
	h.Apply(prompt("u1", "hello", 1))
	h.Dispatch(map[string]any{"type": "chat/pendingMessageSet", "kind": "queued", "id": "s1", "message": map[string]any{"text": "a"}}, nil)
	h.Dispatch(map[string]any{"type": "chat/pendingMessageRemoved", "kind": "steering", "id": "s1"}, nil)
	var rejected []string
	for _, e := range actions(h) {
		if e.RejectionReason != "" {
			rejected = append(rejected, e.Action["type"].(string))
		}
	}
	if strings.Join(rejected, " ") != "chat/draftChanged chat/inputCompleted chat/pendingMessageRemoved" {
		t.Errorf("rejected = %v", rejected)
	}
}

func TestABackgroundTasksNotificationInTheTranscriptIsATurnByItsSummary(t *testing.T) {
	h, _ := newHost(t)
	h.Apply(line(map[string]any{"type": "user", "uuid": "u1", "timestamp": ts(1), "promptSource": "system",
		"message": map[string]any{"role": "user", "content": "<task-notification>\n<task-id>a1</task-id>\n<summary>Agent \"Look around\" finished</summary>\n</task-notification>"}}))
	if got := chatState(t, h)["activeTurn"].(map[string]any)["message"].(map[string]any)["text"]; got != `Background task: Agent "Look around" finished` {
		t.Errorf("message = %v", got)
	}
}
