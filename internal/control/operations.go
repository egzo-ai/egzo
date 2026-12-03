// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

// An operation is an agent asking to spawn an agent, or to start, stop or remove one it spawned (#302). Control checks the template's
// spawns: and who owns what, and hands it to the project's link, which follows GET /v1/operations, does it with the engine, and says how it
// ended with POST /v1/operations/{id}/done. Agents never reach the engine.

const (
	verbSpawn       = "spawn"
	spawnSelf       = "self"      // in spawns:, another instance of the template itself
	noticeOperation = "operation" // egzo telling an agent how an operation ended after its call returned
	maxOperations   = 64
)

// operationWait is how long a call waits for the link: under the agent API's write timeout.
var operationWait = 20 * time.Second

var errNoLink = &apiError{http.StatusServiceUnavailable, "no link is running in this project: agents spawn agents only in a project linked to a hub"}

// Operation is what the link is handed. For a spawn, Agent is the name asked for, empty for the template's next.
type Operation struct {
	ID       string `json:"id"`
	Verb     string `json:"verb"`
	Parent   string `json:"parent"`
	Agent    string `json:"agent,omitempty"`
	Template string `json:"template,omitempty"`
}

// operationResult is what the agent is told. Task is the request that carries a new agent's task.
type operationResult struct {
	Agent   string `json:"agent"`
	Task    string `json:"task,omitempty"`
	Pending bool   `json:"pending,omitempty"`
	Note    string `json:"note,omitempty"`
}

type operation struct {
	Operation
	subject, task string // the task, which control sends from the parent once the agent exists
	done          chan operationResult
	failure       error
	ended         bool
	detached      bool // the call returned first: the end goes to the parent as a notice
}

type operations struct {
	mu        sync.Mutex
	followers int
	queue     chan *operation
	open      map[string]*operation
}

func (o *operations) init() {
	if o.queue == nil {
		o.queue, o.open = make(chan *operation, maxOperations), map[string]*operation{}
	}
}

// operate hands an operation to the link and waits for its end, operationWait at most.
func (s *server) operate(op *operation) (operationResult, error) {
	op.ID, op.done = "o"+newMessageID()[1:], make(chan operationResult, 1)
	s.ops.mu.Lock()
	s.ops.init()
	if s.ops.followers == 0 {
		s.ops.mu.Unlock()
		return operationResult{}, errNoLink
	}
	select {
	case s.ops.queue <- op:
		s.ops.open[op.ID] = op
		s.ops.mu.Unlock()
	default:
		s.ops.mu.Unlock()
		return operationResult{}, tooMany("operations")
	}
	select {
	case result := <-op.done:
		return result, op.failure
	case <-time.After(operationWait):
	}
	s.ops.mu.Lock()
	if op.ended {
		s.ops.mu.Unlock()
		return <-op.done, op.failure
	}
	op.detached = true
	s.ops.mu.Unlock()
	return operationResult{Agent: op.Agent, Pending: true, Note: "it goes on: egzo sends you a message when it has ended"}, nil
}

// endOperation is how an operation ended. It reports false for one that is not open.
func (s *server) endOperation(id, agent, failure string) bool {
	s.ops.mu.Lock()
	s.ops.init()
	op, ok := s.ops.open[id]
	if ok {
		op.ended = true
		delete(s.ops.open, id)
	}
	s.ops.mu.Unlock()
	if !ok {
		return false
	}
	if agent == "" {
		agent = op.Agent
	}
	result := operationResult{Agent: agent}
	if failure != "" {
		op.failure = &apiError{http.StatusConflict, failure}
	} else {
		_, _ = s.events.append(Event{Type: "agent." + op.Verb, Agent: agent, Actor: "agent:" + op.Parent, Text: op.Template}) // for the hub's audit log
		if op.Verb == verbSpawn {
			var err error
			if result.Task, err = s.sendFromAgent(op.Parent, "agent:"+agent, op.subject, op.task, ""); err != nil {
				op.failure = &apiError{http.StatusInternalServerError, fmt.Sprintf("%s was spawned, but its task was not sent: %v", agent, err)}
			}
		}
	}
	if !op.detached {
		op.done <- result
		return true
	}
	text := fmt.Sprintf("egzo did %s %s, as you asked.", op.Verb, agent)
	if op.Verb == verbSpawn {
		text = fmt.Sprintf("egzo spawned %s, as you asked: it has your task as request %s.", agent, result.Task)
	}
	if op.failure != nil {
		text = fmt.Sprintf("egzo could not %s %s: %v.", op.Verb, strings.TrimSpace(agent+" "+op.Template), op.failure)
	}
	_, _, _ = s.send(sendRequest{From: egzoSender, To: "agent:" + op.Parent, Subject: "How your " + op.Verb + " ended", Text: text + " Resolve this once read.",
		Key: "operation:" + op.ID, Notice: noticeOperation})
	return true
}

// streamOperations is the link following the operations, a JSON line each. What it took and did not end when it goes away failed.
func (s *server) streamOperations(w http.ResponseWriter, r *http.Request) {
	s.ops.mu.Lock()
	s.ops.init()
	s.ops.followers++
	queue := s.ops.queue
	s.ops.mu.Unlock()
	var taken []string
	defer func() {
		s.ops.mu.Lock()
		s.ops.followers--
		s.ops.mu.Unlock()
		for _, id := range taken {
			s.endOperation(id, "", "the project's link went away before it said how it ended")
		}
	}()
	flusher, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	for {
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case op := <-queue:
			taken = append(taken, op.ID)
			if json.NewEncoder(w).Encode(op.Operation) != nil {
				return
			}
		}
	}
}

// operationDone is the link saying how an operation ended: {"agent", "error"}.
func (s *server) operationDone(w http.ResponseWriter, r *http.Request) {
	var body struct{ Agent, Error string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil || body.Agent != "" && !names.Instance(body.Agent) {
		http.Error(w, `expected {"agent": name, "error": why it failed}`, http.StatusBadRequest)
		return
	}
	if !s.endOperation(r.PathValue("id"), body.Agent, body.Error) {
		http.Error(w, "no such operation", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// spawnsOfAgent is what an agent may spawn: its template's spawns:, as the published templates say.
func (s *server) spawnsOfAgent(agent string) []string {
	id, ok := s.readIdentity(agent)
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if !ok || err != nil {
		return nil
	}
	var published struct {
		Templates map[string]struct{ Agent struct{ Spawns []string } }
	}
	_ = json.Unmarshal(data, &published)
	return published.Templates[id.Template].Agent.Spawns
}

// spawnAgent is an agent asking for a new agent of a template its spawns: lists, or of its own for self. The new agent is its own, and
// gets the task as a request from it.
func (s *server) spawnAgent(parent, template, name, subject, task string) (operationResult, error) {
	spawns := s.spawnsOfAgent(parent)
	id, _ := s.readIdentity(parent)
	if template == spawnSelf {
		template = id.Template
	}
	if !slices.Contains(spawns, template) && !(template == id.Template && slices.Contains(spawns, spawnSelf)) {
		return operationResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may spawn only %s, not %q (its spawns:)", id.Template,
			strings.Join(spawns, ", "), template)}
	}
	if name != "" && !names.Instance(name) {
		return operationResult{}, badRequest("%q cannot be an agent's name", name)
	}
	if !validSubject(subject) || !validText(task) {
		return operationResult{}, badRequest("%s; the task: %s", badSubject, textTooLong)
	}
	return s.operate(&operation{Operation: Operation{Verb: verbSpawn, Parent: parent, Agent: name, Template: template}, subject: subject, task: task})
}

// operateAgent is an agent starting, stopping or removing an agent it spawned.
func (s *server) operateAgent(parent, verb, agent string) (operationResult, error) {
	if !s.spawnedBy(parent, agent) {
		return operationResult{}, &apiError{http.StatusNotFound, fmt.Sprintf("no agent %q that you spawned", agent)}
	}
	return s.operate(&operation{Operation: Operation{Verb: verb, Parent: parent, Agent: agent}})
}

func (s *server) spawnedBy(parent, agent string) bool {
	if !names.Instance(agent) || !s.knownAgent(agent) {
		return false
	}
	id, ok := s.readIdentity(agent)
	return ok && id.Starter == "agent:"+parent
}

// childrenOf is list_agents: the agents parent spawned.
func (s *server) childrenOf(parent string) []AgentStatus {
	out := []AgentStatus{}
	for _, status := range s.agentStatuses() {
		if s.spawnedBy(parent, status.Agent) {
			out = append(out, status)
		}
	}
	return out
}
