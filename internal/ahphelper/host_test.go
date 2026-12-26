// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package ahphelper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testSession = "53da7c51-6ec3-4ebf-ace4-de6ab06841d6"

// typer records the keys the Host presses in the TUI through the session holder.
type typer struct {
	mu         sync.Mutex
	enters     int
	interrupts int
}

func (t *typer) Press(key string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch key {
	case "\r":
		t.enters++
	case "\x1b":
		t.interrupts++
	}
	return nil
}

func (t *typer) count() (enters, interrupts int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.enters, t.interrupts
}

func newHost(t *testing.T) (*Host, *typer) {
	t.Helper()
	ty := &typer{}
	h := New(Config{Session: testSession, Keys: ty, PromptWait: 2 * time.Second, Now: func() time.Time { return time.Date(2026, 11, 28, 5, 1, 0, 0, time.UTC) }})
	return h, ty
}

// actions is every action the Host published, with its envelope, as it was sent.
func actions(h *Host) []envelope {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]envelope, len(h.log))
	for i, sent := range h.log {
		_ = json.Unmarshal(sent.params, &out[i])
	}
	return out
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

func TestTheChatSurvivesARestartFromItsStateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	first := New(Config{Session: testSession, StatePath: path, PromptWait: time.Second})
	first.Events("b1", 0, []Event{
		{Kind: "ready", Provider: "claude-code", Session: testSession},
		{Kind: "prompt", Text: "run the tests", Origin: "composer"},
		{Kind: "turnStart", TurnID: "cc-1", Text: "run the tests"},
		{Kind: "text", TurnID: "cc-1", Step: 0, Block: 0, Text: "They pass."},
		{Kind: "turnEnd", TurnID: "cc-1", Reason: "complete", DurationMs: 1200},
	})
	again := New(Config{Session: testSession, StatePath: path})
	h := again
	h.mu.Lock()
	snap := h.snapshotLocked(h.main.Chat)["state"].(map[string]any)
	h.mu.Unlock()
	turns, _ := snap["turns"].([]any)
	if len(turns) != 1 || turns[0].(map[string]any)["message"].(map[string]any)["text"] != "run the tests" {
		t.Fatalf("restored state = %v", snap)
	}
	if snap["title"] != "run the tests" {
		t.Errorf("restored title = %v", snap["title"])
	}
	summary := h.summaryLocked()
	if summary["provider"] != "claude-code" || summary["title"] != "run the tests" {
		t.Errorf("summary = %v", summary)
	}
}

func TestAReadyEventNamesTheProviderAndATitleEventRenamesTheSession(t *testing.T) {
	h, _ := newHost(t)
	h.Events("b1", 0, []Event{{Kind: "ready", Provider: "claude-code", Session: testSession}, {Kind: "title", Title: "Fix the parser"}})
	summary := h.summaryLocked()
	if summary["provider"] != "claude-code" || summary["title"] != "Fix the parser" {
		t.Errorf("summary = %v", summary)
	}
	if got := h.snapshotLocked(h.main.Session)["state"].(map[string]any)["provider"]; got != "claude-code" {
		t.Errorf("provider = %v", got)
	}
}

func TestAnEventKindTheHelperDoesNotKnowChangesNothing(t *testing.T) {
	h, _ := newHost(t)
	before := len(actions(h))
	h.Events("b1", 0, []Event{{Kind: "something-else", Text: "x"}})
	if got := len(actions(h)); got != before {
		t.Errorf("an unknown event made %d actions", got-before)
	}
}

func TestTheTitleFallsBackToTheFirstPrompt(t *testing.T) {
	h, _ := newHost(t)
	h.Events("b1", 0, []Event{
		{Kind: "prompt", Text: "first prompt", Origin: "composer"},
		{Kind: "turnStart", TurnID: "cc-1", Text: "first prompt"},
	})
	if got := strings.TrimSpace(h.title); got != "first prompt" {
		t.Errorf("title = %q", got)
	}
}

func TestStateFromAnotherMainSessionIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(path, []byte(`{"session":"other","title":"old","turns":[{"id":"t"}]}`), 0o600)
	h := New(Config{Session: testSession, StatePath: path})
	h.mu.Lock()
	n, title := len(h.turns), h.title
	h.mu.Unlock()
	if n != 0 || title != "" {
		t.Errorf("state from another session was loaded: turns=%d title=%q", n, title)
	}
}
