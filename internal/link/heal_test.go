// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/stack"
)

func TestARelayIsRepairedOnlyOnceTwoReadingsAFewSecondsApartShowItBroken(t *testing.T) {
	h := newRelayHealer()
	t0 := time.Now()
	if due, _ := h.note(t0, []string{"coder-1"}); due != nil {
		t.Errorf("one reading repairs nothing: %v", due)
	}
	if due, _ := h.note(t0.Add(3*time.Second), []string{"coder-1"}); due != nil {
		t.Errorf("a second reading 3 s later repairs nothing: %v", due)
	}
	if due, _ := h.note(t0.Add(6*time.Second), []string{"coder-1"}); !reflect.DeepEqual(due, []string{"coder-1"}) {
		t.Errorf("a reading 6 s after the first that showed it broken repairs it: %v", due)
	}
	if due, _ := h.note(t0.Add(7*time.Second), []string{"coder-1"}); due != nil {
		t.Errorf("one repair at a time: %v", due)
	}

	fresh := newRelayHealer()
	fresh.note(t0, []string{"coder-1"})
	fresh.note(t0.Add(3*time.Second), nil) // it publishes again: a relay being made, say
	if due, _ := fresh.note(t0.Add(6*time.Second), []string{"coder-1"}); due != nil {
		t.Errorf("broken, fine, broken again starts over: %v", due)
	}
}

func TestARelayThatCannotBeRepairedIsTriedLessAndLessOftenAndWarnedOfOnce(t *testing.T) {
	if got := []time.Duration{healBackoff(1), healBackoff(2), healBackoff(3), healBackoff(4), healBackoff(5), healBackoff(9)}; !reflect.DeepEqual(got,
		[]time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second, 270 * time.Second, 5 * time.Minute, 5 * time.Minute}) {
		t.Errorf("backoff = %v", got)
	}
	h := newRelayHealer()
	now := time.Now()
	h.note(now, []string{"coder-1"})
	refused := []stack.RelayRepaired{{Instance: "coder-1", Err: errors.New("cannot assign requested address")}}
	var warned [][]string
	tries := 0
	for range 600 { // ten minutes, a reading every second
		now = now.Add(time.Second)
		if due, _ := h.note(now, []string{"coder-1"}); due != nil {
			tries++
			warned = append(warned, h.done(now, due, refused, nil))
		}
	}
	// at 5, 15, 45, 135, 405 s after the first reading; the next is at 705 s
	if tries != 5 {
		t.Errorf("tries in ten minutes = %d, want 5", tries)
	}
	if !reflect.DeepEqual(warned[0], []string{"coder-1"}) || warned[1] != nil || warned[4] != nil {
		t.Errorf("warned = %v, want the first failure only", warned)
	}
	if _, healed := h.note(now.Add(time.Second), nil); !reflect.DeepEqual(healed, []string{"coder-1"}) {
		t.Errorf("a relay that was tried and publishes again is said to: %v", healed)
	}
	if _, healed := h.note(now.Add(2*time.Second), nil); healed != nil {
		t.Errorf("once: %v", healed)
	}
}

func TestARepairSkippedForTheProjectsLockIsNoTry(t *testing.T) {
	h := newRelayHealer()
	t0 := time.Now()
	h.note(t0, []string{"coder-1"})
	due, _ := h.note(t0.Add(5*time.Second), []string{"coder-1"})
	if warn := h.done(t0.Add(5*time.Second), due, nil, &stack.LockedError{Project: "p"}); warn != nil {
		t.Errorf("a held lock is no failure: %v", warn)
	}
	if due, _ := h.note(t0.Add(6*time.Second), []string{"coder-1"}); !reflect.DeepEqual(due, []string{"coder-1"}) {
		t.Errorf("the next reading tries again: %v", due)
	}
}

func TestOnlyAnAgentThatOpenedALocalPortItsRelayDoesNotPublishIsBroken(t *testing.T) {
	line, _, _ := parseStatusLine([]byte(`{"type":"status","v":1,"agents":[` +
		`{"id":"i-1","name":"coder-1","exposed":[{"port":5432,"protocol":"tcp","where":"local","address":"box.lan:20002"}]},` +
		`{"id":"i-2","name":"coder-2","exposed":[{"port":3000,"protocol":"http","where":"hub","id":"abc"}]},` +
		`{"id":"i-3","name":"coder-3","exposed":[{"port":8080,"protocol":"http","where":"local","address":"http://box.lan:20003/"}]}]}`))
	down := stack.Unpublished{"coder-1": {{Port: 5432, Protocol: "tcp"}}, "i-2": {{Port: 3000, Protocol: "tcp"}}}
	if got := brokenOf(line, down); !reflect.DeepEqual(got, []string{"coder-1"}) {
		t.Errorf("broken = %v", got)
	}
}
