// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"errors"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

func TestAProfileShowsOnlyWhatTheOneWhoOpensItSeesElsewhere(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	r.link("data", "coder")
	id, data := r.id("web"), r.id("data")
	alice, bob, carol, dave, erin := r.login("alice"), r.login("bob"), r.login("carol"), r.login("dave"), r.login("erin")
	r.store.SetRole(ctx, id, alice.ID, rbac.User)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	r.store.SetRole(ctx, id, carol.ID, rbac.Owner)
	r.store.SetRole(ctx, data, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, data, erin.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "user:"+alice.ID))
	op := r.operator()
	eventually(t, "the hub to see alice's agent", func() bool {
		agents, _ := r.store.AgentsFor(ctx, "user:"+alice.ID)
		return len(agents) == 1
	})
	r.hub.record(ctx, store.AuditEntry{Actor: "user:" + alice.ID, Action: "agent.attach", Project: id, Allowed: true})
	r.hub.record(ctx, store.AuditEntry{Actor: "user:" + alice.ID, Action: "agent.attach", Project: data, Allowed: true})
	r.hub.record(ctx, store.AuditEntry{Actor: "user:" + alice.ID, Action: "identity.unlink", Allowed: true}) // hub-wide

	open := func(viewer store.User) Profile {
		t.Helper()
		p, err := r.hub.Profile(ctx, viewer, alice.ID)
		if err != nil {
			t.Fatalf("%s: %v", viewer.Username, err)
		}
		return p
	}
	byID := func(p Profile, project string) *ProfileProject {
		for i := range p.Projects {
			if p.Projects[i].ID == project {
				return &p.Projects[i]
			}
		}
		return nil
	}

	// a member who shares a project: the name and that project, no role, no address, no activity
	p := open(bob)
	if p.Full || p.ShowEmail || p.Account != nil || p.Activity != nil || len(p.Projects) != 1 {
		t.Fatalf("bob sees %+v", p)
	}
	if w := byID(p, id); w == nil || w.Role != rbac.None {
		t.Errorf("bob sees web as %+v", w)
	}

	// the owner: the role she holds there, her address, and what she did there only
	p = open(carol)
	if p.Full || !p.ShowEmail || p.Account != nil || len(p.Projects) != 1 || byID(p, id).Role != rbac.User {
		t.Fatalf("carol sees %+v", p)
	}
	if len(p.Activity) != 1 || p.Activity[0].Project != id {
		t.Errorf("carol reads %+v, want web's entry only", p.Activity)
	}

	// an admin elsewhere: the activity of that project, and not who holds what there
	p = open(erin)
	if len(p.Projects) != 1 || byID(p, data).Role != rbac.None || p.ShowEmail || len(p.Activity) != 1 || p.Activity[0].Project != data {
		t.Errorf("erin sees %+v", p)
	}

	// nobody in common: who it is, and nothing else
	p = open(dave)
	if p.Full || p.ShowEmail || p.Account != nil || p.Activity != nil || len(p.Projects) != 0 {
		t.Errorf("dave sees %+v", p)
	}
	if want := (store.User{ID: alice.ID, Username: alice.Username, Name: alice.Name, Picture: alice.Picture}); p.User != want {
		t.Errorf("dave sees %+v, want %+v", p.User, want)
	}
	if p, err := r.hub.Profile(ctx, dave, op.ID); err != nil || p.User.IsOperator {
		t.Errorf("dave sees the operator as %+v, %v", p.User, err)
	}
	// a viewer of the owner's project: their name too
	r.store.SetRole(ctx, id, dave.ID, rbac.Viewer)
	if p, err := r.hub.Profile(ctx, carol, dave.ID); err != nil || p.User.Username != "dave" {
		t.Errorf("carol sees the viewer as %+v, %v", p.User, err)
	}
	if _, err := r.hub.Profile(ctx, bob, "u-nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such user: %v", err)
	}

	// the person and an operator: everything, the operator with the count of operators for the controls
	for _, viewer := range []store.User{alice, op} {
		p = open(viewer)
		if !p.Full || !p.ShowEmail || p.Account == nil || len(p.Projects) != 2 || byID(p, id).Role != rbac.User || byID(p, data).Role != rbac.Admin {
			t.Errorf("%s sees %+v", viewer.Username, p)
		}
	}
	// what they did: everywhere for themselves and an operator, the hub-wide entries too
	for _, viewer := range []store.User{alice, op} {
		attached, unlinked := 0, 0
		for _, e := range open(viewer).Activity {
			switch e.Action {
			case "agent.attach":
				attached++
			case "identity.unlink":
				unlinked++
			}
		}
		if attached != 2 || unlinked != 1 {
			t.Errorf("%s reads %d attaches and %d unlinks, want 2 and 1", viewer.Username, attached, unlinked)
		}
	}
	if open(op).Account.Operators != 1 || open(alice).Account.Operators != 0 {
		t.Error("only an operator is told how many operators there are")
	}
}
