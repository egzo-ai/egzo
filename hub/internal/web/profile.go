// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"net/http"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// profileJSON is a person's page (hub.Profile): what the user who opens it may see of them.
type profileJSON struct {
	User     userJSON             `json:"user"`
	Self     bool                 `json:"self"`
	Full     bool                 `json:"full"` // their own, or an operator's view: account and controls
	Projects []profileProjectJSON `json:"projects"`
	// Activity is null where the user may read the audit log of no project the person is on.
	Activity []auditJSON         `json:"activity"`
	Account  *profileAccountJSON `json:"account,omitempty"`
}

type profileProjectJSON struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Host string    `json:"host"`
	Role rbac.Role `json:"role,omitempty"` // absent where the user does not see who holds what
}

type profileAccountJSON struct {
	CreatedAt   time.Time      `json:"createdAt"`
	LastLoginAt *time.Time     `json:"lastLoginAt"`
	HasPassword bool           `json:"hasPassword"`
	Identities  []identityJSON `json:"identities"`
	Projects    int            `json:"projects"` // the projects they connected, which their quota is measured against
	PushDevices int            `json:"pushDevices"`
	Operators   int            `json:"operators,omitempty"` // for an operator: how many the hub has, since the last one stays
}

func (s *Server) profile(w http.ResponseWriter, r *http.Request, user store.User) {
	p, err := s.hub.Profile(r.Context(), user, r.PathValue("id"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	j := profileJSON{User: userOf(p.User), Self: p.Self, Full: p.Full, Projects: []profileProjectJSON{}}
	if !p.ShowEmail {
		j.User.Email, j.User.EmailVerified = "", false
	}
	if !p.Full {
		j.User.ProjectQuota = 0
	}
	names := map[string]string{}
	n := s.namer(r.Context())
	for _, pp := range p.Projects {
		names[pp.ID] = pp.Name
		j.Projects = append(j.Projects, profileProjectJSON{ID: pp.ID, Name: pp.Name, Host: pp.Host, Role: pp.Role})
	}
	if p.Activity != nil {
		regs, err := s.hub.Store().Registrations(r.Context())
		if err != nil {
			s.problem(w, r, err)
			return
		}
		for _, reg := range regs {
			if _, ok := names[reg.ID]; !ok {
				names[reg.ID] = reg.Name
			}
		}
		j.Activity = make([]auditJSON, 0, len(p.Activity))
		for _, e := range p.Activity {
			row := auditOf(e, n)
			row.ID, row.Project, row.ProjectName = e.ID, e.Project, names[e.Project]
			j.Activity = append(j.Activity, row)
		}
	}
	if p.Account != nil {
		a := &profileAccountJSON{CreatedAt: p.User.CreatedAt, HasPassword: p.User.HasPassword && s.hub.SignIn().LocalLogin, Identities: s.identitiesOf(p.Account.Identities),
			Projects: p.Account.Connected, PushDevices: p.Account.PushDevices, Operators: p.Account.Operators}
		if !p.User.LastLoginAt.IsZero() {
			last := p.User.LastLoginAt
			a.LastLoginAt = &last
		}
		j.Account = a
	}
	writeJSON(w, http.StatusOK, j)
}
