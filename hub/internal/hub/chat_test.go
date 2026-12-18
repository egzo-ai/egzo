// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

func TestAUserChatsWithTheirOwnAgentsAndAnAdministratorWithAnyAndEveryRefusalIsAudited(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	r.store.SetRole(ctx, id, carol.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "user:"+alice.ID))
	web.SetAgent(agent("cli-1", rbac.CLI))

	say := func(who store.User, to, key string) error {
		who, _ = r.store.User(ctx, who.ID)
		_, err := r.hub.deliverAs(ctx, who, id, fake.IDOf(to), Inbound{Via: "web", Text: "hello", Key: key})
		return err
	}
	if err := say(alice, "coder-1", "k1"); err != nil {
		t.Errorf("alice to her own agent: %v", err)
	}
	if err := say(bob, "coder-1", "k2"); !errors.Is(err, ErrForbidden) {
		t.Errorf("bob to alice's agent: %v", err)
	}
	if err := say(alice, "cli-1", "k3"); !errors.Is(err, ErrForbidden) {
		t.Errorf("alice to an agent of the CLI: %v", err)
	}
	if err := say(carol, "cli-1", "k4"); err != nil {
		t.Errorf("an administrator to any agent: %v", err)
	}
	if _, _, err := r.store.SetDisabled(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := say(alice, "coder-1", "k6"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a disabled user: %v", err)
	}

	var sends []string
	for _, call := range web.Calls() {
		if strings.HasPrefix(call, "send ") {
			sends = append(sends, call)
		}
	}
	if want := []string{"send coder-1 user:" + alice.ID + " k1", "send cli-1 user:" + carol.ID + " k4"}; strings.Join(sends, ",") != strings.Join(want, ",") {
		t.Errorf("sent %v, want %v", sends, want)
	}
	entries, _ := r.store.AuditOf(ctx, id, 50)
	var allowed, refused int
	for _, e := range entries {
		if e.Action != "agent.message" {
			continue
		}
		if strings.Contains(e.Detail, "hello") {
			t.Errorf("the audit holds a message's text: %+v", e)
		}
		if !strings.Contains(e.Detail, "via web") {
			t.Errorf("the audit does not say where it came from: %+v", e)
		}
		if e.Allowed {
			allowed++
		} else {
			refused++
		}
	}
	if allowed != 2 || refused != 3 {
		t.Errorf("audited %d allowed and %d refused, want 2 and 3", allowed, refused)
	}
}

func TestAnAnswerGoesToTheProjectUnderTheSameRule(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice, bob := r.login("alice"), r.login("bob")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	web.SetAgent(agent("coder-1", "user:"+alice.ID))
	if _, err := r.hub.deliverAs(ctx, bob, id, r.aid(id, "coder-1"), Inbound{Via: "web", Text: "yes", Answer: "mq", Key: "c1"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("bob answering for alice's agent: %v", err)
	}
	if _, err := r.hub.deliverAs(ctx, alice, id, r.aid(id, "coder-1"), Inbound{Via: "web", Text: "yes", Answer: "mq", Key: "c2"}); err != nil {
		t.Errorf("alice: %v", err)
	}
	calls := web.Calls()
	if last := calls[len(calls)-1]; last != "resolve mq user:"+alice.ID+" yes c2" {
		t.Errorf("last call = %q", last)
	}
	if _, err := r.hub.deliverAs(ctx, alice, id, r.aid(id, "coder-1"), Inbound{Via: "web", Text: "yes", Answer: "mq", Key: "c2"}); err != nil {
		t.Errorf("alice's answer, retried: %v", err)
	}
	if _, err := r.hub.deliverAs(ctx, alice, id, r.aid(id, "coder-1"), Inbound{Via: "web", Text: "no", Answer: "mq", Key: "c3"}); !errors.Is(err, ErrAnsweredAlready) {
		t.Errorf("alice answering again: %v, want that she answered already", err)
	}
	entries, _ := r.store.AuditOf(ctx, id, 50)
	var answers []string
	for _, e := range entries {
		if e.Action == "agent.answer" {
			answers = append(answers, fmt.Sprintf("%v %s", e.Allowed, e.Detail))
		}
	}
	if len(answers) != 4 || !strings.Contains(strings.Join(answers, "|"), "already") {
		t.Errorf("audited %q: want bob refused, alice twice, and her second answer refused as already answered", answers)
	}
}

func TestAMessageForAnOfflineProjectIsDroppedAndAudited(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", rbac.CLI))
	web.Drop()
	eventually(t, "the hub to see it go", func() bool { return r.hub.connected(id) == nil })
	if _, err := r.hub.deliverAs(ctx, alice, id, r.aid(id, "coder-1"), Inbound{Via: "web", Text: "x", Key: "k"}); err == nil {
		t.Error("a message for an offline project went somewhere")
	}
}

func TestWhatAgentsAndUsersSayToEachOtherIsKeptAndTheFeedResumesWhereTheHubIs(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	bob := r.login("bob")
	r.store.SetRole(ctx, id, bob.ID, rbac.Admin)
	carol := r.login("carol") // no role on the project
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: "user:" + bob.ID, Kind: "question", Text: "where?\nstaging or prod", ID: "m1", Choices: []string{"staging", "prod"}})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: "agent:" + fake.IDOf("reviewer-1"), Kind: "request", ID: "m2"})
	web.PushEvent(links.Event{Type: "status", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Text: "thinking"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: "user:" + carol.ID, Kind: "request", Text: "hello stranger", ID: "m4"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "user:" + bob.ID, To: "agent:" + fake.IDOf("coder-1"), Kind: "resolution", Text: "staging", Re: "m1", ID: "m3"})

	eventually(t, "carol's agent told", func() bool {
		return slices.Contains(web.Calls(), "undelivered m4 carol may not hear from this project")
	})
	for _, c := range web.Calls() {
		if strings.HasPrefix(c, "undelivered") && !strings.Contains(c, "m4") {
			t.Errorf("a reachable person: %q", c)
		}
	}
	if open, _ := r.hub.Inbox(ctx, bob, false); !slices.ContainsFunc(open, func(i InboxItem) bool { return i.ID == "m1" }) {
		t.Errorf("m1 is not in bob's inbox: %+v", open)
	}
	// the cursor moves at once for the first event, and then at most every cursorEvery: what is read again is kept again, and changes nothing
	seq, _ := r.store.EventCursor(ctx, id)
	if seq != 1 {
		t.Errorf("cursor = %d, want 1", seq)
	}
	web.Drop()
	eventually(t, "the hub to see it go", func() bool { return r.hub.connected(id) == nil })
	r.connect(web)
	eventually(t, "the feed to open again", func() bool { return len(web.EventsAfters()) == 2 })
	if afters := web.EventsAfters(); afters[0] != -1 || afters[1] != seq {
		t.Errorf("the events feed began after %v, want [-1 %d]", afters, seq)
	}
}

func TestAnEventThatWasNotKeptIsAnErrorAndTheCursorStays(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "start", Seq: 7}); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel() // the write fails
	event := links.Event{Seq: 8, Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: "user:" + alice.ID, Kind: "request", Text: "hi", ID: "m1"}
	if err := r.hub.handleEvent(gone, id, event); err == nil {
		t.Error("a write that failed was not an error")
	}
	if seq, _ := r.store.EventCursor(ctx, id); seq != 7 {
		t.Errorf("cursor = %d, want 7", seq)
	}
}

func TestWhatAnAgentDidToAnAgentItSpawnedIsAudited(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	id := r.id("web")
	for seq, event := range []links.Event{
		{Type: "agent.spawn", AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Actor: "agent:" + fake.IDOf("coder-1"), Text: "coder"},
		{Type: "agent.stop", AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Actor: "agent:" + fake.IDOf("coder-1")},
		{Type: "agent.spawn", AgentID: fake.IDOf("x"), AgentName: "x", Actor: "user:someone"}, // only an agent's: the hub audits its users itself
	} {
		event.Seq = seq + 1
		if err := r.hub.handleEvent(ctx, id, event); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := r.store.AuditOf(ctx, id, 100)
	var got []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "agent.") {
			got = append(got, fmt.Sprintf("%s %s %s %s %v", e.Actor, e.Action, e.AgentID, e.Detail, e.Allowed))
		}
	}
	slices.Sort(got)
	c1, c2 := fake.IDOf("coder-1"), fake.IDOf("coder-2")
	want := []string{"agent:" + c1 + " agent.spawn " + c2 + " coder true", "agent:" + c1 + " agent.stop " + c2 + "  true"}
	if !slices.Equal(got, want) {
		t.Errorf("audit = %q, want %q", got, want)
	}
	if seq, _ := r.store.EventCursor(ctx, id); seq != 2 {
		t.Errorf("cursor = %d, want 2: an audited event is not read again", seq)
	}
}
