// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// The inbox is where a user answers what agents ask them, in every project they see: the requests and questions addressed to them that are
// open. The archive is the ones resolved, wherever that happened: in the inbox, in its chat, or by the agent closing it. Both come from the
// messages the hub keeps (messages.go); a notification, when the user turned them on, only tells them. An agent that waits on a person in
// its chat (its activity is blocked: its harness asked a question or a permission there) is in the inbox of who it works for in the end (its principal) too, as long as it
// waits: the question stays in the chat, and the hub knows only that it waits, and since when.

// inboxLimit is the most an inbox, or its archive, lists.
const inboxLimit = 200

// ErrResolved is an answer to what is resolved already.
var ErrResolved = errors.New("it is resolved already")

// ErrNotAChoice is a choice the message did not offer.
var ErrNotAChoice = errors.New("not one of the choices")

// InboxItem is a request or question an agent sent the user, as their inbox shows it.
type InboxItem struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	ProjectName string `json:"projectName"`
	// Agent is who asked, by its id, and AgentName its name; Activity and Status are where it stands now, when the hub knows.
	Agent     string    `json:"agent"`
	AgentName string    `json:"agentName"`
	Activity  string    `json:"activity,omitempty"`
	Status    string    `json:"status,omitempty"`
	Kind      string    `json:"kind"` // request, question, or chat: the agent waits on the user in its chat since Time
	Subject   string    `json:"subject"`
	Text      string    `json:"text"`
	Choices   []string  `json:"choices,omitempty"`
	Time      time.Time `json:"time"`
	// Re is the subject of the user's own request it is part of, when it is.
	Re string `json:"re,omitempty"`
	// Resolved, Outcome, Answer and AnsweredBy are, in the archive, when it was resolved, how, the resolution's text and who sent it, in
	// words (the agent's name when it closed it itself).
	Resolved   *time.Time `json:"resolved,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	AnsweredBy string     `json:"answeredBy,omitempty"`
	// Job is the job request a kind "job" card waits to approve or deny (#367).
	Job *JobView `json:"job,omitempty"`
}

// Inbox lists what agents asked the user and is open, newest first, or with archived, what was resolved. Only what agents of the projects
// the user sees now asked is listed.
func (h *Hub) Inbox(ctx context.Context, user store.User, archived bool) ([]InboxItem, error) {
	list, err := h.store.Inbox(ctx, rbac.Actor(user.ID), archived, inboxLimit)
	if err != nil {
		return nil, err
	}
	projects := map[string]*store.Registration{} // by id: nil when the user does not see it
	out := []InboxItem{}
	for _, m := range list {
		agent := agentIDOf(m.From)
		reg, seen := projects[m.Project]
		if !seen {
			reg = h.seenProject(ctx, user, m.Project)
			projects[m.Project] = reg
		}
		if reg == nil {
			continue
		}
		item := InboxItem{ID: m.ID, Project: m.Project, ProjectName: reg.Name, Agent: agent, AgentName: h.agentName(ctx, m.Project, agent), Kind: m.Kind, Subject: m.Subject, Text: m.Text,
			Choices: m.Choices, Time: m.At, Re: m.ReSubject}
		shown, _ := h.overlay(*reg, h.heldOf(*reg))
		if i := slices.IndexFunc(shown.Agents, func(a links.Agent) bool { return a.ID == agent }); i >= 0 {
			item.Activity, item.Status = shown.Agents[i].Activity, shown.Agents[i].Status
		}
		if !m.ResolvedAt.IsZero() {
			at := m.ResolvedAt
			item.Resolved, item.Outcome, item.Answer = &at, m.Outcome, m.Answer
			if m.AnsweredBy != "" {
				item.AnsweredBy = h.addressName(ctx, m.Project, m.AnsweredBy)
			}
		}
		out = append(out, item)
	}
	if archived {
		return out, nil
	}
	waits, err := h.chatWaits(ctx, user)
	if err != nil {
		return nil, err
	}
	out = append(out, waits...)
	jobs, err := h.jobWaits(ctx, user)
	if err != nil {
		return nil, err
	}
	out = append(out, jobs...)
	slices.SortStableFunc(out, func(a, b InboxItem) int { return b.Time.Compare(a.Time) })
	return out, nil
}

// chatWaits lists the agents working for the user that wait on them in their chat, in every project they see.
func (h *Hub) chatWaits(ctx context.Context, user store.User) ([]InboxItem, error) {
	regs, err := h.store.ApprovedProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := []InboxItem{}
	for _, reg := range regs {
		shown, _ := h.overlay(reg, h.heldOf(reg))
		var waits []InboxItem
		for _, a := range shown.Agents {
			if waitsInChat(a, user) {
				waits = append(waits, InboxItem{ID: reg.ID + "/" + a.ID, Project: reg.ID, ProjectName: reg.Name, Agent: a.ID, AgentName: a.Name, Activity: a.Activity,
					Status: a.Status, Kind: "chat", Time: cmp.Or(h.feeds.changed(reg.ID, a.ID), time.Now())})
			}
		}
		if len(waits) > 0 && h.seenProject(ctx, user, reg.ID) != nil {
			out = append(out, waits...)
		}
	}
	return out, nil
}

// waitsInChat says an agent that works for the user in the end (its principal) waits on them in its chat.
func waitsInChat(a links.Agent, user store.User) bool {
	return a.Activity == "blocked" && a.Owner() == rbac.Actor(user.ID)
}

// InboxOpen counts what is open in the user's inbox, the agents waiting on them in their chat included: the Sidebar's badge.
func (h *Hub) InboxOpen(ctx context.Context, user store.User) (int, error) {
	counts, err := h.store.InboxOpen(ctx, rbac.Actor(user.ID))
	if err != nil {
		return 0, err
	}
	n := 0
	for project, count := range counts {
		if h.seenProject(ctx, user, project) != nil {
			n += count
		}
	}
	waits, err := h.chatWaits(ctx, user)
	if err != nil {
		return 0, err
	}
	jobs, err := h.jobWaits(ctx, user)
	return n + len(waits) + len(jobs), err
}

// seenProject is a project the user sees, nil when they do not.
func (h *Hub) seenProject(ctx context.Context, user store.User, project string) *store.Registration {
	if _, err := h.access(ctx, user, project); err != nil {
		return nil
	}
	reg, err := h.registration(ctx, project)
	if err != nil {
		return nil
	}
	return &reg
}

// InboxAnswer is how the user answers from the inbox: a text and an outcome (done when empty), or one of the choices, which is the text with
// outcome done.
type InboxAnswer struct {
	Text    string `json:"text"`
	Outcome string `json:"outcome"`
	Choice  string `json:"choice"`
}

// Answer resolves a request or question an agent sent the user, from their inbox, with Via "web".
func (h *Hub) Answer(ctx context.Context, user store.User, project, id string, a InboxAnswer) error {
	m, err := h.store.MessageOf(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && (m.To != rbac.Actor(user.ID) || !strings.HasPrefix(m.From, "agent:") ||
		m.Kind != "request" && m.Kind != "question") {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !m.ResolvedAt.IsZero() {
		return ErrResolved
	}
	if a.Choice != "" {
		if !slices.Contains(m.Choices, a.Choice) {
			return ErrNotAChoice
		}
		a.Text, a.Outcome = a.Choice, "done"
	}
	if a.Outcome == "" {
		a.Outcome = "done"
	}
	_, err = h.deliverAs(ctx, user, project, agentIDOf(m.From), Inbound{Via: "web", Answer: id, Text: a.Text, Outcome: a.Outcome})
	return err
}
