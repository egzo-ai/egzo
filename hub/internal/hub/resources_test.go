package hub

import (
	"errors"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
)

func TestWhoeverSeesTheAgentsSeesTheirResources(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	web.SetAgent(agent("coder-1", "operator"))
	web.SetResources(links.Resources{AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Runtime: "docker/runc", Memory: 1 << 30},
		links.Resources{AgentID: "01JAB3C4D5E6F7G8H9JKMNPQRS", AgentName: "gone-1", Runtime: "docker/runc"}) // an agent the project no longer has
	eventually(t, "the hub to hear of coder-1", func() bool { p, _ := r.hub.knownProject(id); return len(p.Agents) > 0 })
	alice, dave := r.login("alice"), r.login("dave")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, dave.ID, rbac.Viewer)
	for _, u := range []struct {
		name string
		ok   bool
	}{{"alice", true}, {"operator", true}, {"dave", false}} {
		user := alice
		switch u.name {
		case "operator":
			user = r.operator() // an overseer: they see the agents and their state
		case "dave":
			user = dave
		}
		list, err := r.hub.Resources(ctx, user, id)
		if u.ok && (err != nil || len(list) != 1 || list[0].Runtime != "docker/runc" || list[0].AgentID != fake.IDOf("coder-1")) {
			t.Errorf("%s: %+v %v", u.name, list, err)
		}
		if !u.ok && !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrNotFound) {
			t.Errorf("%s, a viewer, sees only previews: %+v %v", u.name, list, err)
		}
	}
}
