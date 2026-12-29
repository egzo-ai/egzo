// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egzo-ai/egzo/internal/names"
)

// Message kinds.
const (
	kindRequest    = "request"    // something one party asks another to do
	kindQuestion   = "question"   // an agent asks the sender of a request something
	kindResolution = "resolution" // what resolve sends back: a result, or the answer to a question
	kindUpdate     = "update"     // progress on a request
)

// Message states. A request or question goes queued, announced, fetched, resolved. A resolution or
// update is announced like a message and closed once fetched.
const (
	stateQueued      = "queued"
	stateAnnounced   = "announced"
	stateFetched     = "fetched"
	stateResolved    = "resolved"
	stateUnconfirmed = "unconfirmed"
)

// Limits: a loop between agents is easy to start.
const (
	maxOpenPerRecipient = 20
	maxOpenPerSender    = 5 // of an agent's maxOpenPerRecipient: one sender cannot take all of them
	maxThreadDepth      = 8
	maxSendsPerMinute   = 30
	maxAnnouncements    = 3
	maxChoices          = 10
	maxChoiceLength     = 200
)

// Budgets: what an agent may do per unit of time with the verbs that write to the log. A budget is a
// token bucket, `burst` tokens that refill at `perSecond`, so ordinary use never notices it.
var budgets = map[string]struct {
	burst     float64
	perSecond float64
}{
	"state":  {200, 50},
	"status": {20, 1},
	"expose": {64, 1},
	"update": {30, 0.5},
}

type bucket struct {
	tokens float64
	last   time.Time
}

// takeBudget spends one token of an agent's budget for a class of verb, or says there is none.
func (s *server) takeBudget(agent, class string, now time.Time) bool {
	budget, ok := budgets[class]
	if !ok {
		return true
	}
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.buckets == nil {
		s.buckets = map[string]*bucket{}
	}
	key := agent + "\x00" + class
	b := s.buckets[key]
	if b == nil {
		b = &bucket{tokens: budget.burst, last: now}
		s.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(budget.burst, b.tokens+elapsed*budget.perSecond)
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func tooMany(what string) *apiError {
	return &apiError{http.StatusTooManyRequests, "too many " + what + " too fast: wait a little"}
}

var outcomes = map[string]bool{"done": true, "declined": true, "failed": true}

// Message is one message and where it stands, derived from the log.
type Message struct {
	ID   string `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
	// FromID and ToID are filled when an agent reads a message: the stored agent address's instance id, while From and To show
	// the live agent's name for display.
	FromID string `json:"from_id,omitempty"`
	ToID   string `json:"to_id,omitempty"`
	Kind   string `json:"kind"`
	// Subject is one short line a person reads without opening the message: the sender's, the start of its text's first line when it
	// gave none, or "Re: " and the subject of the request it answers.
	Subject string `json:"subject"`
	Text    string `json:"text"`
	Re      string `json:"re,omitempty"`
	// ReKind is, for a resolution, the kind of the message it closes (request or question), and On, for the answer to a
	// question, the request the question was asked about: the reader knows an answer from a result.
	ReKind  string    `json:"re_kind,omitempty"`
	On      string    `json:"on,omitempty"`
	State   string    `json:"state"`
	Outcome string    `json:"outcome,omitempty"`
	Choices []string  `json:"choices,omitempty"`
	Time    time.Time `json:"time"`
	Hops    int       `json:"-"`
	Notice  string    `json:"-"` // which notice from egzo it is: noticeAccess, noticeUndelivered, noticeOperation or noticeJob
	// ResolvedBy and Resolution are, for a resolved request or question, who closed it and the resolution they sent.
	ResolvedBy string `json:"-"`
	Resolution string `json:"-"`
	// Archived is set when one of the hub's users archived a message an agent sent them, without answering it. The message stays
	// listable and is not resolved; archive sends no resolution and announces nothing to the agent.
	Archived bool      `json:"archived,omitempty"`
	Attempts int       `json:"-"`
	Deadline time.Time `json:"-"`
}

// messageData is what a `message` event carries besides its text.
type messageData struct {
	To      string   `json:"to"`
	Kind    string   `json:"kind"`
	Subject string   `json:"subject,omitempty"`
	Re      string   `json:"re,omitempty"`
	Hops    int      `json:"hops"`
	Outcome string   `json:"outcome,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Key     string   `json:"key,omitempty"` // the sender's id for it: the same key from the same sender is the same message
	Notice  string   `json:"notice,omitempty"`
}

// keyed is the index of what senders gave a key: sender and key -> message id.
func keyed(from, key string) string { return from + "\x00" + key }

// terminal reports whether nothing will ever be done with a message again: it is resolved, or it is a
// reply or an update that has been read.
func terminal(m *Message) bool {
	return m.State == stateResolved || ((m.Kind == kindResolution || m.Kind == kindUpdate) && m.State == stateFetched)
}

// setState moves a message to a state and keeps the counters of what each agent owes in step: the
// requests it fetched and has not resolved, and the questions it asked that nobody answered.
func (s *store) setState(m *Message, state string) {
	old := m.State
	m.State = state
	if agent := agentOf(m.To); agent != "" && (m.Kind == kindRequest || m.Kind == kindQuestion) {
		if old == stateFetched && state != stateFetched {
			s.open[agent]--
		}
		if old != stateFetched && state == stateFetched {
			s.open[agent]++
		}
	}
	if agent := agentOf(m.From); agent != "" && m.Kind == kindQuestion && old != stateResolved && state == stateResolved && !m.Archived {
		s.waiting[agent]--
	}
}

// index folds one event into the message view. It runs under the store's lock.
func (s *store) index(event Event) {
	switch event.Type {
	case "message":
		var data messageData
		if json.Unmarshal(event.Data, &data) != nil || event.ID == "" {
			return
		}
		m := &Message{
			ID: event.ID, From: event.Actor, To: data.To, Kind: data.Kind, Subject: cmp.Or(data.Subject, subjectOf(event.Text)), Text: event.Text, Re: data.Re,
			State: stateQueued, Outcome: data.Outcome, Choices: data.Choices, Time: event.Time, Hops: data.Hops, Notice: data.Notice,
		}
		if closed := s.messages[data.Re]; data.Kind == kindResolution && closed != nil {
			m.ReKind = closed.Kind
			if closed.Kind == kindQuestion {
				m.On = closed.Re
			}
		}
		s.messages[event.ID] = m
		s.order = append(s.order, event.ID)
		if data.Key != "" {
			s.keys[keyed(event.Actor, data.Key)] = event.ID
		}
		if from := agentOf(event.Actor); from != "" && data.Kind == kindQuestion {
			s.waiting[from]++
		}
		s.byAddress[data.To] = append(s.byAddress[data.To], event.ID)
		if event.Actor != data.To {
			s.byAddress[event.Actor] = append(s.byAddress[event.Actor], event.ID)
		}
	case "status":
		entry := s.latest[event.AgentID]
		entry.ID, entry.Name, entry.Status, entry.Updated = event.AgentID, event.AgentName, event.Text, event.Time
		s.latest[event.AgentID] = entry
	case "activity":
		entry := s.latest[event.AgentID]
		entry.ID, entry.Name, entry.Activity = event.AgentID, event.AgentName, event.Text
		var data activityData
		_ = json.Unmarshal(event.Data, &data) // most activities have none
		entry.BackgroundTasks = data.BackgroundTasks
		if entry.Updated.Before(event.Time) {
			entry.Updated = event.Time
		}
		s.latest[event.AgentID] = entry
	case "retired":
		delete(s.latest, event.AgentID)
		delete(s.pending, event.AgentID)
	case "interrupt":
		s.pending[event.AgentID] = true
	case "interrupted":
		delete(s.pending, event.AgentID)
	case "announced":
		// An announcement that lost the race with the fetch must not undo it.
		if m := s.messages[event.ID]; m != nil && m.State != stateResolved && m.State != stateFetched {
			var data struct {
				Attempt    int   `json:"attempt"`
				DeadlineMs int64 `json:"deadline_ms"`
			}
			_ = json.Unmarshal(event.Data, &data) // our own log: a field it lacks stays zero
			s.setState(m, stateAnnounced)
			m.Attempts = data.Attempt
			m.Deadline = time.UnixMilli(data.DeadlineMs)
			s.announced[event.ID] = true
		}
	case "fetched":
		if m := s.messages[event.ID]; m != nil && m.State != stateResolved {
			s.setState(m, stateFetched)
			delete(s.announced, event.ID)
		}
	case "unconfirmed":
		if m := s.messages[event.ID]; m != nil && m.State == stateAnnounced {
			s.setState(m, stateUnconfirmed)
			delete(s.announced, event.ID)
		}
	case "archived":
		if m := s.messages[event.ID]; m != nil && !m.Archived {
			m.Archived = true
			if agent := agentOf(m.From); agent != "" && m.Kind == kindQuestion && m.State != stateResolved {
				s.waiting[agent]--
			}
		}
	case "resolved":
		if m := s.messages[event.ID]; m != nil {
			s.setState(m, stateResolved)
			delete(s.announced, event.ID)
			var data struct {
				Outcome    string `json:"outcome"`
				Resolution string `json:"resolution"`
			}
			_ = json.Unmarshal(event.Data, &data) // our own log: a field it lacks stays empty
			m.Outcome, m.ResolvedBy, m.Resolution = data.Outcome, event.Actor, data.Resolution
		}
	}
}

// replyUnread reports whether a resolved request's reply to its sender was not read yet: its sender still sees it under sent. It runs under
// the store's lock.
func (s *store) replyUnread(m *Message) bool {
	if m.State != stateResolved || m.Resolution == "" {
		return false
	}
	reply := s.messages[m.Resolution]
	return reply != nil && reply.To == m.From && reply.State != stateFetched
}

// message returns a copy of one message.
func (s *store) message(id string) (Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.messages[id]
	if m == nil {
		return Message{}, false
	}
	return *m, true
}

// latestUpdate reports whether m is the newest update for its request and recipient.
func (s *store) latestUpdate(m Message) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.order) - 1; i >= 0; i-- {
		u := s.messages[s.order[i]]
		if u != nil && u.Kind == kindUpdate && u.Re == m.Re && u.To == m.To {
			return u.ID == m.ID
		}
	}
	return false
}

// selectMessages returns copies of the messages that match, oldest first.
func (s *store) selectMessages(match func(Message) bool) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Message{}
	for _, id := range s.order {
		if m := *s.messages[id]; match(m) {
			out = append(out, m)
		}
	}
	return out
}

// messagesOf returns copies of the messages an address sent or received that are not finished and
// match, oldest first. It looks only at that address's own open messages, not at the whole history.
func (s *store) messagesOf(address string, match func(Message) bool) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Message{}
	live := s.byAddress[address][:0]
	for _, id := range s.byAddress[address] {
		m := s.messages[id]
		if terminal(m) && !s.replyUnread(m) {
			continue // nothing asks about it any more: forget it here, so the list stays as long as what is open
		}
		live = append(live, id)
		if match(*m) {
			out = append(out, *m)
		}
	}
	s.byAddress[address] = live
	return out
}

// owed is what an agent owes: the requests it fetched and has not resolved, and whether a question it
// asked is waiting for an answer.
func (s *store) owed(agent string) (open int, waiting bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[agent], s.waiting[agent] > 0
}

// announcedMessages returns copies of the messages announced and not yet fetched.
func (s *store) announcedMessages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, 0, len(s.announced))
	for id := range s.announced {
		out = append(out, *s.messages[id])
	}
	return out
}

// An apiError carries the HTTP status a failure maps to; MCP shows its text.
type apiError struct {
	Status int
	Text   string
}

func (e *apiError) Error() string { return e.Text }

var errNoSuchMessage = &apiError{http.StatusNotFound, "no such message"}

func badRequest(format string, a ...any) *apiError {
	return &apiError{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

func conflict(format string, a ...any) *apiError {
	return &apiError{http.StatusConflict, fmt.Sprintf(format, a...)}
}

// parseAddress accepts operator, user:<id>, agent:<instance id>, and egzo (egzoSender), which only sends.
func parseAddress(address string) (kind, id string, ok bool) {
	switch {
	case address == "operator":
		return "operator", "", true
	case address == egzoSender:
		return egzoSender, "", true
	case strings.HasPrefix(address, "user:") && names.Actor(address, "user"):
		return "user", strings.TrimPrefix(address, "user:"), true
	case strings.HasPrefix(address, "agent:") && names.InstanceID(strings.TrimPrefix(address, "agent:")):
		return "agent", strings.TrimPrefix(address, "agent:"), true
	}
	return "", "", false
}

func isHuman(address string) bool {
	kind, _, ok := parseAddress(address)
	return ok && kind != "agent" && kind != egzoSender
}

func agentOf(address string) string {
	if kind, id, ok := parseAddress(address); ok && kind == "agent" {
		return id
	}
	return ""
}

// displayAddress turns a stored agent address into the live agent's name for display; any other address stays as it is.
func (s *server) displayAddress(address string) string {
	if id := agentOf(address); id != "" {
		if name := s.agentName(id); name != "" {
			return "agent:" + name
		}
	}
	return address
}

// viewMessages is messages as an agent reads them: stored instance-id addresses shown by name, ids kept for replies.
func (s *server) viewMessages(list []Message) []Message {
	out := make([]Message, len(list))
	for i, m := range list {
		out[i] = s.viewMessage(m)
	}
	return out
}

// viewSent is Sent as an agent reads it: its messages shown by name, ids kept for replies.
func (s *server) viewSent(list []Sent) []Sent {
	out := make([]Sent, len(list))
	for i, sent := range list {
		out[i] = sent
		out[i].Message = s.viewMessage(sent.Message)
	}
	return out
}

// viewMessage is a message as an agent reads it: From and To show names, and FromID/ToID keep the instance ids for replies.
func (s *server) viewMessage(m Message) Message {
	if id := agentOf(m.From); id != "" {
		m.FromID, m.From = id, s.displayAddress(m.From)
	}
	if id := agentOf(m.To); id != "" {
		m.ToID, m.To = id, s.displayAddress(m.To)
	}
	return m
}

func newMessageID() string {
	raw := make([]byte, 16)
	rand.Read(raw)
	return "m" + hex.EncodeToString(raw)
}

// involved is the agent an event about a message is filed under, so `events --agent` shows the
// conversation of one agent: the recipient when it is an agent, otherwise the agent sending.
func involved(from, to string) string {
	if name := agentOf(to); name != "" {
		return name
	}
	return agentOf(from)
}

// rateLimit lets a sender send maxSendsPerMinute messages a minute. Agents only: a person at the CLI
// is not a loop.
func (s *server) rateLimit(from string, now time.Time) error {
	if agentOf(from) == "" {
		return nil
	}
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.sends == nil {
		s.sends = map[string][]time.Time{}
	}
	recent := s.sends[from][:0]
	for _, t := range s.sends[from] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxSendsPerMinute {
		s.sends[from] = recent
		return &apiError{http.StatusTooManyRequests, fmt.Sprintf("at most %d messages a minute: wait a little", maxSendsPerMinute)}
	}
	s.sends[from] = append(recent, now)
	return nil
}

// sendRequest is what the verbs that create messages take.
type sendRequest struct {
	From, To, Text, Re, Kind string
	// Subject is the sender's: "" takes the start of the text's first line, or, for what answers a request, the request's
	Subject   string
	Key       string // a person's: a message with the same sender and key is not sent again
	Choices   []string
	Interrupt bool
	Notice    string // egzo's: which notice it is
}

// send creates a message after checking who it is for, its thread and the limits. It is the one way a
// request or a question comes to exist.
func (s *server) send(req sendRequest) (Message, Event, error) {
	// The checks and the write are one step: concurrent senders must not each see room for one more.
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if req.Key != "" {
		if !validKey(req.Key) {
			return Message{}, Event{}, badRequest("a key is 1 to %d printable characters", maxKeyLength)
		}
		if id, ok := s.events.keyedMessage(req.From, req.Key); ok {
			m, _ := s.events.message(id)
			if m.To != req.To || m.Text != req.Text || m.Kind != kindRequest || m.Re != req.Re || req.Subject != "" && m.Subject != req.Subject {
				return Message{}, Event{}, keyReused(req.Key)
			}
			return m, Event{}, nil // sent before: this is a retry
		}
	}
	if !validText(req.Text) {
		return Message{}, Event{}, badRequest("%s", textTooLong)
	}
	if req.Subject != "" && !validSubject(req.Subject) {
		return Message{}, Event{}, badRequest("%s", badSubject)
	}
	kind, name, ok := parseAddress(req.To)
	if !ok || kind == egzoSender {
		return Message{}, Event{}, badRequest("%q is not an address: use operator, user:<id> or agent:<name or instance id>", req.To)
	}
	if kind == "user" && !s.knownPerson(req.To, req.Re) {
		return Message{}, Event{}, &apiError{http.StatusNotFound, fmt.Sprintf("%s is not a person of this project: send to operator, "+
			"the person who started you, or someone the hub lists", req.To)}
	}
	if kind == "agent" {
		if !s.knownAgent(name) {
			return Message{}, Event{}, &apiError{http.StatusNotFound, fmt.Sprintf("agent %s: that agent was removed", name)}
		}
		if req.To == req.From {
			return Message{}, Event{}, badRequest("an agent cannot send a message to itself")
		}
	}
	hops := 0
	if req.Re != "" {
		parent, found := s.events.message(req.Re)
		if !found || (parent.To != req.From && parent.From != req.From) {
			return Message{}, Event{}, errNoSuchMessage
		}
		hops = parent.Hops + 1
		if req.Kind == kindUpdate || req.Kind == kindQuestion {
			req.Subject = reSubject(parent.Subject)
		}
		if hops >= maxThreadDepth {
			return Message{}, Event{}, badRequest("this thread is already %d messages deep: finish it or start a new one", maxThreadDepth)
		}
	}
	if err := checkChoices(req.Choices); err != nil {
		return Message{}, Event{}, err
	}
	// A send refused because its recipient is full counts too, or a loop retrying it would never slow down.
	if req.From != egzoSender { // egzo writes one message per `up` that changed the agent's access
		if err := s.rateLimit(req.From, time.Now()); err != nil {
			return Message{}, Event{}, err
		}
	}
	open := s.events.messagesOf(req.To, func(m Message) bool {
		return m.To == req.To && (m.Kind == kindRequest || m.Kind == kindQuestion) && m.State != stateResolved && !m.Archived
	})
	if len(open) >= maxOpenPerRecipient {
		return Message{}, Event{}, conflict("%s already has %d open requests, the most one recipient may have: wait for it to resolve some", req.To, maxOpenPerRecipient)
	}
	if kind == "agent" && req.From != egzoSender { // egzo's notices replace each other: at most one of each kind is open
		mine := 0
		for _, m := range open {
			if m.From == req.From {
				mine++
			}
		}
		if mine >= maxOpenPerSender {
			return Message{}, Event{}, conflict("%s already has %d open requests from you, the most one sender may have with an agent: wait for it to resolve some", req.To, maxOpenPerSender)
		}
	}
	return s.write(req, hops)
}

// maxKeyLength is the longest key a sender gives a message: a chat platform's id for it is far shorter.
const maxKeyLength = 128

func validKey(key string) bool {
	if key == "" || len(key) > maxKeyLength {
		return false
	}
	for _, r := range key {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// keyReused is the answer to a key given again with another message: a bug of the sender's, never taken for a retry.
func keyReused(key string) error {
	return conflict("the key %q was already used for another message", key)
}

// keyedMessage is the message a sender already sent with this key.
func (s *store) keyedMessage(from, key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.keys[keyed(from, key)]
	return id, ok
}

// checkChoices keeps the quick answers an agent offers short and plain: a person reads them.
func checkChoices(choices []string) error {
	if len(choices) > maxChoices {
		return badRequest("at most %d choices", maxChoices)
	}
	for _, choice := range choices {
		if strings.TrimSpace(choice) == "" || len(choice) > maxChoiceLength {
			return badRequest("a choice is 1 to %d characters", maxChoiceLength)
		}
		for _, r := range choice {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
				return badRequest("a choice must be plain text")
			}
		}
	}
	return nil
}

// write appends a message event, and an interrupt when one was asked for.
func (s *server) write(req sendRequest, hops int) (Message, Event, error) {
	kind := req.Kind
	if kind == "" {
		kind = kindRequest
	}
	subject := req.Subject
	if subject == "" {
		subject = subjectOf(req.Text)
	}
	data, _ := json.Marshal(messageData{To: req.To, Kind: kind, Subject: subject, Re: req.Re, Hops: hops, Choices: req.Choices, Key: req.Key, Notice: req.Notice})
	id := newMessageID()
	about := involved(req.From, req.To)
	event, err := s.events.append(Event{Type: "message", AgentID: about, AgentName: s.agentName(about), Actor: req.From, ID: id, Text: req.Text, Data: data})
	if err != nil {
		return Message{}, Event{}, err
	}
	if target := agentOf(req.To); req.Interrupt && target != "" {
		if _, err := s.events.append(Event{Type: "interrupt", AgentID: target, AgentName: s.agentName(target), Actor: req.From}); err != nil {
			return Message{}, Event{}, err
		}
	}
	message, _ := s.events.message(id)
	return message, event, nil
}

// ownMessage finds a message addressed to an agent. A message that does not exist and one that
// belongs to someone else look the same.
func (s *server) ownMessage(agent, id string) (Message, error) {
	m, ok := s.events.message(id)
	if !ok || m.To != "agent:"+agent {
		return Message{}, errNoSuchMessage
	}
	return m, nil
}

// fetch gives an agent a message addressed to it and marks it fetched: fetching is the
// acknowledgement of its announcement.
func (s *server) fetch(agent, id string) (Message, error) {
	// Announcing and fetching are decided one at a time, or an announcement could be recorded after the
	// fetch it raced with.
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	m, err := s.ownMessage(agent, id)
	if err != nil {
		return Message{}, err
	}
	if m.State == stateQueued || m.State == stateAnnounced || m.State == stateUnconfirmed {
		if _, err := s.events.append(Event{Type: "fetched", AgentID: agent, AgentName: s.agentName(agent), Actor: "agent:" + agent, ID: id}); err != nil {
			return Message{}, err
		}
		m, _ = s.events.message(id)
	}
	return m, nil
}

// openRequest finds a request or question an agent has fetched and not resolved, which is what
// resolve, update and ask work on.
func (s *server) openRequest(agent, id string) (Message, error) {
	m, err := s.ownMessage(agent, id)
	if err != nil {
		return Message{}, err
	}
	switch {
	case m.Kind != kindRequest && m.Kind != kindQuestion:
		return Message{}, badRequest("only a request or a question can be answered; this is a %s", m.Kind)
	case m.State == stateResolved:
		return Message{}, conflict("message %s is already resolved", id)
	case m.State != stateFetched:
		return Message{}, conflict("fetch message %s first", id)
	}
	return m, nil
}

// resolveMessage closes a request or question and sends the result back to whoever sent it. key, when not empty, is the
// resolver's id for it: see resolveForPerson.
func (s *server) resolveMessage(actor string, m Message, text, outcome, key string) (string, error) {
	return s.resolveMessageTo(m.From, actor, m, text, outcome, key)
}

// resolveMessageTo is resolveMessage with the resolution sent to someone else than the sender: the recipient, when the sender closes it.
func (s *server) resolveMessageTo(to, actor string, m Message, text, outcome, key string) (string, error) {
	if !outcomes[outcome] {
		return "", badRequest("outcome must be done, declined or failed")
	}
	if !validText(text) {
		return "", badRequest("%s", textTooLong)
	}
	data, _ := json.Marshal(messageData{To: to, Kind: kindResolution, Subject: reSubject(m.Subject), Re: m.ID, Hops: m.Hops, Outcome: outcome, Key: key})
	id := newMessageID()
	about := involved(actor, to)
	if _, err := s.events.append(Event{Type: "message", AgentID: about, AgentName: s.agentName(about), Actor: actor, ID: id, Text: text, Data: data}); err != nil {
		return "", err
	}
	resolved, _ := json.Marshal(map[string]string{"outcome": outcome, "resolution": id})
	resolvedAbout := involved(m.From, m.To)
	_, err := s.events.append(Event{Type: "resolved", AgentID: resolvedAbout, AgentName: s.agentName(resolvedAbout), Actor: actor, ID: m.ID, Text: text, Data: resolved})
	if err == nil {
		s.supersedeUpdates(m.ID, "", m.From)
	}
	return id, err
}

// resolve is an agent closing a request it fetched, or one it sent a person that no longer needs an answer.
func (s *server) resolve(agent, id, text, outcome string) (string, error) {
	if sent, ok := s.events.message(id); ok && sent.From == "agent:"+agent && isHuman(sent.To) {
		return s.closeSent(sent, text, outcome)
	}
	m, err := s.openRequest(agent, id)
	if err != nil {
		return "", err
	}
	return s.resolveMessage("agent:"+agent, m, text, outcome, "")
}

// closeSent is an agent closing a request or question of its own to a person, as when the person answered it in the chat: the person reads
// the text as its resolution.
func (s *server) closeSent(m Message, text, outcome string) (string, error) {
	s.sendMu.Lock() // as in resolveForPerson: the person's answer and the close must not both see it open
	defer s.sendMu.Unlock()
	m, _ = s.events.message(m.ID)
	switch {
	case m.Kind != kindRequest && m.Kind != kindQuestion:
		return "", badRequest("only a request or a question can be closed; this is a %s", m.Kind)
	case m.State == stateResolved:
		return "", conflict("message %s is already resolved", m.ID)
	}
	return s.resolveMessageTo(m.To, m.From, m, text, outcome, "")
}

// resolveForPerson is a person closing what was addressed to them: answering a question, or closing a
// request an agent made of them. No fetch comes first: a person reads their messages in the CLI.
//
// key, as for send, is the person's id for the answer (a chat platform's id for the click or the message): the same key with the same
// answer is a retry, and returns the resolution it made. A message the person already resolved otherwise is not resolved again: already
// is true, and the id is their first resolution, so a bridge can tell them they answered already.
func (s *server) resolveForPerson(actor, id, text, outcome, key string) (resolution string, already bool, err error) {
	s.sendMu.Lock() // the check and the write are one step, as in send: two answers at once must not both see it open
	defer s.sendMu.Unlock()
	if key != "" && !validKey(key) {
		return "", false, badRequest("a key is 1 to %d printable characters", maxKeyLength)
	}
	m, ok := s.events.message(id)
	if !ok {
		return "", false, errNoSuchMessage
	}
	if !isHuman(m.To) || (strings.HasPrefix(actor, "user:") && m.To != actor) {
		return "", false, badRequest("message %s is addressed to %s: only it can resolve it", id, s.displayAddress(m.To))
	}
	if m.Kind != kindRequest && m.Kind != kindQuestion {
		return "", false, badRequest("only a request or a question can be answered; this is a %s", m.Kind)
	}
	if key != "" {
		if first, ok := s.events.keyedMessage(actor, key); ok {
			r, _ := s.events.message(first)
			if r.Kind != kindResolution || r.Re != id || r.Text != text || r.Outcome != outcome {
				return "", false, keyReused(key)
			}
			return first, false, nil // resolved before: this is a retry
		}
	}
	if m.State == stateResolved {
		if m.ResolvedBy == actor {
			return m.Resolution, true, nil
		}
		return "", false, conflict("message %s is already resolved", id)
	}
	resolution, err = s.resolveMessage(actor, m, text, outcome, key)
	return resolution, false, err
}

// archiveForPerson archives a message an agent sent a person, as the hub's inbox does when the person clicks Archive: the message is
// marked archived and stays listable, with no resolution, no announcement and no notice to the agent. keyed retries are naturally
// idempotent: archiving an archived message changes nothing. Only the message's recipient (or the operator) may archive it.
func (s *server) archiveForPerson(actor, id string) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	m, ok := s.events.message(id)
	if !ok {
		return errNoSuchMessage
	}
	if !isHuman(m.To) || (strings.HasPrefix(actor, "user:") && m.To != actor) {
		return badRequest("message %s is addressed to %s: only it can archive it", id, s.displayAddress(m.To))
	}
	if m.Archived {
		return nil
	}
	about := involved(m.From, m.To)
	_, err := s.events.append(Event{Type: "archived", AgentID: about, AgentName: s.agentName(about), Actor: actor, ID: m.ID})
	return err
}

// update tells the sender of a request how it is going. It is announced to an idle sender like a reply, supersedes an earlier
// unread update on the same request, and leaves the request open.
func (s *server) update(agent, id, text string) (string, error) {
	m, err := s.openRequest(agent, id)
	if err != nil {
		return "", err
	}
	if !validText(text) {
		return "", badRequest("%s", textTooLong)
	}
	if !s.takeBudget(agent, "update", time.Now()) {
		return "", tooMany("updates")
	}
	message, _, err := s.write(sendRequest{From: "agent:" + agent, To: m.From, Subject: reSubject(m.Subject), Text: text, Re: id, Kind: kindUpdate}, m.Hops)
	if err != nil {
		return "", err
	}
	s.supersedeUpdates(id, message.ID, m.From)
	return message.ID, nil
}

// supersedeUpdates closes the unread updates on a request other than keep, so an agent is announced only the latest update and
// never an update on a request that was already resolved. keep may be empty to close every open update on the request.
func (s *server) supersedeUpdates(request, keep, to string) {
	old := s.events.selectMessages(func(u Message) bool {
		return u.Kind == kindUpdate && u.Re == request && u.To == to && u.ID != keep && u.State != stateFetched && u.State != stateResolved
	})
	for _, u := range old {
		about := involved(u.From, u.To)
		if _, err := s.events.append(Event{Type: "fetched", AgentID: about, AgentName: s.agentName(about), Actor: to, ID: u.ID}); err != nil {
			logger.Error("superseding an update", "message", u.ID, "err", err)
		}
	}
}

// updateApplies reports whether an update is still worth announcing or listing: its request is open and it is the newest update on it.
func (s *server) updateApplies(m Message) bool {
	if m.Kind != kindUpdate {
		return true
	}
	parent, ok := s.events.message(m.Re)
	if !ok || parent.State == stateResolved {
		return false
	}
	return s.events.latestUpdate(m)
}

// ask puts a question to the sender of a request, and leaves the request open.
func (s *server) ask(agent, id, text string, choices []string) (string, error) {
	m, err := s.openRequest(agent, id)
	if err != nil {
		return "", err
	}
	message, _, err := s.send(sendRequest{From: "agent:" + agent, To: m.From, Text: text, Re: id, Kind: kindQuestion, Choices: choices})
	return message.ID, err
}

// sendFromAgent is the message tool: a new request from an agent, which names it, with the answers it offers a person.
// to is what the agent typed: an agent's name (agent:<name>) or a live instance id; it is stored as agent:<instance id>.
func (s *server) sendFromAgent(agent, to, subject, text, re string, choices []string) (string, error) {
	if !validSubject(subject) {
		return "", badRequest("%s", badSubject)
	}
	resolved, err := s.resolveSendAddress(to)
	if err != nil {
		return "", err
	}
	message, _, err := s.send(sendRequest{From: "agent:" + agent, To: resolved, Subject: subject, Text: text, Re: re, Choices: choices})
	return message.ID, err
}

// listFor is list_messages: what an agent owes and has not read. New work (a request, a question on what someone else asked of it)
// is listed once it was announced, at the end of a turn. What is said on what the agent asked itself (the reply, a question back,
// an update) is listed at once: the agent is waiting for it, and an agent that waits inside its turn, checking this list, is never idle
// and so is never told by an announcement.
func (s *server) listFor(agent string) []Message {
	to := "agent:" + agent
	candidates := s.events.messagesOf(to, func(m Message) bool {
		if m.To != to {
			return false
		}
		unread := m.State == stateQueued || m.State == stateAnnounced || m.State == stateUnconfirmed
		switch m.Kind {
		case kindRequest:
			return m.State == stateAnnounced || m.State == stateFetched || m.State == stateUnconfirmed
		case kindQuestion, kindResolution:
			return unread || m.Kind == kindQuestion && m.State == stateFetched
		case kindUpdate:
			return unread
		}
		return false
	})
	// a question not announced yet is listed only when it is on what the agent asked (found outside the store's lock)
	out := candidates[:0]
	for _, m := range candidates {
		if m.Kind == kindQuestion && m.State == stateQueued {
			if asked, ok := s.events.message(m.Re); !ok || asked.From != to {
				continue
			}
		}
		if !s.updateApplies(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// Sent is a request or question an agent sent and that is not resolved, as its sender sees it: where it stands
// (queued, announced, fetched, unconfirmed, or archived when a person archived it) and the latest update on it.
type Sent struct {
	Message
	LatestUpdate *Note `json:"latest_update,omitempty"`
	// Reply is, for a resolved request, the message that resolved it, until the sender reads it: get_message it.
	Reply *Reply `json:"reply,omitempty"`
}

// Reply names the message that resolved what an agent sent.
type Reply struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
}

// Note is an update as a sender sees it on what it sent.
type Note struct {
	Text string    `json:"text"`
	Time time.Time `json:"time"`
}

// sentBy is what an agent asked of others and is still waiting for, with its latest update and whether its request was fetched at
// all. A resolved request stays, naming its reply, until the sender reads the reply: an agent that checks this list inside its turn
// sees its request resolved where it was looking.
func (s *server) sentBy(agent string) []Sent {
	from := "agent:" + agent
	out := []Sent{}
	open := s.events.messagesOf(from, func(m Message) bool {
		return m.From == from && (m.Kind == kindRequest || m.Kind == kindQuestion)
	})
	for _, m := range open {
		sent := Sent{Message: m, Reply: s.unreadReply(m)}
		if m.State == stateResolved && sent.Reply == nil {
			continue
		}
		updates := s.events.messagesOf(from, func(u Message) bool { return u.To == from && u.Kind == kindUpdate && u.Re == m.ID })
		if len(updates) > 0 {
			latest := updates[len(updates)-1]
			sent.LatestUpdate = &Note{Text: latest.Text, Time: latest.Time}
		}
		out = append(out, sent)
	}
	return out
}

// unreadReply is the reply to a resolved request its sender has not read yet; nil when there is none (open, read, closed by the sender
// itself, or closed without a reply, as when the agent it went to was removed).
func (s *server) unreadReply(m Message) *Reply {
	if m.State != stateResolved || m.Resolution == "" {
		return nil
	}
	reply, ok := s.events.message(m.Resolution)
	if !ok || reply.To != m.From || reply.State == stateFetched {
		return nil
	}
	return &Reply{ID: reply.ID, Outcome: m.Outcome}
}

// overlay is what an agent owes: the requests it fetched and has not resolved, and whether a question
// it asked is waiting for an answer.
func (s *server) overlay(agent string) (open int, waiting bool) {
	return s.events.owed(agent)
}

// retire ends an agent's life in the control sidecar, so that a new agent of the same name starts clean.
// Every request or question still open for it is closed as failed, so whoever asked (`egzo message send --wait`,
// another agent) is told instead of waiting for an agent that is gone. What the agent asked itself is
// closed without a word to it, so nobody is waiting for an answer to it, and the replies and updates that
// were still on their way to it are dropped. Its status is forgotten.
func (s *server) retire(agent, name string) error {
	address := "agent:" + agent
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	for _, m := range s.events.messagesOf(address, func(m Message) bool { return !terminal(&m) }) {
		switch {
		case m.To == address && (m.Kind == kindRequest || m.Kind == kindQuestion):
			shown := name
			if shown == "" {
				shown = agent
			}
			if _, err := s.resolveMessage("operator", m, "agent "+shown+" was removed before it could answer", "failed", ""); err != nil {
				return err
			}
		case m.To == address:
			// a resolution or an update nobody will read
			if _, err := s.events.append(Event{Type: "fetched", AgentID: agent, AgentName: name, Actor: address, ID: m.ID}); err != nil {
				return err
			}
		case m.From == address && (m.Kind == kindRequest || m.Kind == kindQuestion):
			resolved, _ := json.Marshal(map[string]string{"outcome": "failed"})
			about := involved(m.From, m.To)
			aboutName := s.agentName(about)
			if about == agent {
				aboutName = name
			}
			if _, err := s.events.append(Event{Type: "resolved", AgentID: about, AgentName: aboutName, Actor: "operator", ID: m.ID, Text: "the agent that asked was removed", Data: resolved}); err != nil {
				return err
			}
		}
	}
	_, err := s.events.append(Event{Type: "retired", AgentID: agent, AgentName: name, Actor: "operator"})
	return err
}

// maxSubject is the longest subject, in characters: one line of a list.
const maxSubject = 120

const badSubject = "a subject is one line of plain text, 1 to 120 characters: say in a few words what the message is about"

// validSubject reports whether a sender's subject is one line of plain text a list can show.
func validSubject(subject string) bool {
	if strings.TrimSpace(subject) == "" || utf8.RuneCountInString(subject) > maxSubject || !utf8.ValidString(subject) {
		return false
	}
	for _, r := range subject {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// subjectOf is the subject of a text whose sender gave none: the start of its first line, plain, cut at a word with an ellipsis when it
// is longer than a subject.
func subjectOf(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, strings.TrimSpace(line))
	line = strings.Join(strings.Fields(line), " ")
	runes := []rune(line)
	if len(runes) <= maxSubject {
		return line
	}
	cut := string(runes[:maxSubject-1])
	if i := strings.LastIndex(cut, " "); i > maxSubject/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}

// reSubject is the subject of what answers a request: "Re: " and its subject, never "Re: Re: ".
func reSubject(subject string) string {
	return "Re: " + strings.TrimPrefix(subject, "Re: ")
}
