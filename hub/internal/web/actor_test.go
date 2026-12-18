package web

import (
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
)

// Who did something reaches the pages with its kind, so a person and an agent of the same name can never be taken for one another.
func TestAnActorSaysWhetherItIsAPersonAnAgentTheCLIOrTheHub(t *testing.T) {
	n := namer{"u1": "planner"}
	cases := []struct {
		actor string
		want  actorJSON
	}{
		{"user:u1", actorJSON{Kind: "user", ID: "u1", Name: "planner"}},
		{"agent:planner", actorJSON{Kind: "agent", Name: "planner"}},
		{rbac.CLI, actorJSON{Kind: "cli"}},
		{"", actorJSON{Kind: "cli"}},
		{"hub", actorJSON{Kind: "hub"}},
		{"user:gone", actorJSON{Kind: "unknown", ID: "gone"}},
	}
	for _, c := range cases {
		if got := n.ref(c.actor); got != c.want {
			t.Errorf("ref(%q) = %+v, want %+v", c.actor, got, c.want)
		}
	}
}
