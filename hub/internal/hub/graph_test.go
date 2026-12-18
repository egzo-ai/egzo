package hub

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/proxy"
)

func TestTheGraphCountsMessagesByPairAndKindAndWeighsTheRecentMore(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	po := agent("po-1", rbac.Actor(alice.ID))
	child := agent("coder-1", "agent:"+fake.IDOf("po-1"))
	child.Principal = rbac.Actor(alice.ID)
	web.SetAgent(po)
	web.SetAgent(child)
	now := time.Now().UTC()
	for i, e := range []links.Event{
		{ID: "m1", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: rbac.Actor(alice.ID), To: "agent:" + fake.IDOf("po-1"), Kind: "request", Text: "secret plan", Time: now.Add(-graphHalfLife)},
		{ID: "m2", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: rbac.Actor(alice.ID), To: "agent:" + fake.IDOf("po-1"), Kind: "request", Text: "more", Time: now},
		{ID: "m3", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("po-1"), To: "agent:" + fake.IDOf("coder-1"), Kind: "request", Text: "code it", Time: now},
		{ID: "m4", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: "agent:" + fake.IDOf("coder-1"), To: "agent:" + fake.IDOf("po-1"), Kind: "resolution", Text: "done", Time: now},
		{ID: "m5", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: "egzo", To: "agent:" + fake.IDOf("po-1"), Kind: "update", Text: "a notice", Time: now},
	} {
		e.Type, e.Seq = "message", i+1
		if err := r.hub.handleEvent(ctx, id, e); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the agents to be known", func() bool { g, _ := r.hub.Graph(ctx, alice, id); return len(g.Agents) == 2 })

	g, err := r.hub.Graph(ctx, alice, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Agents) != 2 || g.Agents[1].SpawnedBy != "agent:"+fake.IDOf("po-1") || g.Agents[1].Principal != rbac.Actor(alice.ID) || g.Agents[0].Template != "coder" {
		t.Errorf("agents: %+v", g.Agents)
	}
	if len(g.People) != 1 || g.People[0].ID != rbac.Actor(alice.ID) || g.People[0].Name != "alice" || g.People[0].Role != "" {
		t.Errorf("people: %+v (a user is not told the roles, and egzo is nobody)", g.People)
	}
	if len(g.Messages) != 3 {
		t.Fatalf("one aggregate per sender, recipient and kind, and none of egzo's notices: %+v", g.Messages)
	}
	asks := g.Messages[2] // ordered by sender: user:… after agent:…
	if asks.From != rbac.Actor(alice.ID) || asks.To != "agent:"+fake.IDOf("po-1") || asks.Kind != "request" || asks.Count != 2 || math.Abs(asks.Weight-1.5) > 0.01 ||
		asks.Last.Before(now.Add(-time.Second)) {
		t.Errorf("two requests, one a half-life old, weigh 1.5: %+v", asks)
	}
}

func TestTheGraphShowsWhatTheChatAndTheNetworkTabShowAndNoMore(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol, dave, erin := r.login("alice"), r.login("bob"), r.login("carol"), r.login("dave"), r.login("erin")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	r.store.SetRole(ctx, id, carol.ID, rbac.Admin)
	r.store.SetRole(ctx, id, dave.ID, rbac.Viewer)
	a1, b1 := agent("a-1", rbac.Actor(alice.ID)), agent("b-1", rbac.Actor(bob.ID))
	a1.ID, b1.ID = "01JAAAAAAAAAAAAAAAAAAAAAAA", "01JBBBBBBBBBBBBBBBBBBBBBBB"
	web.SetAgent(a1)
	web.SetAgent(b1)
	if err := r.hub.handleEvent(ctx, id, links.Event{Seq: 1, Type: "message", ID: "m1", AgentID: b1.ID, AgentName: "b-1", Actor: "agent:" + a1.ID, To: "agent:" + b1.ID, Kind: "question",
		Text: "secret", Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ta, tb := trailOf(a1), trailOf(b1)
	tb.at = tb.at.Add(time.Minute / 2) // the trail is in order of time
	web.AddAudit(ta.allowed("github.com"), ta.allowed("github.com"), ta.denied("pypi.org", proxy.CodeNotInProfile), tb.allowed("opencode.ai"))
	hosts := func(u store.User) map[string]GraphHost {
		g, err := r.hub.Graph(ctx, u, id)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]GraphHost{}
		for _, h := range g.Hosts {
			out[map[string]string{a1.ID: "a-1", b1.ID: "b-1"}[h.Agent]+" "+h.Host] = h
		}
		return out
	}
	eventually(t, "the proxy's log to be heard", func() bool {
		return hosts(carol)["b-1 opencode.ai"].Conns == 1 && hosts(carol)["a-1 pypi.org"].Denied == 1
	})

	if h := hosts(carol); len(h) != 3 || h["a-1 github.com"].Conns != 2 {
		t.Errorf("an administrator sees every agent's hosts: %+v", h)
	}
	if h := hosts(alice); len(h) != 2 || h["a-1 github.com"].Conns != 2 || h["a-1 pypi.org"].Denied != 1 {
		t.Errorf("a user sees the hosts of their own agents only: %+v", h)
	}
	g, _ := r.hub.Graph(ctx, alice, id)
	if len(g.Agents) != 2 || len(g.Messages) != 1 || g.Messages[0].Count != 1 {
		t.Errorf("a user sees every agent they may inspect, and the message counts between them: %+v %+v", g.Agents, g.Messages)
	}
	for _, p := range g.People {
		if p.Role != "" {
			t.Errorf("a user is not told who holds what: %+v", p)
		}
	}
	op := r.operator()
	if g, err := r.hub.Graph(ctx, op, id); err != nil || len(g.People) != 2 || g.People[0].Role == "" {
		t.Errorf("the owner sees the roles: %+v %v", g.People, err)
	}

	r.store.SetRole(ctx, id, erin.ID, rbac.Overseer)
	if _, err := r.hub.Graph(ctx, erin, id); !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrNotFound) {
		t.Errorf("an overseer sees no graph: %v", err)
	}
	if _, err := r.hub.Graph(ctx, dave, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("a viewer is shown nothing of the project: %v", err)
	}
}

func TestTheGraphSaysEachAgentsStatusLineAndWhatItWaitsOnTheUserFor(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob := r.login("alice"), r.login("bob")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	po := agent("po-1", rbac.Actor(alice.ID))
	po.Status = "waiting on alice to pick a branch"
	web.SetAgent(po)
	web.SetAgent(agent("coder-1", rbac.Actor(alice.ID)))
	toAlice, toBob := rbac.Actor(alice.ID), rbac.Actor(bob.ID)
	for i, e := range []links.Event{
		{ID: "m1", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: "agent:" + fake.IDOf("po-1"), To: toAlice, Kind: "question", Text: "which branch?"},
		{ID: "m2", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: "agent:" + fake.IDOf("po-1"), To: toAlice, Kind: "request", Text: "may I push?"},
		{ID: "m3", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: "agent:" + fake.IDOf("po-1"), To: toAlice, Kind: "update", Text: "on it"},
		{ID: "m4", AgentID: fake.IDOf("po-1"), AgentName: "po-1", Actor: "agent:" + fake.IDOf("po-1"), To: toBob, Kind: "question", Text: "and you?"},
		{ID: "m5", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), To: toAlice, Kind: "request", Text: "may I deploy?"},
	} {
		e.Type, e.Seq, e.Time = "message", i+1, time.Now()
		if err := r.hub.handleEvent(ctx, id, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.store.MessageResolved(ctx, id, "m5", "done", time.Now()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the agents to be known", func() bool { g, _ := r.hub.Graph(ctx, alice, id); return len(g.Agents) == 2 })

	waits := func(u store.User) map[string]GraphAgent {
		g, err := r.hub.Graph(ctx, u, id)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]GraphAgent{}
		for _, a := range g.Agents {
			out[a.Name] = a
		}
		return out
	}
	a := waits(alice)
	if a["po-1"].Status != po.Status || a["po-1"].WaitingOnYou != 2 || a["coder-1"].WaitingOnYou != 0 {
		t.Errorf("alice: two open questions and requests from po-1, an update and a resolved request do not count: %+v", a)
	}
	if b := waits(bob); b["po-1"].WaitingOnYou != 1 || b["coder-1"].WaitingOnYou != 0 {
		t.Errorf("bob: only what was sent to him counts: %+v", b)
	}
}
