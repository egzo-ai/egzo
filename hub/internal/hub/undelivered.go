// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// UndeliveredNoAccess is why a message to a person was kept from them: they may not hear from the project (disabled, or no role on it).
// The agent is told. What a bridge reports (docs/hub-bridges.md) goes to the audit log only: the message waits in the person's inbox.
const UndeliveredNoAccess = "no-access"

// undeliveredLimit is how long telling an agent may take.
const undeliveredLimit = 30 * time.Second

// Undelivered is a bridge saying that a message the hub gave it did not reach the person, with a code and the platform's detail. A bridge
// reports only what it was given, for the account it was given. It is audited, and that is all: the person still has it in their inbox, so
// the agent is not told and the message stays open.
func (h *Hub) Undelivered(ctx context.Context, bridge, id, account, code, detail string) error {
	o, err := h.store.OutboxMessage(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var e BridgeEvent
	if json.Unmarshal(o.Body, &e) != nil || e.Type != EventMessage || e.Bridge != bridge || e.Account != account {
		return ErrNotFound
	}
	h.record(ctx, store.AuditEntry{Actor: bridge + ":" + account, Action: "agent.undelivered", Project: o.Project, Agent: e.Agent,
		Detail: fmt.Sprintf("via %s, %s: %s %s", bridge, id, code, clipDetail(detail)), Allowed: true})
	return nil
}

// notDelivered tells an agent, in the background, that the hub kept a message of its from a person who may not hear from the project. The
// feed goes on: the event is read again after a restart, and the agent told again, which makes no second notice.
func (h *Hub) notDelivered(project string, event links.Event) {
	if !strings.HasPrefix(event.Actor, "agent:") || event.Kind == "update" {
		return
	}
	h.record(context.Background(), store.AuditEntry{Actor: "hub", Action: "agent.undelivered", Project: project, Agent: event.Agent,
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
			h.log.Warn("tell an agent that its message was not delivered", "project", project, "agent", event.Agent, "message", event.ID, "err", err)
		}
	}()
}

// clipDetail keeps what a bridge says of a failure short, for the audit log.
func clipDetail(detail string) string {
	const most = 300
	detail = strings.Join(strings.Fields(detail), " ")
	if len(detail) > most {
		return detail[:most] + "…"
	}
	return detail
}
