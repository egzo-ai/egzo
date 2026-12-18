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
