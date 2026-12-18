// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// UndeliveredNoAccess is why a message to a person was kept from them: they may not hear from the project (disabled, or no role on it).
// The agent is told.
const UndeliveredNoAccess = "no-access"

// undeliveredLimit is how long telling an agent may take.
const undeliveredLimit = 30 * time.Second

// notDelivered tells an agent, in the background, that the hub kept a message of its from a person who may not hear from the project. The
// feed goes on: the event is read again after a restart, and the agent told again, which makes no second notice.
func (h *Hub) notDelivered(project string, event links.Event) {
	if !strings.HasPrefix(event.Actor, "agent:") || event.Kind == "update" {
		return
	}
	h.record(context.Background(), store.AuditEntry{Actor: "hub", Action: "agent.undelivered", Project: project, AgentID: event.AgentID,
		Detail: event.ID + ": " + UndeliveredNoAccess, Allowed: true})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), undeliveredLimit)
		defer cancel()
		person := event.To
		if u, err := h.store.User(ctx, strings.TrimPrefix(event.To, "user:")); err == nil {
			person = u.Username
		}
		reason := person + " may not hear from this project"
		if err := h.call(ctx, project, func(ctx context.Context, eng links.Engine) error { return eng.Undelivered(ctx, event.ID, reason) }); err != nil {
			h.log.Warn("tell an agent that its message was not delivered", "project", project, "agent", event.AgentName, "message", event.ID, "err", err)
		}
	}()
}
