// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

// Chat is a user's side of talking to an agent: what they send from the inbox, and the record the hub keeps of what agents and users said
// to each other. The hub is the second check on every message a user sends: it checks the person.

// Inbound is a message, or an answer, for an agent from a person. Via says where it came from: "web" for the inbox.
type Inbound struct {
	Via     string
	Subject string // "" takes the start of the text's first line
	Text    string
	// Key is the client's id for the message, or for the answer: the same key is the same message.
	Key       string
	Interrupt bool
	// Answer is the id of the question, or request, this answers; empty for a new message.
	Answer  string
	Outcome string // with Answer: done, declined or failed; "" is done
}

// ErrAnsweredAlready is the answer to a person answering again what they already answered: nothing changed. Telling them so says nothing
// they do not know.
var ErrAnsweredAlready = errors.New("you already answered that")

func action(in Inbound) string {
	if in.Answer != "" {
		return "agent.answer"
	}
	return "agent.message"
}

// deliverAs is a user's message, or answer, to an agent, wherever it came from (in.Via: "web" for the inbox): it checks that
// they are enabled and may chat with the agent, hands it to the project, and audits it either way.
func (h *Hub) deliverAs(ctx context.Context, user store.User, project, agent string, in Inbound) (string, error) {
	refuse := func(err error, why string) (string, error) {
		h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: action(in), Project: project, AgentID: agent, Detail: fmt.Sprintf("refused, via %s: %s", in.Via, why)})
		return "", err
	}
	if user.Disabled() {
		return refuse(ErrForbidden, "the user is disabled")
	}
	role, err := h.access(ctx, user, project)
	if err != nil {
		return refuse(err, "no role on the project")
	}
	live, err := h.liveAgent(ctx, project, agent)
	if err != nil {
		return refuse(err, "no such agent, or the project is offline")
	}
	if !rbac.Can(user.Subject(), role, rbac.Chat, live.Owner()) {
		return refuse(ErrForbidden, fmt.Sprintf("%s needs more than %s", rbac.Chat, role))
	}
	var id string
	var already bool
	err = h.call(ctx, project, func(ctx context.Context, e links.Engine) error {
		if in.Answer != "" {
			resolved, err := e.Resolve(ctx, in.Answer, rbac.Actor(user.ID), in.Text, in.Outcome, in.Key)
			already = resolved.Already
			return err
		}
		sent, err := e.SendMessage(ctx, agent, rbac.Actor(user.ID), in.Subject, in.Text, in.Key, in.Interrupt)
		id = sent.ID
		return err
	})
	if err != nil {
		return refuse(err, err.Error())
	}
	if already {
		return refuse(ErrAnsweredAlready, "answered "+in.Answer+" already")
	}
	detail := "via " + in.Via
	if in.Answer != "" {
		detail += ", answers " + in.Answer
	} else {
		detail += ", " + id
	}
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: action(in), Project: project, AgentID: agent, Detail: detail, Allowed: true})
	return id, nil
}

// cursorEvery is how often the cursor moves for events with nothing to keep: reading them again after a restart costs nothing, a write for
// each of them would.
const cursorEvery = 10 * time.Second

// usesMessages says whether a project's connection uses messages: what is not connected is taken to.
func (h *Hub) usesMessages(project string) bool {
	c := h.connected(project)
	return c == nil || c.uses(hublink.FeatureMessages)
}

// usesJobs says whether a project's connection uses jobs: what is not connected is taken to.
func (h *Hub) usesJobs(project string) bool {
	c := h.connected(project)
	return c == nil || c.uses(hublink.FeatureJobs)
}

// handleEvent is one event of a project's events feed. Every message, whoever sent it, is kept as the project's record (messages), which
// is also each user's inbox, and a resolution marks what it resolved. An agent's message to someone who may not hear from the project is
// kept all the same, the person does not see it, and the agent is told. An error is an event that was not kept: the feed must not go past
// it.
func (h *Hub) handleEvent(ctx context.Context, project string, event links.Event) error {
	jobEvent := strings.HasPrefix(event.Type, "job.")
	if jobEvent && h.usesJobs(project) {
		if err := h.handleJobEvent(ctx, project, event); err != nil {
			return err
		}
	}
	// a link without messages, or whose project turned them off, has no way back for an undelivered notice
	if toUser(event) && h.usesMessages(project) {
		allowed, err := h.mayReceive(ctx, project, event)
		if err != nil {
			return err
		}
		if !allowed {
			h.notDelivered(project, event)
		}
	}
	// every message, whoever sent it, is the hub's record of who asked what: an agent's activity and its chat show it
	if event.Type == "message" && event.ID != "" {
		m := store.Message{ID: event.ID, Project: project, At: event.Time, From: event.Actor, To: event.To, Kind: event.Kind, Subject: event.Subject,
			Text: event.Text, Re: event.Re, Choices: event.Choices, Outcome: event.Outcome}
		inserted, err := h.store.KeepMessage(ctx, m)
		if err != nil {
			return err
		}
		if inserted {
			h.pushForMessageEvent(ctx, project, event)
		}
	}
	if event.Type == "resolved" && event.ID != "" {
		if err := h.store.MessageResolved(ctx, project, event.ID, event.Outcome, event.Time); err != nil {
			return err
		}
	}
	if event.Type == "archived" && event.ID != "" {
		if err := h.store.ArchiveMessage(ctx, project, event.ID, event.Time); err != nil {
			return err
		}
		if err := h.store.DeleteArchiveSync(ctx, project, event.ID); err != nil {
			return err
		}
	}
	// what an agent did to the project's agents, through the link: the hub records it, it did not approve it (the template's spawns: did)
	audited := agentOperation[event.Type] && strings.HasPrefix(event.Actor, "agent:")
	if audited {
		if err := h.store.Audit(ctx, store.AuditEntry{Actor: event.Actor, Action: event.Type, Project: project, AgentID: event.AgentID, Detail: event.Text,
			Allowed: true}); err != nil {
			return err
		}
	}
	if event.Type != "start" && !audited && !jobEvent && !h.cursorDue(project) {
		return nil
	}
	if err := h.store.SetEventCursor(ctx, project, event.Seq); err != nil {
		return err
	}
	h.cursorMoved(project)
	return nil
}

// pushForMessageEvent notifies a user when an agent's request or question enters their inbox, or when an agent sends them a reply or
// progress update on a request they sent. It never pushes for an agent closing its own request (that stays in the archive) or for a
// message addressed to somebody else or a user who may not hear from the project.
func (h *Hub) pushForMessageEvent(ctx context.Context, project string, event links.Event) {
	fromAgent := strings.HasPrefix(event.Actor, "agent:")
	operatorFailure := event.Actor == "operator" && event.Kind == "resolution"
	if !fromAgent && !operatorFailure {
		return
	}
	switch event.Kind {
	case "request", "question":
		if !fromAgent {
			return
		}
	case "resolution", "update":
		// A reply or update is a new inbox message only when it answers a request or question the person sent themselves.
		if event.Re == "" {
			return
		}
		parent, err := h.store.MessageOf(ctx, project, event.Re)
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		if err != nil {
			h.log.Warn("push: checking a reply's request", "project", project, "message", event.ID, "err", err)
			return
		}
		if parent.From != event.To || (parent.Kind != "request" && parent.Kind != "question") {
			return
		}
	default:
		return
	}
	userID, ok := strings.CutPrefix(event.To, "user:")
	if !ok {
		return
	}
	allowed, err := h.mayReceive(ctx, project, event)
	if err != nil {
		h.log.Warn("push: checking a message's recipient", "project", project, "err", err)
		return
	}
	if allowed {
		h.notifyUser(userID)
	}
}

// mayReceive reports whether the user a message is addressed to may see it: an agent addresses anybody, and only a person who holds a role
// on the project hears from it. What a user said came through deliverAs, which checked them. An error is not knowing: the event is not
// kept, and read again.
func (h *Hub) mayReceive(ctx context.Context, project string, event links.Event) (bool, error) {
	id, ok := strings.CutPrefix(event.To, "user:")
	if !ok {
		return true, nil
	}
	user, err := h.store.User(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || user.Disabled() {
		return false, err
	}
	_, err = h.access(ctx, user, project)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (h *Hub) cursorDue(project string) bool {
	h.cursorMu.Lock()
	defer h.cursorMu.Unlock()
	at, ok := h.cursorAt[project]
	return !ok || time.Since(at) >= cursorEvery
}

func (h *Hub) cursorMoved(project string) {
	h.cursorMu.Lock()
	defer h.cursorMu.Unlock()
	h.cursorAt[project] = time.Now()
}

// agentOperation are the events of what an agent did to an agent it spawned, named as the hub's own audit actions.
var agentOperation = map[string]bool{"agent.spawn": true, "agent.start": true, "agent.stop": true, "agent.rm": true}

// toUser reports whether an event is an agent's message to a hub user.
func toUser(event links.Event) bool {
	return event.Type == "message" && event.AgentID != "" && strings.HasPrefix(event.To, "user:")
}

// eventsAfter is where a project's events feed resumes: -1 when the hub never read it. An error ends the feed, which the link opens again.
func (h *Hub) eventsAfter(project string) (int, error) {
	seq, err := h.store.EventCursor(context.Background(), project)
	if err != nil {
		h.log.Warn("read how far the events were read", "project", project, "err", err)
	}
	return seq, err
}
