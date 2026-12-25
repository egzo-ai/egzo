// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"cmp"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
)

const (
	// AgentPort is where agents reach the control sidecar, as http://control:7777.
	AgentPort   = "7777"
	maxBody     = 64 << 10
	maxTextSize = 16 << 10
)

// agentAPI is what agents see: a few verbs, authenticated by the agent's own token, so an agent
// can only ever act as itself. Operator verbs are not served here at all. The same verbs are
// offered as plain HTTP and as MCP tools.
type agentAPI struct {
	server *server
}

func (a *agentAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/status", a.authenticated(a.status))
	mux.HandleFunc("GET /v1/messages", a.authenticated(a.list))
	mux.HandleFunc("POST /v1/messages", a.authenticated(a.send))
	mux.HandleFunc("GET /v1/messages/{id}", a.authenticated(a.get))
	mux.HandleFunc("POST /v1/messages/{id}/resolve", a.authenticated(a.resolve))
	mux.HandleFunc("POST /v1/messages/{id}/update", a.authenticated(a.update))
	mux.HandleFunc("POST /v1/messages/{id}/ask", a.authenticated(a.ask))
	mux.HandleFunc("GET /v1/agents", a.authenticated(a.agents))
	mux.HandleFunc("POST /v1/agents", a.authenticated(a.spawn))
	mux.HandleFunc("GET /v1/access", a.authenticated(a.access))
	mux.HandleFunc("POST /v1/state", a.authenticatedLimit(maxStatePayload, a.state))
	mux.HandleFunc("POST /v1/activity", a.authenticated(a.activity))
	mux.HandleFunc("POST /v1/claim", a.authenticated(a.claim))
	mux.HandleFunc("GET /v1/task", a.authenticated(a.task))
	mux.HandleFunc("POST /v1/boot", a.authenticated(a.boot))
	mux.HandleFunc("POST /v1/expose", a.authenticated(a.expose))
	mux.HandleFunc("GET /v1/expose", a.authenticated(a.exposed))
	mux.HandleFunc("DELETE /v1/expose/{name}", a.authenticated(a.unexpose))
	mux.Handle("/mcp", a.authenticatedHandler(a.mcpHandler()))
	return mux
}

// identify checks HTTP basic credentials, the agent instance id and its token, and returns the agent id.
func (a *agentAPI) identify(r *http.Request) (string, bool) {
	agent, token, ok := r.BasicAuth()
	if !ok || !names.InstanceID(agent) {
		return "", false
	}
	// A removed agent that is still running, and a name nobody spawned, are not agents of the project.
	if !a.server.knownAgent(agent) {
		return "", false
	}
	expected, err := a.server.agentToken(agent)
	if err != nil || !hmac.Equal([]byte(expected), []byte(token)) {
		return "", false
	}
	return agent, true
}

func (a *agentAPI) authenticated(next func(w http.ResponseWriter, r *http.Request, agent string)) http.HandlerFunc {
	return a.authenticatedLimit(maxBody, next)
}

func (a *agentAPI) authenticatedLimit(limit int64, next func(w http.ResponseWriter, r *http.Request, agent string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		agent, ok := a.identify(r)
		if !ok {
			unauthorized(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next(w, r, agent)
	}
}

func (a *agentAPI) authenticatedHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := a.identify(r); !ok {
			unauthorized(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="egzo"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// textTooLong is why a text is refused.
var textTooLong = fmt.Sprintf("text must not be empty or longer than %d KB", maxTextSize>>10)

func validText(text string) bool {
	return strings.TrimSpace(text) != "" && len(text) <= maxTextSize
}

// fail writes an error with the status it maps to.
func fail(w http.ResponseWriter, err error) {
	var failure *apiError
	if errors.As(err, &failure) {
		http.Error(w, failure.Text, failure.Status)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value) // the client went away: nothing to tell it
}

func decodeBody(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		http.Error(w, "expected a JSON body", http.StatusBadRequest)
		return false
	}
	return true
}

func (a *agentAPI) status(w http.ResponseWriter, r *http.Request, agent string) {
	var body struct {
		Text string `json:"text"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if !validText(body.Text) {
		http.Error(w, textTooLong, http.StatusBadRequest)
		return
	}
	if err := a.server.reportStatus(agent, body.Text); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *agentAPI) list(w http.ResponseWriter, r *http.Request, agent string) {
	if r.URL.Query().Get("sent") != "" {
		reply(w, http.StatusOK, a.server.viewSent(a.server.sentBy(agent)))
		return
	}
	reply(w, http.StatusOK, a.server.viewMessages(a.server.listFor(agent)))
}

func (a *agentAPI) send(w http.ResponseWriter, r *http.Request, agent string) {
	var body struct {
		To      string   `json:"to"`
		Subject string   `json:"subject"`
		Text    string   `json:"text"`
		Re      string   `json:"re"`
		Choices []string `json:"choices"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	id, err := a.server.sendFromAgent(agent, body.To, body.Subject, body.Text, body.Re, body.Choices)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"id": id})
}

func (a *agentAPI) get(w http.ResponseWriter, r *http.Request, agent string) {
	message, err := a.server.fetch(agent, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, a.server.viewMessage(message))
}

func (a *agentAPI) resolve(w http.ResponseWriter, r *http.Request, agent string) {
	var body struct {
		Text    string `json:"text"`
		Outcome string `json:"outcome"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if _, err := a.server.resolve(agent, r.PathValue("id"), body.Text, body.Outcome); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *agentAPI) update(w http.ResponseWriter, r *http.Request, agent string) {
	var body struct {
		Text string `json:"text"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	id, err := a.server.update(agent, r.PathValue("id"), body.Text)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"id": id})
}

func (a *agentAPI) ask(w http.ResponseWriter, r *http.Request, agent string) {
	var body struct {
		Text    string   `json:"text"`
		Choices []string `json:"choices"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	id, err := a.server.ask(agent, r.PathValue("id"), body.Text, body.Choices)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"id": id})
}

func (a *agentAPI) agents(w http.ResponseWriter, r *http.Request, agent string) {
	reply(w, http.StatusOK, a.server.othersOf(agent))
}

// spawn is spawn_agent for a harness without MCP: {template, name?, subject, task}.
func (a *agentAPI) spawn(w http.ResponseWriter, r *http.Request, agent string) {
	var body spawnArgs
	if !decodeBody(w, r, &body) {
		return
	}
	result, err := a.server.spawnAgent(agent, body.Template, body.Name, body.Subject, body.Task)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusAccepted, result)
}

func (a *agentAPI) access(w http.ResponseWriter, r *http.Request, agent string) {
	known, ok := a.server.readAccess(agent)
	if !ok {
		fail(w, errNoAccess)
		return
	}
	reply(w, http.StatusOK, known)
}

func (a *agentAPI) boot(w http.ResponseWriter, r *http.Request, agent string) {
	if err := cmp.Or(a.server.forgetBackgroundTasks(agent), a.server.boot(agent)); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *agentAPI) expose(w http.ResponseWriter, r *http.Request, agent string) {
	var body struct {
		Name  string `json:"name"`
		Where string `json:"where"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	exposure, err := a.server.expose(agent, body.Name, body.Where)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, exposure)
}

// exposed lists what the caller has open. The relay of an instance asks it at each new connection, with the instance's own token.
func (a *agentAPI) exposed(w http.ResponseWriter, r *http.Request, agent string) {
	list := a.server.exposedBy(agent, a.server.previewTemplate())
	if list == nil {
		list = []Exposure{}
	}
	reply(w, http.StatusOK, list)
}

func (a *agentAPI) unexpose(w http.ResponseWriter, r *http.Request, agent string) {
	if err := a.server.unexpose(agent, r.PathValue("name")); err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, unexposed())
}

// maxStatePayload is the largest state report read. A harness may forward a whole tool call with it; only
// the state matters, and what is recorded is reduced to a few named fields.
const maxStatePayload = 4 << 20

// state ingests a state a harness reports: {state, reason?}, where state is one of the activities. The
// state alone drives the agent's activity; the reason is for people and is never read for a decision. The
// report is recorded as an event, reduced to what the stream is for, within the agent's budget.
func (a *agentAPI) state(w http.ResponseWriter, r *http.Request, agent string) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStatePayload))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body struct {
		State string `json:"state"`
		// BackgroundTasks is what still runs now that the turn is over, from a harness that reports it: absent says nothing of it.
		BackgroundTasks *[]hublink.BackgroundTask `json:"background_tasks"`
	}
	if json.Unmarshal(payload, &body) != nil || !activities[body.State] || body.State == activityPreparing { // preparing is `egzo agent run`'s, before any harness
		http.Error(w, "state is one of starting, idle, working, blocked", http.StatusBadRequest)
		return
	}
	if a.server.takeBudget(agent, "state", time.Now()) {
		event := Event{Type: "state", AgentID: agent, AgentName: a.server.agentName(agent), Actor: "agent:" + agent, Text: body.State, Data: summarizeState(payload)}
		if _, err := a.server.events.append(event); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if err := a.server.onState(agent, body.State, body.BackgroundTasks); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stateFields are the only parts of a state report that are recorded: what happened, never what a tool
// returned or what the user typed (those can hold anything the agent read, secrets included).
var stateFields = []string{"reason", "tool_name"}

// announcement matches the lines control composes (see announceLine): fixed words and message ids.
var announcement = regexp.MustCompile(`^(check )?egzo messages? m[0-9a-f]{32}`)

func summarizeState(payload []byte) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil {
		return nil
	}
	summary := map[string]string{}
	for _, field := range stateFields {
		var text string
		if raw, ok := fields[field]; ok && json.Unmarshal(raw, &text) == nil && text != "" {
			if len(text) > 500 {
				text = strings.ToValidUTF8(text[:500], "") + "…"
			}
			summary[field] = text
		}
	}
	// The one prompt worth recording is what egzo itself typed: the line announcing a message. Whatever a
	// person typed is theirs, and may hold anything.
	var prompt string
	if raw, ok := fields["prompt"]; ok && json.Unmarshal(raw, &prompt) == nil && announcement.MatchString(prompt) {
		summary["prompt"] = prompt[:min(len(prompt), 2000)]
	}
	if len(summary) == 0 {
		return nil
	}
	data, _ := json.Marshal(summary)
	return data
}

// The verbs below are shared by the HTTP API and the MCP tools.

func (s *server) reportStatus(agent, text string) error {
	if !s.takeBudget(agent, "status", time.Now()) {
		return tooMany("status lines")
	}
	_, err := s.events.append(Event{Type: "status", AgentID: agent, AgentName: s.agentName(agent), Actor: "agent:" + agent, Text: text})
	return err
}

// othersOf lists the other agents of the project with what the control sidecar knows of each, but for their background tasks: those are for
// people, and a task's command may say more than an agent has told its peers.
func (s *server) othersOf(agent string) []AgentStatus {
	out := []AgentStatus{}
	for _, status := range s.agentStatuses() {
		if status.ID != agent {
			status.BackgroundTasks = nil
			out = append(out, status)
		}
	}
	return out
}

// agentStatuses is every agent of the project, known from `up` and from what they reported.
func (s *server) agentStatuses() []AgentStatus {
	latest := s.events.statuses()
	template := s.previewTemplate()
	ids := s.projectAgents()
	for _, id := range ids {
		if _, ok := latest[id]; !ok {
			latest[id] = AgentStatus{ID: id}
		}
	}
	out := make([]AgentStatus, 0, len(latest))
	for id, status := range latest {
		status.ID = id
		if name, ok := s.readAgentRegistration(id); ok {
			status.Name = name.Name
		}
		if status.Name == "" {
			status.Name = id
		}
		status.Open, status.Waiting = s.overlay(id)
		if ident, ok := s.readIdentity(id); ok {
			status.Template, status.Harness = ident.Template, ident.Harness
		}
		status.Exposed = s.exposedBy(id, template)
		out = append(out, status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
