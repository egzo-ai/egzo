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

// An operation is an agent asking for something done to the agents of the project that only the engine can do: spawn one, or start,
// stop or remove one it spawned. Agents never reach the engine. The control sidecar checks the template's spawns: and who owns what, and
// hands the operation to the project's link, which follows them (GET /v1/operations), carries each out with core's spawn and says how it
// ended (POST /v1/operations/{id}/done).

// The verbs of an operation.
const (
	verbSpawn  = "spawn"
	verbStart  = "start"
	verbStop   = "stop"
	verbRemove = "rm"
)

// spawnSelf in a template's spawns: is another instance of the template itself.
const spawnSelf = "self"

// noticeOperation is the notice egzo sends an agent when what it asked done to an agent ended after its call returned.
const noticeOperation = "operation"

// operationWait is how long a call waits for the link before it answers that the operation goes on: under the agent API's write timeout.
var operationWait = 20 * time.Second

// maxOperations is how many operations may wait for the link at once.
const maxOperations = 64

// errNoLink is the answer when no link follows the operations: a project run only from the CLI has no process to carry them out.
var errNoLink = &apiError{http.StatusServiceUnavailable, "no link is running in this project: agents can spawn and operate agents only in a project linked to a hub"}

// Operation is what the link is handed.
type Operation struct {
	ID       string `json:"id"`
	Verb     string `json:"verb"`
	Parent   string `json:"parent"`             // the agent that asks
	Agent    string `json:"agent,omitempty"`    // the agent it is about; for a spawn, the name asked for, empty for the template's next
	Template string `json:"template,omitempty"` // spawn only
}

// operationResult is what an agent is told of its operation.
type operationResult struct {
	Agent string `json:"agent"`
	// Task is, for a spawn, the request that carries the task to the new agent: its result comes back to the parent.
	Task string `json:"task,omitempty"`
	// Pending says the operation goes on: egzo tells the agent how it ended, in a message.
	Pending bool   `json:"pending,omitempty"`
	Note    string `json:"note,omitempty"`
}

// operation is one operation until the link says how it ended.
type operation struct {
	Operation
	subject, task string // spawn only: the request control sends from the parent once the agent exists; the link never sees it
	done          chan operationEnd
	ended         bool // the link said, or it went away
	detached      bool // the call returned before the end: the end goes to the parent as a notice
}

type operationEnd struct {
	agent, task string
	err         error
}

// operations are what waits for the link.
type operations struct {
	mu        sync.Mutex
	followers int
	queue     chan *operation
	open      map[string]*operation
}

func (o *operations) init() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.queue == nil {
		o.queue, o.open = make(chan *operation, maxOperations), map[string]*operation{}
	}
}

// operate hands an operation to the link and waits for its end, for operationWait at most.
func (s *server) operate(op *operation) (operationResult, error) {
	s.ops.init()
	op.ID, op.done = "o"+strings.TrimPrefix(newMessageID(), "m"), make(chan operationEnd, 1)
	s.ops.mu.Lock()
	if s.ops.followers == 0 {
		s.ops.mu.Unlock()
		return operationResult{}, errNoLink
	}
	select {
	case s.ops.queue <- op:
		s.ops.open[op.ID] = op
	default:
		s.ops.mu.Unlock()
		return operationResult{}, tooMany("operations")
	}
	s.ops.mu.Unlock()
	timer := time.NewTimer(operationWait)
	defer timer.Stop()
	select {
	case end := <-op.done:
		return operationResult{Agent: end.agent, Task: end.task}, end.err
	case <-timer.C:
	}
	s.ops.mu.Lock()
	if op.ended { // it ends as we speak
		s.ops.mu.Unlock()
		end := <-op.done
		return operationResult{Agent: end.agent, Task: end.task}, end.err
	}
	op.detached = true
	s.ops.mu.Unlock()
	return operationResult{Agent: op.Agent, Pending: true, Note: "it goes on: egzo sends you a message when it has ended. To wait for it, end your turn."}, nil
}

// endOperation is the end of an operation, from the link or because it went away. An operation that already ended is left alone.
func (s *server) endOperation(id, agent, failure string) bool {
	s.ops.init()
	s.ops.mu.Lock()
	op, ok := s.ops.open[id]
	if !ok || op.ended {
		s.ops.mu.Unlock()
		return false
	}
	op.ended = true
	delete(s.ops.open, id)
	detached := op.detached
	s.ops.mu.Unlock()

	end := operationEnd{agent: agent}
	if failure != "" {
		end.err = &apiError{http.StatusConflict, failure}
	} else {
		if op.Verb != verbSpawn || agent == "" {
			end.agent = op.Agent
		}
		// what the hub keeps as the record of what agents did to agents
		_, _ = s.events.append(Event{Type: "agent." + op.Verb, Agent: end.agent, Actor: "agent:" + op.Parent, Text: op.Template})
		if op.Verb == verbSpawn {
			task, err := s.sendFromAgent(op.Parent, "agent:"+end.agent, op.subject, op.task, "")
			end.task = task
			if err != nil {
				end.err = &apiError{http.StatusInternalServerError, fmt.Sprintf("%s was spawned, but its task was not sent: %v. Send it with message.", end.agent, err)}
			}
		}
	}
	if !detached {
		op.done <- end
		return true
	}
	s.noticeOperation(op, end)
	return true
}

// noticeOperation tells an agent how an operation ended after its call returned.
func (s *server) noticeOperation(op *operation, end operationEnd) {
	what := op.Agent
	if op.Verb == verbSpawn {
		what = "an agent of template " + op.Template
		if op.Agent != "" {
			what = op.Agent + " (template " + op.Template + ")"
		}
	}
	var subject, text string
	switch {
	case end.err != nil:
		subject = fmt.Sprintf("Not done: %s %s", op.Verb, what)
		text = fmt.Sprintf("egzo could not %s %s, as you asked: %v", op.Verb, what, end.err)
	case op.Verb == verbSpawn:
		subject = "Spawned " + end.agent
		text = fmt.Sprintf("egzo spawned %s, as you asked. It has your task as request %s: its result comes back to you.", end.agent, end.task)
	default:
		subject = fmt.Sprintf("Done: %s %s", op.Verb, what)
		text = fmt.Sprintf("egzo did %s %s, as you asked.", op.Verb, what)
	}
	text += " Resolve this once you have read it."
	_, _, _ = s.send(sendRequest{From: egzoSender, To: "agent:" + op.Parent, Subject: subject, Text: text, Key: "operation:" + op.ID, Notice: noticeOperation})
}

// streamOperations is the link following the operations: each one a JSON line, handed to one follower. An operation it was handed and
// did not say the end of when it goes away has failed.
func (s *server) streamOperations(w http.ResponseWriter, r *http.Request) {
	s.ops.init()
	s.ops.mu.Lock()
	s.ops.followers++
	s.ops.mu.Unlock()
	var handed []string
	defer func() {
		s.ops.mu.Lock()
		s.ops.followers--
		s.ops.mu.Unlock()
		for _, id := range handed {
			s.endOperation(id, "", "the project's link went away before it said how it ended: see list_agents")
		}
	}()
	flusher, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	encoder := json.NewEncoder(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case op := <-s.ops.queue:
			handed = append(handed, op.ID)
			if err := encoder.Encode(op.Operation); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// operationDone is the link saying how an operation ended: {"agent": the agent, "error": why it failed}.
func (s *server) operationDone(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Agent string `json:"agent"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil || body.Agent != "" && !names.Instance(body.Agent) {
		http.Error(w, "expected {\"agent\": name, \"error\": why it failed}", http.StatusBadRequest)
		return
	}
	if body.Error == "" && body.Agent == "" {
		http.Error(w, "an operation that worked names its agent", http.StatusBadRequest)
		return
	}
	if !s.endOperation(r.PathValue("id"), body.Agent, body.Error) {
		http.Error(w, "no such operation: it ended already", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// spawnsOf is what the instances of a template may spawn, as the published templates say.
func (s *server) spawnsOf(template string) []string {
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if err != nil {
		return nil
	}
	var published struct {
		Templates map[string]struct{ Agent struct{ Spawns []string } }
	}
	if json.Unmarshal(data, &published) != nil {
		return nil
	}
	return published.Templates[template].Agent.Spawns
}

// spawnAgent is an agent asking for a new agent: of a template its own template's spawns: lists, or of its own for self. The new agent is
// its own, and gets the task as a request from it.
func (s *server) spawnAgent(parent, template, name, subject, task string) (operationResult, error) {
	id, ok := s.readIdentity(parent)
	if !ok {
		return operationResult{}, &apiError{http.StatusConflict, "your template is not known yet: run `egzo project up`"}
	}
	spawns := s.spawnsOf(id.Template)
	if template == spawnSelf {
		template = id.Template
	}
	if !slices.Contains(spawns, template) && !(template == id.Template && slices.Contains(spawns, spawnSelf)) {
		if len(spawns) == 0 {
			return operationResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may not spawn agents: it has no spawns:", id.Template)}
		}
		return operationResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may spawn only %s, not %q", id.Template, strings.Join(spawns, ", "), template)}
	}
	if name != "" && !names.Instance(name) {
		return operationResult{}, badRequest("%q cannot be an agent's name", name)
	}
	if !validSubject(subject) {
		return operationResult{}, badRequest("%s", badSubject)
	}
	if !validText(task) {
		return operationResult{}, badRequest("the task: %s", textTooLong)
	}
	return s.operate(&operation{Operation: Operation{Verb: verbSpawn, Parent: parent, Agent: name, Template: template}, subject: subject, task: task})
}

// operateAgent is an agent starting, stopping or removing an agent it spawned, and only one of those.
func (s *server) operateAgent(parent, verb, agent string) (operationResult, error) {
	if !s.spawnedBy(parent, agent) {
		return operationResult{}, &apiError{http.StatusNotFound, fmt.Sprintf("no agent %q that you spawned: you operate only the agents you spawned (list_agents)", agent)}
	}
	return s.operate(&operation{Operation: Operation{Verb: verb, Parent: parent, Agent: agent}})
}

// spawnedBy reports whether parent spawned agent.
func (s *server) spawnedBy(parent, agent string) bool {
	if !names.Instance(agent) || !s.knownAgent(agent) {
		return false
	}
	id, ok := s.readIdentity(agent)
	return ok && id.Starter == "agent:"+parent
}

// childrenOf is list_agents: the agents parent spawned, with what the control sidecar knows of each.
func (s *server) childrenOf(parent string) []AgentStatus {
	out := []AgentStatus{}
	for _, status := range s.agentStatuses() {
		if s.spawnedBy(parent, status.Agent) {
			out = append(out, status)
		}
	}
	return out
}
