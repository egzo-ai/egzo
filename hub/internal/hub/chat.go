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
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

// Chat is what the hub does for the chat bridges (docs/hub-bridges.md): a user talks to an agent, and answers what the agent asks them,
// through a bridge. The hub is the broker: what agents say to users waits in the outbox, which bridges read from where they are. The hub is the second check on every message: the bridge vetted the platform's side, and the hub checks the person.
// A message it refuses is dropped and audited, and nobody is told: the bridge gets an error, never something to show.

// Inbound is a message for an agent from a person on a chat platform, as a bridge hands it over. Via names the bridge, and Account
// the person's chat account there: the hub knows whose it is (bridgeaccounts.go), and a bridge never names a hub user. The inbox hands over
// answers the same way, with Via "web" and no account.
type Inbound struct {
	Via     string
	Account string
	Subject string // a platform's subject line, if it has one: "" takes the start of the text's first line
	Text    string
	// Key is the platform's id for the message, or for the answer (a click, a reply): the same key is the same message. The hub puts the
	// bridge's name before it, so two bridges' ids never meet.
	Key       string
	Interrupt bool
	// Answer is the id of the question, or request, this answers; empty for a new message.
	Answer  string
	Outcome string // with Answer: done, declined or failed; "" is done
}

// ErrAnsweredAlready is Deliver's answer to a person answering again what they already answered: nothing changed. Telling them so
// says nothing they do not know.
var ErrAnsweredAlready = errors.New("you already answered that")

// Deliver checks an inbound message from a bridge and hands it to the agent's project, as the person whose chat account it came from. It
// returns the id of the message the agent gets; an answer has none.
func (h *Hub) Deliver(ctx context.Context, project, agent string, in Inbound) (string, error) {
	refuse := func(why string) (string, error) {
		h.record(ctx, store.AuditEntry{Actor: in.Via + ":" + in.Account, Action: action(in), Project: project, Agent: agent, Detail: fmt.Sprintf("refused, via %s: %s", in.Via, why)})
		return "", ErrForbidden
	}
	account, err := h.store.BridgeAccountOf(ctx, in.Via, in.Account)
	if err != nil {
		return refuse("a chat account nobody linked")
	}
	user, err := h.store.User(ctx, account.UserID)
	if err != nil {
		return refuse("no such user")
	}
	if in.Key != "" {
		in.Key = in.Via + ":" + in.Key
	}
	return h.deliverAs(ctx, user, project, agent, in)
}

func action(in Inbound) string {
	if in.Answer != "" {
		return "agent.answer"
	}
	return "agent.message"
}

// deliverAs is a user's message, or answer, to an agent, wherever it came from (in.Via: a bridge, or "web" for the inbox): it checks that
// they are enabled and may chat with the agent, hands it to the project, and audits it either way.
func (h *Hub) deliverAs(ctx context.Context, user store.User, project, agent string, in Inbound) (string, error) {
	refuse := func(err error, why string) (string, error) {
		h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: action(in), Project: project, Agent: agent, Detail: fmt.Sprintf("refused, via %s: %s", in.Via, why)})
		return "", err
	}
	if user.Disabled() {
		return refuse(ErrForbidden, "the user is disabled")
	}
	role, err := h.access(ctx, user, project)
	if err != nil {
		return refuse(err, "no role on the project")
	}
	creator, err := h.creatorOf(ctx, project, agent)
	if err != nil {
		return refuse(err, "no such agent, or the project is offline")
	}
	if !rbac.Can(user.Subject(), role, rbac.Chat, creator) {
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
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: action(in), Project: project, Agent: agent, Detail: detail, Allowed: true})
	return id, nil
}

// BridgeEvent is one entry of what bridges read: a message between an agent and a user, or a change a bridge acts on.
type BridgeEvent struct {
	Seq  int64     `json:"seq"` // its place in the outbox: a bridge resumes after the last one it handled
	Time time.Time `json:"time"`
	// Type is "message", or a change: "agent.removed", "project.removed", "account.linked", "account.unlinked", "user.disabled",
	// "role.changed".
	Type    string `json:"type"`
	Project string `json:"project,omitempty"`
	Agent   string `json:"agent,omitempty"`
	// A message's.
	ID      string   `json:"id,omitempty"`
	From    string   `json:"from,omitempty"` // agent:<name> or user:<id>
	To      string   `json:"to,omitempty"`
	Kind    string   `json:"kind,omitempty"` // request, question, resolution, update
	Re      string   `json:"re,omitempty"`
	Subject string   `json:"subject,omitempty"`
	Text    string   `json:"text,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Outcome string   `json:"outcome,omitempty"`
	// A message to a user: the bridge that carries it, and the person's account there. A change's: the user it is about, and the account
	// linked or unlinked.
	User    string `json:"user,omitempty"`
	Bridge  string `json:"bridge,omitempty"`
	Account string `json:"account,omitempty"`
}

// Changes a bridge hears of.
const (
	EventMessage         = "message"
	EventAgentRemoved    = "agent.removed"
	EventProjectRemoved  = "project.removed"
	EventAccountLinked   = "account.linked"
	EventAccountUnlinked = "account.unlinked"
	EventUserDisabled    = "user.disabled"
	EventRoleChanged     = "role.changed"
)

// outboxRetention is how long the outbox keeps a message: a bridge away for longer misses it.
const outboxRetention = 7 * 24 * time.Hour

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

// handleEvent is one event of a project's events feed. What an agent and a user said to each other goes in the outbox for the bridges, and
// the cursor moves past the event in the same step. A message to a user goes to one bridge: the one of the account they linked last, and to
// none when they linked none. To someone who may not hear from the project, it is not kept, and the agent is told. Every message, whoever
// sent it, is also kept as the project's record (messages), which is also each user's inbox, and a resolution marks what it resolved. An
// error is an event that was not kept: the feed must not go past it.
func (h *Hub) handleEvent(ctx context.Context, project string, event links.Event) error {
	jobEvent := strings.HasPrefix(event.Type, "job.")
	if jobEvent && h.usesJobs(project) {
		if err := h.handleJobEvent(ctx, project, event); err != nil {
			return err
		}
	}
	var body []byte
	// a link without messages, or whose project turned them off, has no way back for an undelivered notice, and what its agents say goes
	// to no bridge: it is kept as the record all the same
	keep := forUsers(event) && h.usesMessages(project)
	var bridge, account string
	if keep {
		var err error
		if keep, err = h.mayReceive(ctx, project, event); err != nil {
			return err
		}
		if !keep {
			h.notDelivered(project, event)
		}
	}
	if user, ok := strings.CutPrefix(event.To, "user:"); keep && ok {
		a, err := h.store.LatestBridgeAccount(ctx, user)
		switch {
		case errors.Is(err, store.ErrNotFound):
			keep = false // no bridge carries it: it waits in the person's inbox
		case err != nil:
			return err
		default:
			bridge, account = a.Bridge, a.ExternalID
		}
	}
	if keep {
		body, _ = json.Marshal(BridgeEvent{Type: EventMessage, Time: event.Time, Project: project, Agent: event.Agent, ID: event.ID, From: event.Actor, To: event.To,
			Kind: event.Kind, Re: event.Re, Subject: event.Subject, Text: event.Text, Choices: event.Choices, Outcome: event.Outcome, Bridge: bridge, Account: account})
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
	// what an agent did to the project's agents, through the link: the hub records it, it did not approve it (the template's spawns: did)
	audited := agentOperation[event.Type] && strings.HasPrefix(event.Actor, "agent:")
	if audited {
		if err := h.store.Audit(ctx, store.AuditEntry{Actor: event.Actor, Action: event.Type, Project: project, Agent: event.Agent, Detail: event.Text,
			Allowed: true}); err != nil {
			return err
		}
	}
	if body == nil && event.Type != "start" && !audited && !jobEvent && !h.cursorDue(project) {
		return nil
	}
	seq, err := h.store.RecordEvent(ctx, project, event.Seq, event.Agent, body, event.Time)
	if err != nil {
		return err
	}
	h.cursorMoved(project)
	if seq != 0 {
		h.outboxChanged()
	}
	return nil
}

// pushForMessageEvent notifies a user when an agent's request or question enters their inbox: never updates or resolutions, and
// never a message addressed to somebody else or a user who may not hear from the project.
func (h *Hub) pushForMessageEvent(ctx context.Context, project string, event links.Event) {
	if event.Kind != "request" && event.Kind != "question" || !strings.HasPrefix(event.Actor, "agent:") {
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
// on the project hears from it. What a user said came through Deliver, which checked them. An error is not knowing: the event is not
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

// forUsers reports whether an event is a message one end of which is a hub user.
func forUsers(event links.Event) bool {
	return event.Type == "message" && event.Agent != "" && (strings.HasPrefix(event.To, "user:") || strings.HasPrefix(event.Actor, "user:"))
}

func (h *Hub) outboxChanged() {
	h.outboxMu.Lock()
	defer h.outboxMu.Unlock()
	close(h.outboxWake)
	h.outboxWake = make(chan struct{})
}

// Outbox lists what bridges read, after seq, at most limit messages, and a channel that closes when there is more. A negative seq is the end
// of the outbox: only what comes next. A seq past the end is a hub whose database was made anew: all of it is new to the bridge.
func (h *Hub) Outbox(ctx context.Context, after int64, limit int) ([]BridgeEvent, int64, <-chan struct{}, error) {
	h.outboxMu.Lock()
	wake := h.outboxWake
	h.outboxMu.Unlock()
	last, err := h.store.OutboxLast(ctx)
	if err != nil {
		return nil, after, wake, err
	}
	switch {
	case after < 0:
		after = last
	case after > last:
		after = 0
	}
	entries, err := h.store.OutboxAfter(ctx, after, limit)
	if err != nil {
		return nil, after, wake, err
	}
	out := make([]BridgeEvent, 0, len(entries))
	for _, e := range entries {
		var m BridgeEvent
		if json.Unmarshal(e.Body, &m) == nil {
			m.Seq = e.Seq
			out = append(out, m)
		}
		after = e.Seq
	}
	return out, after, wake, nil
}

// change puts a change in the outbox for the bridges.
func (h *Hub) change(ctx context.Context, e BridgeEvent) {
	e.Time = time.Now().UTC()
	body, _ := json.Marshal(e)
	// Kept apart from the project's row: a project that is forgotten takes its messages with it, never what says it was forgotten.
	if _, err := h.store.AddOutbox(context.WithoutCancel(ctx), "", e.Agent, body, e.Time); err != nil {
		h.log.Error("a change was not told to the bridges", "type", e.Type, "err", err)
		return
	}
	h.outboxChanged()
}

// eventsAfter is where a project's events feed resumes: -1 when the hub never read it. An error ends the feed, which the link opens again.
func (h *Hub) eventsAfter(project string) (int, error) {
	seq, err := h.store.EventCursor(context.Background(), project)
	if err != nil {
		h.log.Warn("read how far the events were read", "project", project, "err", err)
	}
	return seq, err
}
