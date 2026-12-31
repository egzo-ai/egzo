// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
	corenames "github.com/egzo-ai/egzo/internal/names"
)

// RemovedView is an agent that is gone and left data in the project, with its clean-up while that runs, or the one that failed.
type RemovedView struct {
	links.RemovedAgent
	Task *Task
}

// Removed lists the agents that are gone and left data, as the link reads it now. Whoever may spawn sees it: all of it stands in the way
// of a spawn under the same name.
func (h *Hub) Removed(ctx context.Context, user store.User, id string) ([]RemovedView, error) {
	role, err := h.access(ctx, user, id)
	if err != nil {
		return nil, err
	}
	if !rbac.Can(user.Subject(), role, rbac.Spawn, "") {
		return nil, ErrForbidden
	}
	var list []links.RemovedAgent
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	err = h.call(ctx, id, func(ctx context.Context, e links.Engine) (err error) {
		list, err = e.Removed(ctx)
		return err
	})
	if errors.As(err, new(links.ErrNoProject)) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	tasks := map[string]*Task{}
	for _, t := range h.openTasks(id) {
		if t.Verb == VerbPrune {
			tasks[t.Name] = &t
		}
	}
	views := make([]RemovedView, 0, len(list))
	for _, left := range list {
		views = append(views, RemovedView{RemovedAgent: left, Task: tasks[left.Name]})
	}
	return views, nil
}

// StartPrune starts a task that deletes what the removed agent of this name left. Whoever may spawn may, whoever the agent belonged to:
// the users of a project share its names.
func (h *Hub) StartPrune(ctx context.Context, user store.User, project, name string) (Task, error) {
	if err := h.require(ctx, user, project, rbac.Spawn, "agent.prune"); err != nil {
		return Task{}, err
	}
	if !corenames.Instance(name) {
		return Task{}, ErrBadName
	}
	c := h.connected(project)
	if c == nil || !c.served.Load() {
		return Task{}, h.offline(ctx, project)
	}
	if err := c.unsupported(hublink.FeatureAgentData); err != nil {
		return Task{}, err
	}
	p, _ := h.knownProject(project)
	for _, a := range p.Agents {
		if a.Name == name {
			return Task{}, ExistsError{Agent: name}
		}
	}
	t := Task{Verb: VerbPrune, Project: project, Name: name, Actor: rbac.Actor(user.ID)}
	// it takes the project's lock, as a spawn does
	t, err := h.startTask(ctx, t, true, func(ctx context.Context, e links.Engine, progress func(string)) (string, error) {
		return "", e.Prune(ctx, name, progress)
	})
	if err != nil {
		return Task{}, err
	}
	h.record(ctx, store.AuditEntry{Actor: t.Actor, Action: "agent.prune", Project: project, Detail: name, Allowed: true})
	return t, nil
}
