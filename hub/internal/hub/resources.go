// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"slices"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// Resources says, for each of a project's agents by its id, its runtime, its memory and CPU limits, and while it runs what it uses, as the link reads
// them now. Whoever sees the project's agents sees them.
func (h *Hub) Resources(ctx context.Context, user store.User, id string) ([]links.Resources, error) {
	role, err := h.access(ctx, user, id)
	if err != nil {
		return nil, err
	}
	if !rbac.Can(user.Subject(), role, rbac.View, "") {
		return nil, ErrForbidden
	}
	var list []links.Resources
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	err = h.call(ctx, id, func(ctx context.Context, e links.Engine) (err error) {
		list, err = e.Resources(ctx)
		return err
	})
	if errors.As(err, new(links.ErrNoProject)) {
		return nil, ErrNotFound
	}
	// an agent the project does not have now is not shown: its page has nothing of the kind
	p, _ := h.knownProject(id)
	out := list[:0]
	for _, a := range list {
		if slices.ContainsFunc(p.Agents, func(live links.Agent) bool { return live.ID == a.AgentID && a.AgentID != "" }) {
			out = append(out, a)
		}
	}
	return out, err
}
