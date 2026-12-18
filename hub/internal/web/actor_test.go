package web

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// Who did something reaches the pages with its kind and its id, so a person and an agent of the same name can never be taken for one
// another, nor an agent for a new one that took its name.
func TestAnActorSaysWhetherItIsAPersonAnAgentTheCLIOrTheHub(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	admin, err := s.EnsureStarter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, code, err := s.CreateLinkCode(ctx, admin.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	project, err := s.RedeemLinkCode(ctx, code, store.Registration{Key: []byte("a key of the project's"), Name: "web"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	s.SeeAgents(ctx, project.ID, []store.SeenAgent{{ID: "01OLD", Name: "planner"}}, at)
	s.SeeAgents(ctx, project.ID, []store.SeenAgent{{ID: "01NEW", Name: "planner"}}, at.Add(time.Minute)) // the old one is removed
	n := &namer{ctx: ctx, store: s, users: map[string]string{"u1": "planner"}, agents: map[string]map[string]store.Agent{}}
	cases := []struct {
		actor string
		want  actorJSON
	}{
		{"user:u1", actorJSON{Kind: "user", ID: "u1", Name: "planner"}},
		{"agent:01NEW", actorJSON{Kind: "agent", ID: "01NEW", Name: "planner"}},
		{"agent:01OLD", actorJSON{Kind: "agent", ID: "01OLD", Name: "planner", Removed: true}},
		{"agent:01NONE", actorJSON{Kind: "agent", Name: "01NONE", Removed: true}}, // never seen: an agent with no page
		{rbac.CLI, actorJSON{Kind: "cli"}},
		{"", actorJSON{Kind: "cli"}},
		{"hub", actorJSON{Kind: "hub"}},
		{"user:gone", actorJSON{Kind: "unknown", ID: "gone"}},
	}
	for _, c := range cases {
		if got := n.ref(project.ID, c.actor); got != c.want {
			t.Errorf("ref(%q) = %+v, want %+v", c.actor, got, c.want)
		}
	}
	if got := n.ref("another-project", "agent:01NEW"); got.ID != "" || got.Name == "planner" {
		t.Errorf("an agent of another project = %+v", got)
	}
}
