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
	"github.com/egzo-ai/egzo/internal/hublink"
)

// The inbox is where a user answers what agents ask them and sees what agents reply to their own requests, in every project they see:
// the requests and questions addressed to them that are open, and the replies and progress updates on requests they sent until they
// archive them. The archive is what was resolved or archived, wherever that happened: in the inbox, in its chat, or by the agent closing
// it. All come from the messages the hub keeps (messages.go); a notification, when the user turned it on, only tells them. An agent that
// waits on a person in its chat (its activity is blocked: its harness asked a question or a permission there) is in the inbox of who it
// works for in the end (its principal) too, as long as it waits: the question stays in the chat, and the hub knows only that it waits,
// and since when.

// inboxLimit is the most an inbox, or its archive, lists.
const inboxLimit = 200

// ErrResolved is an answer to what is resolved already.
var ErrResolved = errors.New("it is resolved already")

// ErrNotAChoice is a choice the message did not offer.
var ErrNotAChoice = errors.New("not one of the choices")

// InboxItem is an inbox message to the user: a request or question an agent sent them, an agent's reply or update on their own
// request, or a chat/job card, as their inbox shows it.
type InboxItem struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	ProjectName string `json:"projectName"`
	// Agent is who asked or replied, by its id, and AgentName its name; Activity and Status are where it stands now, when the hub knows.
	Agent     string    `json:"agent"`
	AgentName string    `json:"agentName"`
	Activity  string    `json:"activity,omitempty"`
	Status    string    `json:"status,omitempty"`
	Kind      string    `json:"kind"` // request, question, reply, update, chat or job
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
	// Archived is when the user archived it from their inbox: a reply or update, or a request/question archived without answering the agent.
	Archived *time.Time `json:"archived,omitempty"`
	// Job is the job request a kind "job" card waits to approve or deny (#367).
	Job *JobView `json:"job,omitempty"`
}

// inboxItem builds the item for one stored message of the user's inbox.
func (h *Hub) inboxItem(ctx context.Context, project *store.Registration, m store.Inboxed) InboxItem {
	agentAddr := m.From
	if agentIDOf(agentAddr) == "" && agentIDOf(m.AgentAddress) != "" {
		agentAddr = m.AgentAddress
	}
	agent := agentIDOf(agentAddr)
	item := InboxItem{ID: m.ID, Project: m.Project, ProjectName: project.Name, Agent: agent, AgentName: h.agentName(ctx, m.Project, agent), Kind: m.Kind, Subject: m.Subject, Text: m.Text,
		Choices: m.Choices, Time: m.At, Re: m.ReSubject, Outcome: m.Outcome}
	if item.Kind == "resolution" {
		item.Kind = "reply"
	}
	shown, _ := h.overlay(*project, h.heldOf(*project))
	if i := slices.IndexFunc(shown.Agents, func(a links.Agent) bool { return a.ID == agent }); i >= 0 {
		item.Activity, item.Status = shown.Agents[i].Activity, shown.Agents[i].Status
	}
	if !m.ResolvedAt.IsZero() {
		at := m.ResolvedAt
		item.Resolved, item.Answer = &at, m.Answer
		if m.AnsweredBy != "" {
			item.AnsweredBy = h.addressName(ctx, m.Project, m.AnsweredBy)
		}
	}
	if !m.ArchivedAt.IsZero() {
		at := m.ArchivedAt
		item.Archived = &at
	}
	return item
}

// Inbox lists what is waiting for the user, newest first, or with archived, what was resolved or archived. Only what agents of the
// projects the user sees now sent is listed. In the open inbox are the requests and questions agents asked the user, the replies and
// updates agents sent on the user's own requests until the user archives them, agents waiting in their chat, and pending jobs. A reply
// or update stays until Archived, so a person does not have to find it in the agent's activity.
func (h *Hub) Inbox(ctx context.Context, user store.User, archived bool) ([]InboxItem, error) {
	list, err := h.store.Inbox(ctx, rbac.Actor(user.ID), archived, inboxLimit)
	if err != nil {
		return nil, err
	}
	replies, err := h.store.InboxReplies(ctx, rbac.Actor(user.ID), archived, inboxLimit)
	if err != nil {
		return nil, err
	}
	projects := map[string]*store.Registration{} // by id: nil when the user does not see it
	projectOf := func(id string) *store.Registration {
		reg, seen := projects[id]
		if !seen {
			reg = h.seenProject(ctx, user, id)
			projects[id] = reg
		}
		return reg
	}
	when := func(i InboxItem) time.Time {
		switch {
		case i.Resolved != nil:
			return *i.Resolved
		case i.Archived != nil:
			return *i.Archived
		default:
			return i.Time
		}
	}
	if archived {
		out := []InboxItem{}
		appendStore := func(list []store.Inboxed) {
			for _, m := range list {
				if reg := projectOf(m.Project); reg != nil {
					out = append(out, h.inboxItem(ctx, reg, m))
				}
			}
		}
		appendStore(list)
		appendStore(replies)
		slices.SortStableFunc(out, func(a, b InboxItem) int { return when(b).Compare(when(a)) })
		if len(out) > inboxLimit {
			out = out[:inboxLimit]
		}
		return out, nil
	}
	// Everything waiting for an answer stays in the open inbox; replies and updates fill what is left of the limit.
	out := []InboxItem{}
	for _, m := range list {
		if reg := projectOf(m.Project); reg != nil {
			out = append(out, h.inboxItem(ctx, reg, m))
		}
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
	remaining := max(inboxLimit-len(out), 0)
	for _, m := range replies {
		if remaining == 0 {
			break
		}
		reg := projectOf(m.Project)
		if reg == nil {
			continue
		}
		out = append(out, h.inboxItem(ctx, reg, m))
		remaining--
	}
	slices.SortStableFunc(out, func(a, b InboxItem) int { return when(b).Compare(when(a)) })
	return out, nil
}

// ArchiveInboxMessage takes a message out of the user's inbox and into their archive without answering the agent. A request or question
// an agent sent the user can always be archived, even when the agent is gone or the project is offline; the project's control sidecar is
// told when it can be, so the agent still lists the message, marked archived, and is not notified. An agent's reply or update on the
// user's own request is archived the same way, without a resolution.
func (h *Hub) ArchiveInboxMessage(ctx context.Context, user store.User, project, id string) error {
	if _, err := h.access(ctx, user, project); err != nil {
		return err
	}
	m, err := h.store.MessageOf(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if m.To != rbac.Actor(user.ID) {
		return ErrNotFound
	}
	agentAddr := m.From
	switch m.Kind {
	case "request", "question":
		if agentIDOf(m.From) == "" {
			return ErrNotFound
		}
	case "resolution", "update":
		operatorFailure := m.From == "operator" && m.Kind == "resolution"
		if agentIDOf(m.From) == "" && !operatorFailure {
			return ErrNotFound
		}
		parent, err := h.store.MessageOf(ctx, project, m.Re)
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if parent.From != m.To || (parent.Kind != "request" && parent.Kind != "question") {
			return ErrNotFound
		}
		if agentIDOf(agentAddr) == "" {
			agentAddr = parent.To
		}
		if agentIDOf(agentAddr) == "" {
			return ErrNotFound
		}
	default:
		return ErrNotFound
	}
	at := time.Now().UTC()
	if err := h.store.ArchiveMessage(ctx, project, id, at); err != nil {
		return err
	}
	actor := rbac.Actor(user.ID)
	h.record(ctx, store.AuditEntry{Actor: actor, Action: "inbox.archive", Project: project, AgentID: agentIDOf(agentAddr), Detail: id, Allowed: true})
	if agentIDOf(agentAddr) != "" {
		if err := h.store.QueueArchiveSync(ctx, project, id, actor, at); err != nil {
			return err
		}
		go h.syncArchive(project, id, actor)
	}
	return nil
}

// archiveOnProject tells the project's control sidecar that one of its user's inbox messages was archived, so its agent still lists the
// message with archived: true and nothing is announced. synced says control accepted it (or no longer has the message, which the link
// answers as success); askable is false when the link is offline, not served, without messages, or the call timed out, so a sync stops
// and leaves the rest for later. A refusal for this message alone keeps askable true, so the caller moves on to the next archive.
func (h *Hub) archiveOnProject(project, id, actor string) (synced, askable bool) {
	c := h.connected(project)
	if c == nil || !c.served.Load() || !c.uses(hublink.FeatureMessages) {
		return false, false
	}
	archiveCtx, cancel := context.WithTimeout(context.Background(), readLimit)
	defer cancel()
	if err := h.call(archiveCtx, project, func(ctx context.Context, e links.Engine) error { return e.Archive(ctx, id, actor) }); err != nil {
		h.log.Warn("tell a project that a message was archived", "project", project, "message", id, "err", err)
		var offline OfflineError
		if errors.As(err, &offline) || archiveCtx.Err() != nil {
			return false, false
		}
		return false, true
	}
	return true, true
}

// syncArchive tries to tell the project about one archive now; until it succeeds the archive stays queued and is sent when the link
// next connects. A refusal control no longer has is answered as success by the link, so its row leaves the queue.
func (h *Hub) syncArchive(project, id, actor string) {
	synced, _ := h.archiveOnProject(project, id, actor)
	if !synced {
		return
	}
	if err := h.store.DeleteArchiveSync(context.Background(), project, id); err != nil {
		h.log.Warn("forget a synced inbox archive", "project", project, "message", id, "err", err)
	}
}

// syncPendingArchives sends the project's queued archives now that its link is connected, in batches paged by (at, id). A refusal for
// one message does not stop the ones behind it; it stays queued unless the link answered that control no longer has it, and the cursor
// moves past it so a later reconnect tries it again without blocking the rest. Only a link that cannot be asked (offline, without
// messages, or one whose call timed out) stops the pass.
func (h *Hub) syncPendingArchives(project string) {
	var afterAt time.Time
	afterID := ""
	for {
		pending, err := h.store.PendingArchivesAfter(context.Background(), project, afterAt, afterID, 100)
		if err != nil {
			h.log.Warn("read the archives to sync", "project", project, "err", err)
			return
		}
		if len(pending) == 0 {
			return
		}
		for _, p := range pending {
			afterAt, afterID = p.At, p.ID
			synced, askable := h.archiveOnProject(project, p.ID, p.Actor)
			if synced {
				if err := h.store.DeleteArchiveSync(context.Background(), project, p.ID); err != nil {
					h.log.Warn("forget a synced inbox archive", "project", project, "message", p.ID, "err", err)
					return
				}
			}
			if !askable {
				return
			}
		}
		if len(pending) < 100 {
			return
		}
	}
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
