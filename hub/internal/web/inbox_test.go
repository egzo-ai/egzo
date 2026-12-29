// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web_test

import (
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
)

func TestTheInboxListsWhatAgentsAskAndAnswersWithAChoice(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	me := "user:" + r.userID("admin")
	web.SetAgent(agent("coder-1", me))
	web.PushEvent(links.Event{Type: "message", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: me, Kind: "request", Subject: "Which branch",
		Text: "push to which branch?", Choices: []string{"main", "dev"}, ID: "m1"})
	r.waitFor("the session to count it", func() bool { _, s := b.get("/session"); return s["inboxOpen"] == float64(1) })

	_, out := b.get("/inbox")
	items := list(out, "items")
	if len(items) != 1 || items[0]["id"] != "m1" || items[0]["projectName"] != "web" || items[0]["agent"] != fake.IDOf("coder-1") || items[0]["agentName"] != "coder-1" || items[0]["subject"] != "Which branch" {
		t.Fatalf("inbox = %v", out)
	}
	if _, out := b.get("/inbox?archived=1"); len(list(out, "items")) != 0 {
		t.Errorf("archive = %v", out)
	}
	if code, out := b.post("/inbox/"+r.id("web")+"/m1", map[string]string{"choice": "staging"}); code != 400 {
		t.Errorf("not a choice = %d %v", code, out)
	}
	if code, out := b.post("/inbox/"+r.id("web")+"/m1", map[string]string{"choice": "dev"}); code != 200 {
		t.Fatalf("answer = %d %v", code, out)
	}
	if calls := web.Calls(); calls[len(calls)-1] != "resolve m1 "+me+" dev " {
		t.Errorf("the project got %q", calls[len(calls)-1])
	}
	if code, _ := b.post("/inbox/"+r.id("web")+"/nope", map[string]string{"text": "x"}); code != 404 {
		t.Errorf("no such message = %d", code)
	}
}

func TestTheInboxListsAgentRepliesAndUpdatesAndArchivesThem(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	me := "user:" + r.userID("admin")
	web.SetAgent(agent("coder-1", me))
	agentAddr := "agent:" + fake.IDOf("coder-1")
	web.PushEvent(links.Event{Type: "message", ID: "m1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: me, To: agentAddr, Kind: "request", Subject: "Fix it", Text: "fix it"})
	web.PushEvent(links.Event{Type: "message", ID: "m2", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: me, Kind: "update", Subject: "Re: Fix it", Text: "working", Re: "m1"})
	r.waitFor("the session to count the update", func() bool { _, s := b.get("/session"); return s["inboxOpen"] == float64(1) })
	_, out := b.get("/inbox")
	if items := list(out, "items"); len(items) != 1 || items[0]["id"] != "m2" || items[0]["kind"] != "update" {
		t.Fatalf("inbox with the update = %v", out)
	}
	web.PushEvent(links.Event{Type: "message", ID: "m3", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, To: me, Kind: "resolution", Subject: "Re: Fix it", Text: "fixed", Re: "m1", Outcome: "done"})
	web.PushEvent(links.Event{Type: "resolved", ID: "m1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: agentAddr, Outcome: "done"})
	r.waitFor("the update to be replaced by the reply", func() bool {
		_, open := b.get("/inbox")
		_, archived := b.get("/inbox?archived=1")
		return len(list(open, "items")) == 1 && list(open, "items")[0]["id"] == "m3" && len(list(archived, "items")) == 1 && list(archived, "items")[0]["id"] == "m2"
	})
	_, out = b.get("/inbox")
	items := list(out, "items")
	if len(items) != 1 || items[0]["kind"] != "reply" || items[0]["text"] != "fixed" || items[0]["re"] != "Fix it" {
		t.Fatalf("inbox = %v", out)
	}
	if code, out := b.post("/inbox/"+r.id("web")+"/m3/archive", json_{}); code != 200 {
		t.Fatalf("archive = %d %v", code, out)
	}
	if code, _ := b.post("/inbox/"+r.id("web")+"/m1/archive", json_{}); code != 404 {
		t.Errorf("archiving the request itself = %d", code)
	}
	if _, out := b.get("/inbox"); len(list(out, "items")) != 0 {
		t.Errorf("inbox after archiving = %v", out)
	}
	if _, out := b.get("/inbox?archived=1"); len(list(out, "items")) != 2 || list(out, "items")[0]["id"] != "m3" || list(out, "items")[0]["archived"] == nil {
		t.Errorf("archive = %v", out)
	}
	r.waitFor("the reply to leave the count", func() bool { _, s := b.get("/session"); return s["inboxOpen"] == float64(0) })
}

func TestTheInboxArchivesARequestWithoutNotifyingTheAgentEvenWhenItIsRemoved(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	me := "user:" + r.userID("admin")
	web.SetAgent(agent("coder-1", me))
	web.PushEvent(links.Event{Type: "message", ID: "m1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: me,
		Kind: "request", Subject: "Fix the login", Text: "fix it"})
	r.waitFor("the session to count it", func() bool { _, s := b.get("/session"); return s["inboxOpen"] == float64(1) })
	web.RemoveAgent("coder-1")
	if code, out := b.post("/inbox/"+r.id("web")+"/m1", map[string]string{"text": "x"}); code == 200 {
		t.Fatalf("a removed agent's request was answered: %d %v", code, out)
	}
	if code, out := b.post("/inbox/"+r.id("web")+"/m1/archive", json_{}); code != 200 {
		t.Fatalf("archive = %d %v", code, out)
	}
	if _, out := b.get("/inbox"); len(list(out, "items")) != 0 {
		t.Errorf("inbox after archiving = %v", out)
	}
	_, out := b.get("/inbox?archived=1")
	items := list(out, "items")
	if len(items) != 1 || items[0]["id"] != "m1" || items[0]["archived"] == nil || items[0]["resolved"] != nil {
		t.Errorf("archive = %v", out)
	}
	r.waitFor("the archive call", func() bool {
		foundArchive := false
		for _, c := range web.Calls() {
			if c == "archive m1 "+me {
				foundArchive = true
			}
		}
		return foundArchive
	})
	for _, c := range web.Calls() {
		if len(c) >= len("resolve ") && c[:len("resolve ")] == "resolve " {
			t.Errorf("the project was asked to answer: %v", web.Calls())
		}
	}
	r.waitFor("the archived message to leave the count", func() bool { _, s := b.get("/session"); return s["inboxOpen"] == float64(0) })
}
