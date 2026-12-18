// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"errors"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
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
	eventually(t, "both questions in alice's inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 2 })

	open, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(open) != 2 || open[0].ID != "m4" || open[0].ProjectName != "api" || open[0].Agent != fake.IDOf("coder-2") || open[0].AgentName != "coder-2" {
		t.Fatalf("open = %+v %v", open, err)
	}
	if q := open[1]; q.ID != "m2" || q.Re != "Fix the login" || len(q.Choices) != 2 || q.Kind != "question" || q.Resolved != nil {
		t.Errorf("the question = %+v", q)
	}
	if n, _ := r.hub.InboxOpen(ctx, bob); n != 0 {
		t.Errorf("bob's inbox counts %d", n)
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
	if err != nil || len(archived) != 2 {
		t.Fatalf("archive = %+v %v", archived, err)
	}
	byID := map[string]InboxItem{archived[0].ID: archived[0], archived[1].ID: archived[1]}
	if a := byID["m2"]; a.Resolved == nil || a.Answer != "dev" || a.AnsweredBy != "alice" || a.Outcome != "done" {
		t.Errorf("answered by alice = %+v", a)
	}
	if a := byID["m4"]; a.Answer != "answered in the chat" || a.AnsweredBy != "coder-2" {
		t.Errorf("closed by its agent = %+v", a)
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
