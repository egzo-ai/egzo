// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func TestTheInboxHoldsWhatAgentsAskAUserAndTheArchiveWhatIsResolved(t *testing.T) {
	r := newRig(t)
	web, api := r.link("web", "coder"), r.link("api", "coder")
	alice, bob := r.login("alice"), r.login("bob")
	to := "user:" + alice.ID
	r.store.SetRole(ctx, r.id("web"), alice.ID, rbac.User)
	r.store.SetRole(ctx, r.id("api"), alice.ID, rbac.User)
	web.SetAgent(agent("coder-1", to))
	api.SetAgent(agent("coder-2", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: "agent:" + fake.IDOf("coder-1"), Kind: "request", Subject: "Fix the login", Text: "fix it", ID: "m1"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: to, Kind: "question", Subject: "Re: Fix the login", Text: "which branch?",
		Re: "m1", Choices: []string{"main", "dev"}, ID: "m2"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: to, Kind: "update", Text: "on it", Re: "m1", ID: "m3"})
	api.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Actor: "agent:" + fake.IDOf("coder-2"), To: to, Kind: "request", Subject: "Deploy?", Text: "may I deploy?", ID: "m4"})
	eventually(t, "the asks and update in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 3 })

	open, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != 3 {
		t.Fatalf("open = %+v %v", open, err)
	}
	byID := map[string]InboxItem{}
	for _, item := range open {
		byID[item.ID] = item
	}
	if item := byID["m4"]; item.ProjectName != "api" || item.Agent != fake.IDOf("coder-2") || item.AgentName != "coder-2" || item.Kind != "request" {
		t.Errorf("the request = %+v", item)
	}
	if q := byID["m2"]; q.Re != "Fix the login" || len(q.Choices) != 2 || q.Kind != "question" || q.Resolved != nil {
		t.Errorf("the question = %+v", q)
	}
	if u := byID["m3"]; u.Kind != "update" || u.Re != "Fix the login" || u.Text != "on it" || u.Archived != nil {
		t.Errorf("the update on alice's request = %+v", u)
	}
	if n, _ := r.hub.InboxOpen(ctx, bob); n != 0 {
		t.Errorf("bob's inbox counts %d", n)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, r.id("web"), "m3"); err != nil {
		t.Fatalf("archiving the update: %v", err)
	}
	if n, _ := r.hub.InboxOpen(ctx, alice); n != 2 {
		t.Errorf("after archiving the update, open = %d, want 2", n)
	}

	// answers: a choice is its text with outcome done; what is not a choice, not hers, or resolved already is refused
	if err := r.hub.Answer(ctx, alice, r.id("web"), "m2", InboxAnswer{Choice: "staging"}); !errors.Is(err, ErrNotAChoice) {
		t.Errorf("a choice it did not offer: %v", err)
	}
	if err := r.hub.Answer(ctx, bob, r.id("web"), "m2", InboxAnswer{Text: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob answering alice's: %v", err)
	}
	if err := r.hub.Answer(ctx, alice, r.id("web"), "m3", InboxAnswer{Text: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an update: %v", err)
	}
	if err := r.hub.Answer(ctx, alice, r.id("web"), "m2", InboxAnswer{Choice: "dev"}); err != nil {
		t.Fatal(err)
	}
	if calls := web.Calls(); calls[len(calls)-1] != "resolve m2 "+to+" dev " {
		t.Errorf("the project got %q", calls[len(calls)-1])
	}
	if err := r.hub.Answer(ctx, alice, r.id("api"), "m4", InboxAnswer{Text: "Dismissed"}); err != nil {
		t.Fatal(err)
	}
	if calls := api.Calls(); calls[len(calls)-1] != "resolve m4 "+to+" Dismissed " {
		t.Errorf("the project got %q", calls[len(calls)-1])
	}
	entries, _ := r.store.AuditOf(ctx, r.id("web"), 50)
	if len(entries) == 0 || entries[0].Action != "agent.answer" || entries[0].Detail != "via web, answers m2" || !entries[0].Allowed {
		t.Errorf("audit = %+v", entries[:1])
	}

	// the project says what was resolved: by alice's answer, and by the agent closing its own
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: "agent:" + fake.IDOf("coder-1"), Kind: "resolution", Text: "dev", Re: "m2", Outcome: "done", ID: "m5"})
	web.PushEvent(links.Event{Type: "resolved", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, ID: "m2", Outcome: "done"})
	api.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Actor: "agent:" + fake.IDOf("coder-2"), To: to, Kind: "resolution", Text: "answered in the chat", Re: "m4", Outcome: "done", ID: "m6"})
	api.PushEvent(links.Event{Type: "resolved", AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Actor: "agent:" + fake.IDOf("coder-2"), ID: "m4", Outcome: "done"})
	eventually(t, "the inbox empty", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 0 })
	archived, err := r.hub.Inbox(ctx, alice, true)
	if err != nil || len(archived) != 3 {
		t.Fatalf("archive = %+v %v", archived, err)
	}
	byID = map[string]InboxItem{archived[0].ID: archived[0], archived[1].ID: archived[1], archived[2].ID: archived[2]}
	if a := byID["m2"]; a.Resolved == nil || a.Answer != "dev" || a.AnsweredBy != to || a.Outcome != "done" {
		t.Errorf("answered by alice = %+v", a)
	}
	if a := byID["m4"]; a.Answer != "answered in the chat" || a.AnsweredBy != "agent:"+fake.IDOf("coder-2") {
		t.Errorf("closed by its agent = %+v", a)
	}
	if a := byID["m3"]; a.Kind != "update" || a.Archived == nil || a.Resolved != nil {
		t.Errorf("archived update = %+v", a)
	}
	if err := r.hub.Answer(ctx, alice, r.id("web"), "m2", InboxAnswer{Text: "x"}); !errors.Is(err, ErrResolved) {
		t.Errorf("answering what is resolved: %v", err)
	}

	// a project she no longer sees is not in her inbox
	api.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Actor: "agent:" + fake.IDOf("coder-2"), To: to, Kind: "question", Text: "and now?", ID: "m7"})
	eventually(t, "the new question", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	r.store.SetRole(ctx, r.id("api"), alice.ID, rbac.None)
	if n, _ := r.hub.InboxOpen(ctx, alice); n != 0 {
		t.Errorf("a project she does not see counts %d", n)
	}
}

func TestAnAgentReplyOnAUsersRequestEntersTheInboxAndCanBeArchived(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice, bob := r.login("alice"), r.login("bob")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: agentAddr, Kind: "request", Subject: "Fix the login", Text: "fix it", ID: "m1"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "update", Subject: "Re: Fix the login", Text: "halfway", Re: "m1", ID: "m2"})
	eventually(t, "the update in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	open, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != 1 || open[0].ID != "m2" || open[0].Kind != "update" || open[0].Re != "Fix the login" || open[0].Text != "halfway" || open[0].AgentName != "coder-1" || open[0].Archived != nil {
		t.Fatalf("the update = %+v %v", open, err)
	}

	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "resolution", Subject: "Re: Fix the login", Text: "fixed", Re: "m1", Outcome: "done", ID: "m3"})
	web.PushEvent(links.Event{Type: "resolved", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, ID: "m1", Outcome: "done"})
	eventually(t, "the reply to replace the update in alice's inbox", func() bool {
		open, _ := r.hub.Inbox(ctx, alice, false)
		archived, _ := r.hub.Inbox(ctx, alice, true)
		return len(open) == 1 && open[0].ID == "m3" && len(archived) == 1 && archived[0].ID == "m2"
	})
	open, err = r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %+v %v", open, err)
	}
	if reply := open[0]; reply.Kind != "reply" || reply.Re != "Fix the login" || reply.Text != "fixed" || reply.Outcome != "done" || reply.Archived != nil || reply.Resolved != nil {
		t.Errorf("the reply = %+v", reply)
	}
	archived, err := r.hub.Inbox(ctx, alice, true)
	if err != nil || len(archived) != 1 || archived[0].ID != "m2" || archived[0].Archived == nil || archived[0].Kind != "update" {
		t.Errorf("archive = %+v %v", archived, err)
	}
	if n, _ := r.hub.InboxOpen(ctx, bob); n != 0 {
		t.Errorf("bob sees another user's reply: %d", n)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, bob, id, "m3"); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob archiving alice's reply: %v", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("archiving the original request: %v", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m3"); err != nil {
		t.Fatalf("archiving the reply: %v", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m3"); err != nil {
		t.Errorf("archiving it again: %v", err)
	}
	if open, _ := r.hub.Inbox(ctx, alice, false); len(open) != 0 {
		t.Errorf("after archiving the reply: %+v", open)
	}
	archived, err = r.hub.Inbox(ctx, alice, true)
	if err != nil || len(archived) != 2 || archived[0].ID != "m3" || archived[0].Kind != "reply" || archived[1].ID != "m2" {
		t.Errorf("archive = %+v %v", archived, err)
	}
	if n, _ := r.hub.InboxOpen(ctx, alice); n != 0 {
		t.Errorf("open count after archiving the reply = %d, want 0", n)
	}
}

func TestRepliesDoNotCutAnUnansweredQuestionOutOfTheOpenInbox(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "question", Subject: "Which branch?", Text: "which branch?", ID: "q1"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: agentAddr, Kind: "request", Subject: "Fix it", Text: "fix it", ID: "m0"})
	for i := 0; i < inboxLimit+5; i++ {
		web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "resolution",
			Subject: "Re: Fix it", Text: "done", Re: "m0", Outcome: "done", ID: fmt.Sprintf("r%03d", i)})
	}
	eventually(t, "the question and replies in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == inboxLimit+6 })
	open, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != inboxLimit {
		t.Fatalf("open = %d items, %v; want %d", len(open), err, inboxLimit)
	}
	found := false
	for _, item := range open {
		if item.ID == "q1" && item.Kind == "question" {
			found = true
		}
	}
	if !found {
		t.Errorf("the unanswered question was cut from the open inbox")
	}
}

func TestARemovedAgentsFailureReplyReachesTheUsersInbox(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, To: "agent:" + fake.IDOf("coder-1"), Kind: "request", Subject: "Fix the login", Text: "fix it", ID: "m1"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "operator", To: to, Kind: "resolution", Subject: "Re: Fix the login", Text: "agent coder-1 was removed before it could answer", Re: "m1", Outcome: "failed", ID: "m2"})
	web.PushEvent(links.Event{Type: "resolved", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "operator", ID: "m1", Outcome: "failed"})
	eventually(t, "the failure reply in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	open, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %+v %v", open, err)
	}
	if reply := open[0]; reply.ID != "m2" || reply.Kind != "reply" || reply.Outcome != "failed" || reply.Agent != fake.IDOf("coder-1") || reply.AgentName != "coder-1" {
		t.Errorf("the failure reply = %+v", reply)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m2"); err != nil {
		t.Errorf("archiving the failure reply: %v", err)
	}
}

func TestAnAgentBlockedInItsChatWaitsInItsPrincipalsInboxAndOnTheGraphUntilItIsUnblocked(t *testing.T) {
	r := newRig(t)
	web, api := r.link("web", "coder"), r.link("api", "coder")
	alice, bob := r.login("alice"), r.login("bob")
	r.store.SetRole(ctx, r.id("web"), alice.ID, rbac.User)
	r.store.SetRole(ctx, r.id("web"), bob.ID, rbac.User)
	po := agent("po-1", "agent:"+fake.IDOf("lead-1")) // spawned by an agent working for alice: it is alice it needs
	po.Principal, po.Activity, po.Status = rbac.Actor(alice.ID), "blocked", "asking which branch"
	web.SetAgent(po)
	web.SetAgent(agent("coder-1", rbac.Actor(alice.ID)))
	other := agent("coder-2", rbac.Actor(alice.ID))
	other.Activity = "blocked"
	api.SetAgent(other) // a project alice does not see
	op := r.operator()
	eventually(t, "coder-2 to be blocked", func() bool { got, _ := r.agentOf(op, r.id("api"), "coder-2"); return got.Activity == "blocked" })
	eventually(t, "po-1 in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })

	open, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %+v %v", open, err)
	}
	if w := open[0]; w.Kind != "chat" || w.Agent != fake.IDOf("po-1") || w.AgentName != "po-1" || w.ProjectName != "web" || w.Status != po.Status || w.Activity != "blocked" || w.Time.IsZero() {
		t.Errorf("the card = %+v", w)
	}
	if archive, _ := r.hub.Inbox(ctx, alice, true); len(archive) != 0 {
		t.Errorf("it has no archive entry: %+v", archive)
	}
	if n, _ := r.hub.InboxOpen(ctx, bob); n != 0 {
		t.Errorf("it does not work for bob: %d", n)
	}
	graph := func(u store.User) map[string]GraphAgent {
		g, err := r.hub.Graph(ctx, u, r.id("web"))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]GraphAgent{}
		for _, a := range g.Agents {
			out[a.Name] = a
		}
		return out
	}
	if g := graph(alice); g["po-1"].WaitingOnYou != 1 || !g["po-1"].WaitsInChat || g["coder-1"].WaitingOnYou != 0 || g["coder-1"].WaitsInChat {
		t.Errorf("alice's graph: %+v", g)
	}
	if g := graph(bob); g["po-1"].WaitingOnYou != 0 || g["po-1"].WaitsInChat {
		t.Errorf("bob's graph: %+v", g)
	}

	po.Activity = "working"
	web.SetAgent(po)
	eventually(t, "it to leave the inbox once unblocked", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 0 })
	if g := graph(alice); g["po-1"].WaitingOnYou != 0 || g["po-1"].WaitsInChat {
		t.Errorf("alice's graph once unblocked: %+v", g)
	}
}

func TestArchiveClearsARequestFromARemovedAgentWithoutNotifyingIt(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice, bob := r.login("alice"), r.login("bob")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "request", Subject: "Fix the login", Text: "fix it", ID: "m1"})
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "question", Subject: "Which branch?", Text: "which branch?", Re: "m1", ID: "m2"})
	eventually(t, "the requests in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 2 })
	// The agent is gone from the project, as when it was removed and the resolution never reached the hub.
	web.RemoveAgent("coder-1")
	eventually(t, "the agent to be gone", func() bool { return len(web.Agents()) == 0 })
	if err := r.hub.Answer(ctx, alice, id, "m1", InboxAnswer{Text: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("answering a removed agent's request: %v, want ErrNotFound", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, bob, id, "m1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob archiving alice's request: %v", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m1"); err != nil {
		t.Fatalf("archiving the removed agent's request: %v", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m1"); err != nil {
		t.Errorf("archiving it again: %v", err)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m2"); err != nil {
		t.Fatalf("archiving the removed agent's question: %v", err)
	}
	if n, _ := r.hub.InboxOpen(ctx, alice); n != 0 {
		t.Errorf("the archive left %d open", n)
	}
	if open, err := r.hub.Inbox(ctx, alice, false); err != nil || len(open) != 0 {
		t.Errorf("open inbox = %+v, %v", open, err)
	}
	archived, err := r.hub.Inbox(ctx, alice, true)
	if err != nil || len(archived) != 2 {
		t.Fatalf("archive = %+v, %v", archived, err)
	}
	for _, item := range archived {
		if item.Archived == nil || item.Resolved != nil || item.Kind != "request" && item.Kind != "question" {
			t.Errorf("archived item = %+v", item)
		}
	}
	eventually(t, "both archive calls and no resolve", func() bool {
		calls := web.Calls()
		found1, found2, foundResolve := false, false, false
		for _, call := range calls {
			switch call {
			case "archive m1 " + to:
				found1 = true
			case "archive m2 " + to:
				found2 = true
			}
			if len(call) >= len("resolve ") && call[:len("resolve ")] == "resolve " {
				foundResolve = true
			}
		}
		return found1 && found2 && !foundResolve
	})
	eventually(t, "both archives synced", func() bool {
		pending, _ := r.store.PendingArchives(ctx, id, 10)
		return len(pending) == 0
	})
	chat, err := r.hub.AgentMessages(ctx, alice, id, fake.IDOf("coder-1"), time.Now().Add(time.Minute), 10)
	if err != nil {
		t.Errorf("agent messages: %v", err)
	}
	archivedInActivity := false
	for _, m := range chat {
		if m.ID == "m1" && m.Archived {
			archivedInActivity = true
		}
	}
	if !archivedInActivity {
		t.Errorf("the agent's messages do not show m1 archived: %+v", chat)
	}
	entries, _ := r.store.AuditOf(ctx, id, 50)
	if len(entries) == 0 || entries[0].Action != "inbox.archive" || entries[0].AgentID != fake.IDOf("coder-1") {
		t.Errorf("audit = %+v", entries[:1])
	}
}

func TestArchiveStillClearsTheInboxWhenTheLinkDoesNotHaveMessages(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeatures(without(hublink.Features, hublink.FeatureMessages))
	web := r.adopt(f)
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "request", Subject: "Fix it", Text: "fix it", ID: "m1"})
	eventually(t, "the request in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m1"); err != nil {
		t.Fatalf("archiving with an old link: %v", err)
	}
	if n, _ := r.hub.InboxOpen(ctx, alice); n != 0 {
		t.Errorf("the archive left %d open", n)
	}
	for _, call := range web.Calls() {
		if len(call) >= len("archive ") && call[:len("archive ")] == "archive " {
			t.Errorf("an old link was asked to archive: %v", web.Calls())
		}
	}
	pending, err := r.store.PendingArchives(ctx, id, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != "m1" {
		t.Fatalf("pending archives = %+v, %v; want m1 waiting for a capable link", pending, err)
	}
	// Upgrading the link and reconnecting sends the archive it could not receive before.
	f.SetFeatures(nil)
	f.Drop()
	eventually(t, "the old connection to end", func() bool { return r.hub.connected(id) == nil })
	r.connect(web)
	eventually(t, "the archive to reach the upgraded link", func() bool {
		for _, call := range web.Calls() {
			if call == "archive m1 "+to {
				return true
			}
		}
		return false
	})
	eventually(t, "the pending archive to clear", func() bool {
		pending, _ := r.store.PendingArchives(ctx, id, 10)
		return len(pending) == 0
	})
}

func TestAnArchiveWhileTheProjectIsOfflineSyncsWhenTheLinkReconnects(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "request", Subject: "Fix it", Text: "fix it", ID: "m1"})
	eventually(t, "the request in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	web.Drop()
	eventually(t, "the project to be offline", func() bool { return r.hub.connected(id) == nil })
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m1"); err != nil {
		t.Fatalf("archiving offline: %v", err)
	}
	if n, _ := r.hub.InboxOpen(ctx, alice); n != 0 {
		t.Errorf("the archive left %d open", n)
	}
	pending, err := r.store.PendingArchives(ctx, id, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != "m1" {
		t.Fatalf("pending archives = %+v, %v", pending, err)
	}
	r.connect(web)
	eventually(t, "the offline archive to sync on reconnect", func() bool {
		for _, call := range web.Calls() {
			if call == "archive m1 "+to {
				return true
			}
		}
		return false
	})
	eventually(t, "the pending archive to clear", func() bool {
		pending, _ := r.store.PendingArchives(ctx, id, 10)
		return len(pending) == 0
	})
}

func TestTurningMessagesOffStopsArchiveSyncToo(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeaturesOff([]string{hublink.FeatureMessages})
	web := r.adopt(f)
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "request", Subject: "Fix it", Text: "fix it", ID: "m1"})
	eventually(t, "the request in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	if c := r.hub.connected(id); c == nil || c.uses(hublink.FeatureMessages) {
		t.Fatalf("turning messages off left messages in use: %+v", c)
	}
	if err := r.hub.ArchiveInboxMessage(ctx, alice, id, "m1"); err != nil {
		t.Fatalf("archiving with messages off: %v", err)
	}
	for _, call := range web.Calls() {
		if len(call) >= len("archive ") && call[:len("archive ")] == "archive " {
			t.Errorf("a project with messages off was asked to archive: %v", web.Calls())
		}
	}
	pending, _ := r.store.PendingArchives(ctx, id, 10)
	if len(pending) != 1 {
		t.Errorf("pending archives = %+v, want one waiting", pending)
	}
}

func TestAnArchivedEventFromTheProjectClearsTheInboxToo(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "question", Subject: "Which branch?", Text: "which branch?", ID: "m1"})
	eventually(t, "the question in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 1 })
	web.PushEvent(links.Event{Type: "archived", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: to, ID: "m1"})
	eventually(t, "the question to leave alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 0 })
	archived, err := r.hub.Inbox(ctx, alice, true)
	if err != nil || len(archived) != 1 || archived[0].ID != "m1" || archived[0].Archived == nil || archived[0].Resolved != nil {
		t.Errorf("archive = %+v, %v", archived, err)
	}
}

func TestARefusedArchiveDoesNotBlockALaterQueuedArchive(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	alice := r.login("alice")
	id := r.id("web")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	to := rbac.Actor(alice.ID)
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.SetAgent(agent("coder-1", to))
	for _, code := range []string{"gone", "ok"} {
		web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: to, Kind: "request", Subject: "Fix " + code, Text: "fix " + code, ID: code})
	}
	eventually(t, "both requests in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 2 })
	web.Drop()
	eventually(t, "the project to be offline", func() bool { return r.hub.connected(id) == nil })
	for _, code := range []string{"gone", "ok"} {
		if err := r.hub.ArchiveInboxMessage(ctx, alice, id, code); err != nil {
			t.Fatalf("archiving %s offline: %v", code, err)
		}
	}
	pending, err := r.store.PendingArchives(ctx, id, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending archives = %+v, %v", pending, err)
	}
	web.FailArchive("gone", errors.New("the control sidecar refused it"))
	r.connect(web)
	eventually(t, "the archive behind the refused one to sync", func() bool {
		for _, call := range web.Calls() {
			if call == "archive ok "+to {
				return true
			}
		}
		return false
	})
	eventually(t, "the refused archive to stay queued", func() bool {
		pending, _ := r.store.PendingArchives(ctx, id, 10)
		return len(pending) == 1 && pending[0].ID == "gone"
	})
}
