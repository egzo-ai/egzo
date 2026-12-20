// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// An agent is its instance id, in its project: every reference the hub keeps or shows is that id, and the name is only for people to read.
// A name can come back, an id never does. The hub keeps every agent it saw in the agents table (store.Agent), removed or not, so that it
// can name one that is gone and keep its history apart from a new agent that took its name.

// seeAgents records the agents a project has now, from a snapshot its link pushed.
func (h *Hub) seeAgents(project string, p links.Project) {
	seen := make([]store.SeenAgent, 0, len(p.Agents))
	for _, a := range p.Agents {
		seen = append(seen, store.SeenAgent{ID: a.ID, Name: a.Name, Template: a.Template, Owner: a.Owner(),
			GitName: a.GitName, GitEmail: a.GitEmail, GitCoAuthor: a.GitCoAuthor})
	}
	if err := h.store.SeeAgents(context.Background(), project, seen, time.Now()); err != nil {
		h.log.Warn("record a project's agents", "project", project, "err", err)
	}
}

// agentName is the name of an agent of a project, by its id: the one it has now, or had when it was removed. "" for an agent the hub
// never saw.
func (h *Hub) agentName(ctx context.Context, project, id string) string {
	p, _ := h.knownProject(project)
	for _, a := range p.Agents {
		if a.ID == id && id != "" {
			return a.Name
		}
	}
	if a, err := h.store.Agent(ctx, project, id); err == nil {
		return a.Name
	}
	return ""
}

// ownerOf is who an agent works for in the end (links.Agent.Owner) of a project, by its id, removed or not: what the rights on it, and on its history, depend on.
// ErrNotFound for an agent the hub never saw.
func (h *Hub) ownerOf(ctx context.Context, project, id string) (string, error) {
	p, _ := h.knownProject(project)
	for _, a := range p.Agents {
		if a.ID == id && id != "" {
			return a.Owner(), nil
		}
	}
	a, err := h.store.Agent(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrNotFound
	}
	return a.Owner, err
}
