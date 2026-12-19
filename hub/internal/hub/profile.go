// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// profileActivity is how many of a person's latest actions their profile shows.
const profileActivity = 50

// Profile is a person's page, as the user who opens it may see it (docs/hub-access.md, "Profiles"). It shows nothing the user does not see
// elsewhere: the person's name, the agents that work for them on the projects the user sees, their role there where the user sees who holds
// what, their address where the user may see it, and what they did where the user reads the audit log.
type Profile struct {
	User store.User
	// Self is the user's own profile; Full is it, or an operator's view: their account, and the operator's controls.
	Self, Full bool
	// ShowEmail says whether the user may see the person's address: theirs, an operator, or an owner of a project the person is on.
	ShowEmail bool
	Projects  []ProfileProject
	// Activity is what the person did, newest first, where the user may read it; nil when they may read it nowhere.
	Activity []store.AuditEntry
	// Account is how they sign in and what they connected, for Full only.
	Account *ProfileAccount
}

// ProfileProject is a project the user sees and the person is part of: a role on it, or an agent that works for them.
type ProfileProject struct {
	ID, Name, Host string
	// Role is the person's role there, rbac.None when the user may not see who holds what (or the person holds none).
	Role rbac.Role
	// Agents work for the person, removed ones included; Live is what the project says of the ones it has.
	Agents []ProfileAgent
}

// ProfileAgent is an agent that works for the person.
type ProfileAgent struct {
	store.Agent
	Live *links.Agent
}

// ProfileAccount is what only the person and the operators read.
type ProfileAccount struct {
	Identities  []store.Identity
	Connected   int // the projects they connected, which their quota is measured against
	PushDevices int
	Operators   int // how many operators the hub has: the last one cannot be removed
}

// Profile reads a person's profile for user. A person the user shares no project with, and does not oversee, is ErrNotFound: the page does
// not say whether the account exists.
func (h *Hub) Profile(ctx context.Context, user store.User, personID string) (Profile, error) {
	person, err := h.store.User(ctx, personID)
	if errors.Is(err, store.ErrNotFound) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	p := Profile{User: person, Self: person.ID == user.ID}
	p.Full = p.Self || user.IsOperator
	p.ShowEmail = p.Full

	refs, err := h.Projects(ctx, user)
	if err != nil {
		return Profile{}, err
	}
	agents, err := h.store.AgentsFor(ctx, rbac.Actor(person.ID))
	if err != nil {
		return Profile{}, err
	}
	byProject := map[string][]store.Agent{}
	for _, a := range agents {
		byProject[a.Project] = append(byProject[a.Project], a)
	}
	var audited []string // the projects where the user reads the audit log, and the person is part of
	for _, ref := range refs {
		role, err := h.store.Role(ctx, ref.ID, person.ID)
		if err != nil {
			return Profile{}, err
		}
		part := role != rbac.None && role != rbac.Viewer || len(byProject[ref.ID]) > 0
		if !part && !(p.Full && role != rbac.None) {
			continue
		}
		seesMembers := p.Self || rbac.Can(user.Subject(), ref.Role, rbac.SeeMembers, "")
		pp := ProfileProject{ID: ref.ID, Name: ref.Project.Name, Host: ref.Host}
		if seesMembers {
			pp.Role = role
		}
		if ref.Role == rbac.Owner && role != rbac.None {
			p.ShowEmail = true // an owner sees the addresses of their project's members, as the Members page shows them
		}
		live := map[string]links.Agent{}
		for _, a := range ref.Project.Agents {
			live[a.ID] = a
		}
		for _, a := range byProject[ref.ID] {
			pa := ProfileAgent{Agent: a}
			if l, ok := live[a.ID]; ok && !a.Gone() {
				pa.Live = &l
			}
			pp.Agents = append(pp.Agents, pa)
		}
		if ref.Role == rbac.Overseer || ref.Role.AtLeast(rbac.Admin) {
			audited = append(audited, ref.ID)
		}
		p.Projects = append(p.Projects, pp)
	}
	if !p.Full && len(p.Projects) == 0 {
		return Profile{}, ErrNotFound
	}

	var scope []string // nil: everywhere, hub-wide entries too; a person reads all they did, an operator all anybody did
	if !p.Full {
		scope = audited
		if scope == nil {
			scope = []string{}
		}
	}
	if p.Full || len(scope) > 0 {
		if p.Activity, err = h.store.AuditBy(ctx, rbac.Actor(person.ID), scope, profileActivity); err != nil {
			return Profile{}, err
		}
		if p.Activity == nil {
			p.Activity = []store.AuditEntry{}
		}
	}

	if p.Full {
		account := &ProfileAccount{}
		if account.Identities, err = h.store.Identities(ctx, person.ID); err != nil {
			return Profile{}, err
		}
		if account.Connected, err = h.store.ConnectedProjects(ctx, person.ID); err != nil {
			return Profile{}, err
		}
		counts, err := h.store.PushSubscriptionCounts(ctx)
		if err != nil {
			return Profile{}, err
		}
		account.PushDevices = counts[person.ID]
		if user.IsOperator {
			users, err := h.store.Users(ctx)
			if err != nil {
				return Profile{}, err
			}
			for _, u := range users {
				if u.IsOperator {
					account.Operators++
				}
			}
		}
		p.Account = account
	}
	return p, nil
}
