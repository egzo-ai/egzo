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

var coder1 = healTarget{ID: "i-1", Name: "coder-1"}

var db = []stack.PortBinding{{Port: 5432, Protocol: "tcp", HostPort: 20002}}

// The relay of coder-1, as a reading of the relays sees it.
var (
	offTheNetwork = stack.RelayHealth{Unpublished: stack.Unpublished{"coder-1": db, "i-1": db},
		Present: map[string]bool{"coder-1": true, "i-1": true}, Healable: map[string]bool{"coder-1": true, "i-1": true}}
	publishingTooLittle = stack.RelayHealth{Unpublished: stack.Unpublished{"coder-1": db, "i-1": db},
		Present: map[string]bool{"coder-1": true, "i-1": true}, Healable: map[string]bool{}}
	publishing = stack.RelayHealth{Unpublished: stack.Unpublished{}, Present: map[string]bool{"coder-1": true, "i-1": true}, Healable: map[string]bool{}}
	gone       = stack.RelayHealth{Unpublished: stack.Unpublished{}, Present: map[string]bool{}, Healable: map[string]bool{}}
)

func statusOf(t *testing.T, raw string) StatusLine {
	t.Helper()
	line, ok, err := parseStatusLine([]byte(raw))
	if err != nil || !ok {
		t.Fatal(raw, err)
	}
	return line
}

const (
	claiming = `{"type":"status","v":1,"agents":[{"id":"i-1","name":"coder-1","exposed":[{"port":5432,"protocol":"tcp","where":"local","address":"box.lan:20002"}]}]}`
	closed   = `{"type":"status","v":1,"agents":[{"id":"i-1","name":"coder-1"}]}`
)

func TestARelayIsRepairedOnlyOnceTwoReadingsAFewSecondsApartShowItBroken(t *testing.T) {
	claim := claims(statusOf(t, claiming), offTheNetwork)
	h := newRelayHealer()
	t0 := time.Now()
	if due, _ := h.note(t0, claim, offTheNetwork); due != nil {
		t.Errorf("one reading repairs nothing: %v", due)
	}
	if due, _ := h.note(t0.Add(3*time.Second), claim, offTheNetwork); due != nil {
		t.Errorf("a second reading 3 s later repairs nothing: %v", due)
	}
	if due, _ := h.note(t0.Add(6*time.Second), claim, offTheNetwork); !reflect.DeepEqual(due, []healTarget{coder1}) {
		t.Errorf("a reading 6 s after the first that showed it broken repairs it: %v", due)
	}
	if due, _ := h.note(t0.Add(7*time.Second), claim, offTheNetwork); due != nil {
		t.Errorf("one repair at a time: %v", due)
	}
}

func TestALineThatNoLongerClaimsThePortStartsTheConfirmationOver(t *testing.T) {
	claim := claims(statusOf(t, claiming), offTheNetwork)
	if unclaimed := claims(statusOf(t, closed), offTheNetwork); unclaimed != nil {
		t.Fatalf("an agent that closed its port claims nothing: %v", unclaimed)
	}
	h := newRelayHealer()
	t0 := time.Now()
	h.note(t0, claim, offTheNetwork)
	h.note(t0.Add(3*time.Second), nil, offTheNetwork) // the agent closed its port
	if due, _ := h.note(t0.Add(60*time.Second), claim, offTheNetwork); due != nil {
		t.Errorf("opened again a minute later: the first reading of the new claim repairs nothing: %v", due)
	}
}

func TestARelayIsSaidToHealOnlyWhenItPublishesAgain(t *testing.T) {
	claim := claims(statusOf(t, claiming), offTheNetwork)
	h := newRelayHealer()
	t0 := time.Now()
	h.note(t0, claim, offTheNetwork)
	due, _ := h.note(t0.Add(5*time.Second), claim, offTheNetwork)
	h.done(t0.Add(5*time.Second), due, []stack.RelayRepaired{{Instance: "coder-1", Err: errors.New("cannot assign requested address")}}, nil)
	if _, healed := h.note(t0.Add(8*time.Second), nil, offTheNetwork); healed != nil {
		t.Errorf("the agent closed its port, the relay is still off the network: not healed, %v", healed)
	}
	if h.tries[coder1.key()].count != 1 || !h.tries[coder1.key()].warned {
		t.Errorf("what was tried stays: %+v", h.tries)
	}
	if _, healed := h.note(t0.Add(9*time.Second), nil, publishing); !reflect.DeepEqual(healed, []string{"coder-1"}) {
		t.Errorf("the relay publishes again, claimed or not: %v", healed)
	}
	if _, healed := h.note(t0.Add(10*time.Second), nil, publishing); healed != nil {
		t.Errorf("once: %v", healed)
	}

	removed := newRelayHealer()
	removed.note(t0, claim, offTheNetwork)
	due, _ = removed.note(t0.Add(5*time.Second), claim, offTheNetwork)
	removed.done(t0.Add(5*time.Second), due, nil, nil)
	if _, healed := removed.note(t0.Add(8*time.Second), nil, gone); healed != nil || len(removed.tries) != 0 {
		t.Errorf("a removed instance is forgotten, not healed: %v %v", healed, removed.tries)
	}
}

func TestANameTakenAgainIsAnotherInstance(t *testing.T) {
	h := newRelayHealer()
	t0 := time.Now()
	h.note(t0, []healTarget{coder1}, offTheNetwork)
	due, _ := h.note(t0.Add(5*time.Second), []healTarget{coder1}, offTheNetwork)
	h.done(t0.Add(5*time.Second), due, nil, nil)
	again := healTarget{ID: "i-2", Name: "coder-1"}
	h.note(t0.Add(6*time.Second), []healTarget{again}, offTheNetwork)
	// i-1 is gone; the new coder-1 (i-2) has a relay off the network
	newOne := stack.RelayHealth{Unpublished: stack.Unpublished{"coder-1": db, "i-2": db},
		Present: map[string]bool{"coder-1": true, "i-2": true}, Healable: map[string]bool{"coder-1": true, "i-2": true}}
	if due, _ := h.note(t0.Add(11*time.Second), []healTarget{again}, newOne); !reflect.DeepEqual(due, []healTarget{again}) {
		t.Errorf("the new coder-1 owes nothing to the old one's backoff: %v", due)
	}
	if _, ok := h.tries[coder1.key()]; ok {
		t.Errorf("the old coder-1 is forgotten: %v", h.tries)
	}
}

func TestTheHealerSaysWhenItHasSomethingToFollow(t *testing.T) {
	h := newRelayHealer()
	if h.pending() {
		t.Error("a new healer follows nothing")
	}
	t0 := time.Now()
	h.note(t0, []healTarget{coder1}, offTheNetwork)
	if !h.pending() {
		t.Error("a claim to confirm")
	}
	due, _ := h.note(t0.Add(5*time.Second), []healTarget{coder1}, offTheNetwork)
	h.done(t0.Add(5*time.Second), due, nil, nil)
	h.note(t0.Add(6*time.Second), nil, offTheNetwork)
	if !h.pending() {
		t.Error("a relay tried that does not publish yet, claimed or not")
	}
	h.note(t0.Add(7*time.Second), nil, publishing)
	if h.pending() {
		t.Error("nothing once it publishes")
	}
}

func TestARelayThatPublishesTooLittleOnTheNetworkIsLeftToProjectUp(t *testing.T) {
	if got := claims(statusOf(t, claiming), publishingTooLittle); got != nil {
		t.Errorf("the link never disconnects a running relay: no claim, %v", got)
	}
	if got := claims(statusOf(t, claiming), publishing); got != nil {
		t.Errorf("a relay that publishes: no claim, %v", got)
	}
	if got := claims(statusOf(t, claiming), offTheNetwork); !reflect.DeepEqual(got, []healTarget{coder1}) {
		t.Errorf("off the network: %v", got)
	}
}

func TestARelayThatCannotBeRepairedIsTriedLessAndLessOftenAndWarnedOfOnce(t *testing.T) {
	if got := []time.Duration{healBackoff(1), healBackoff(2), healBackoff(3), healBackoff(4), healBackoff(5), healBackoff(9)}; !reflect.DeepEqual(got,
		[]time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second, 270 * time.Second, 5 * time.Minute, 5 * time.Minute}) {
		t.Errorf("backoff = %v", got)
	}
	h := newRelayHealer()
	now := time.Now()
	h.note(now, []healTarget{coder1}, offTheNetwork)
	refused := []stack.RelayRepaired{{Instance: "coder-1", Err: errors.New("cannot assign requested address")}}
	var warned [][]healTarget
	tries := 0
	for range 600 { // ten minutes, a reading every second
		now = now.Add(time.Second)
		if due, _ := h.note(now, []healTarget{coder1}, offTheNetwork); due != nil {
			tries++
			warned = append(warned, h.done(now, due, refused, nil))
		}
	}
	// at 5, 15, 45, 135, 405 s after the first reading; the next is at 705 s
	if tries != 5 {
		t.Errorf("tries in ten minutes = %d, want 5", tries)
	}
	if !reflect.DeepEqual(warned[0], []healTarget{coder1}) || warned[1] != nil || warned[4] != nil {
		t.Errorf("warned = %v, want the first failure only", warned)
	}
}

func TestARepairSkippedForTheProjectsLockIsNoTry(t *testing.T) {
	h := newRelayHealer()
	t0 := time.Now()
	h.note(t0, []healTarget{coder1}, offTheNetwork)
	due, _ := h.note(t0.Add(5*time.Second), []healTarget{coder1}, offTheNetwork)
	if warn := h.done(t0.Add(5*time.Second), due, nil, &stack.LockedError{Project: "p"}); warn != nil {
		t.Errorf("a held lock is no failure: %v", warn)
	}
	if due, _ := h.note(t0.Add(6*time.Second), []healTarget{coder1}, offTheNetwork); !reflect.DeepEqual(due, []healTarget{coder1}) {
		t.Errorf("the next reading tries again: %v", due)
	}
}

func TestOnlyAnAgentThatOpenedALocalPortItsRelayDoesNotPublishClaims(t *testing.T) {
	line := statusOf(t, `{"type":"status","v":1,"agents":[`+
		`{"id":"i-1","name":"coder-1","exposed":[{"port":5432,"protocol":"tcp","where":"local","address":"box.lan:20002"}]},`+
		`{"id":"i-2","name":"coder-2","exposed":[{"port":3000,"protocol":"http","where":"hub","id":"abc"}]},`+
		`{"id":"i-3","name":"coder-3","exposed":[{"port":8080,"protocol":"http","where":"local","address":"http://box.lan:20003/"}]}]}`)
	all := map[string]bool{"coder-1": true, "i-2": true, "coder-3": true}
	health := stack.RelayHealth{Unpublished: stack.Unpublished{"coder-1": db, "i-2": {{Port: 3000, Protocol: "tcp"}}, "coder-3": db},
		Present: all, Healable: all}
	if got := claims(line, health); !reflect.DeepEqual(got, []healTarget{coder1}) {
		t.Errorf("claims = %v", got)
	}
}
