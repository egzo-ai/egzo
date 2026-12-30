// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
)

// An operation is an agent asking to spawn an agent, or to start, stop or remove one it spawned (#302). Control checks the template's
// spawns: and who owns what, and hands it to the project's link, which follows GET /v1/operations, does it with the engine, and says how it
// ended with POST /v1/operations/{id}/done. Agents never reach the engine.

const (
	verbSpawn       = "spawn"
	spawnSelf       = "self"      // in spawns:, another instance of the template itself
	noticeOperation = "operation" // egzo telling an agent how an operation ended
	maxOperations   = 64
)

// doneWords and verbWords are how a notice names an operation that was done, and one that could not be: words for people.
var (
	doneWords = map[string]string{verbSpawn: "Spawned", "start": "Started", "stop": "Stopped", "rm": "Removed"}
	verbWords = map[string]string{verbSpawn: "spawn", "start": "start", "stop": "stop", "rm": "remove"}
)

// operationDeadline is how long the link has to say how an operation ended: longer than a slow spawn (a clone, an image to pull), and
// what ends one a link took and never finished.
var operationDeadline = 10 * time.Minute

var errNoLink = &apiError{http.StatusServiceUnavailable, "no link is running in this project: agents spawn agents only in a project linked to a hub"}

// operationResult is what the agent is told at once: the operation is accepted, and egzo tells how it ended in a message.
// AgentName is the name of the agent asked for or operated, for display; stored references are instance ids.
type operationResult struct {
	ID        string `json:"id"`
	AgentName string `json:"agent_name,omitempty"`
	Note      string `json:"note"`
}

// openOperation is an operation until it ends, or its deadline.
type openOperation struct {
	hublink.Operation
	timer *time.Timer
}

// operations wait for the link. One follower is current: the newest, which ends the one before (an `engine exec` client that went
// away can leave its request running in the sidecar).
type operations struct {
	mu       sync.Mutex
	queue    chan hublink.Operation
	open     map[string]*openOperation
	follower int                // the current follower; 0: none
	stop     context.CancelFunc // ends it
}

func newOperations() operations {
	return operations{queue: make(chan hublink.Operation, maxOperations), open: map[string]*openOperation{}}
}

// hasLink says whether a link is following the operations, as the job check asks before it accepts a request that only a link can
// prepare and a person can approve.
func (s *server) hasLink() bool {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	return s.ops.follower != 0
}

// operate hands an operation to the link. Its end comes to the parent as a notice from egzo.
func (s *server) operate(op hublink.Operation, agentName string) (operationResult, error) {
	op.ID = "o" + newMessageID()[1:]
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if s.ops.follower == 0 {
		return operationResult{}, errNoLink
	}
	select {
	case s.ops.queue <- op:
	default:
		return operationResult{}, tooMany("operations")
	}
	s.ops.open[op.ID] = &openOperation{Operation: op, timer: time.AfterFunc(operationDeadline, func() {
		s.endOperation(op.ID, "", "", fmt.Sprintf("the project's link did not say how it ended within %s", operationDeadline))
	})}
	return operationResult{ID: op.ID, AgentName: agentName, Note: "accepted: egzo sends you a message when it has ended. To wait for it, end your turn."}, nil
}

// endOperation is how an operation ended, which egzo tells the parent. agentID and agentName are the target agent when it is
// known; it reports false for one that is not open.
func (s *server) endOperation(id, agentID, agentName, failure string) bool {
	s.ops.mu.Lock()
	op, ok := s.ops.open[id]
	delete(s.ops.open, id)
	s.ops.mu.Unlock()
	if !ok {
		return false
	}
	op.timer.Stop()
	if agentName == "" && agentID != "" {
		agentName = s.agentName(agentID)
	}
	if agentName == "" {
		agentName = op.Name
	}
	what := agentName
	switch {
	case op.Template != "" && what == "":
		what = "a " + op.Template
	case op.Template != "":
		what = what + " (" + op.Template + ")"
	}
	// The subject says the outcome in plain words: people read it in the hub's list of messages, not only the parent.
	subject := doneWords[op.Verb] + " " + what
	text := subject + "."
	if failure != "" {
		subject = "Could not " + verbWords[op.Verb] + " " + what + ": " + failure
		text = subject + "."
	} else {
		if op.Verb == verbSpawn {
			text += " It has your task as a request from you."
		}
		_, _ = s.events.append(Event{Type: "agent." + op.Verb, AgentID: agentID, AgentName: agentName, Actor: "agent:" + op.ParentID, Text: op.Template}) // for the hub's audit log
	}
	if r := []rune(subject); len(r) > maxSubject {
		subject = string(r[:maxSubject-1]) + "…"
	}
	_, _, _ = s.send(sendRequest{From: egzoSender, To: "agent:" + op.ParentID, Subject: subject, Text: text + " Resolve this once read.",
		Key: "operation:" + op.ID, Notice: noticeOperation})
	return true
}

// streamOperations is the link following the operations, a JSON line each. It replaces the follower before it. What a follower took
// stays open when it goes away: the link that took it may still say how it ended (a stream that broke), else its deadline ends it.
func (s *server) streamOperations(w http.ResponseWriter, r *http.Request) {
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	s.ops.mu.Lock()
	if s.ops.stop != nil {
		s.ops.stop()
	}
	s.ops.follower++
	me := s.ops.follower
	s.ops.stop = stop
	s.ops.mu.Unlock()
	defer func() {
		s.ops.mu.Lock()
		if s.ops.follower == me {
			s.ops.follower, s.ops.stop = 0, nil
		}
		s.ops.mu.Unlock()
	}()
	flusher, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	for {
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-ctx.Done():
			return
		case op := <-s.ops.queue:
			s.ops.mu.Lock()
			_, ok := s.ops.open[op.ID]
			current := s.ops.follower == me
			s.ops.mu.Unlock()
			if !current { // replaced as it took it: the current follower gets it
				select {
				case s.ops.queue <- op:
				default:
					s.endOperation(op.ID, "", "", "too many operations at once")
				}
				return
			}
			if ok && json.NewEncoder(w).Encode(op) != nil {
				return
			}
		}
	}
}

// operationDone is the link saying how an operation ended: {"agent_id", "agent_name", "error"}.
func (s *server) operationDone(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AgentID   string `json:"agent_id"`
		AgentName string `json:"agent_name"`
		Error     string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil ||
		body.AgentID != "" && !names.InstanceID(body.AgentID) ||
		body.AgentName != "" && !names.Instance(body.AgentName) {
		http.Error(w, `expected {"agent_id": instance id, "agent_name": name, "error": why it failed}`, http.StatusBadRequest)
		return
	}
	if !s.endOperation(r.PathValue("id"), body.AgentID, body.AgentName, body.Error) {
		http.Error(w, "no such operation", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// publishedTemplate is one template as `up` published it: what `agents` shows of it, and what its agents may spawn and request.
type publishedTemplate struct {
	Agent struct {
		Harness string
		Model   string
		Spawns  []string
		Jobs    []string
	}
	Hub bool
}

// publishedFile is what `up` wrote to the control sidecar's templates.json, read once per call site that needs it.
type publishedFile struct {
	Templates   map[string]publishedTemplate
	Hub         bool
	Jobs        map[string]config.ResolvedJob
	JobProfiles map[string]*config.ResolvedProfile
	FeaturesOff []string
}

// readPublished reads the templates `up` published. A missing or unreadable file is an empty published file and why.
func (s *server) readPublished() (publishedFile, error) {
	var published publishedFile
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if err != nil {
		return published, err
	}
	if err := json.Unmarshal(data, &published); err != nil {
		return publishedFile{}, err
	}
	return published, nil
}

// uniqueKnown keeps each name in list once, in order, among those known accepts (nil accepts every name).
func uniqueKnown(list []string, known func(string) bool) []string {
	out := []string{}
	for _, name := range list {
		if (known == nil || known(name)) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// templateInfos is every template of the project, sorted: what `agents` shows of each, and what its agents may spawn and run.
func templateInfos(published publishedFile) []TemplateInfo {
	out := []TemplateInfo{}
	for name, template := range published.Templates {
		out = append(out, TemplateInfo{Name: name, Harness: template.Agent.Harness, Model: template.Agent.Model,
			CanSpawn: resolveSpawns(name, template.Agent.Spawns), CanRunJobs: resolveJobs(template.Agent.Jobs, published.Jobs)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// publishedTemplates is every template of the project, as `up` published them: what `agents` shows of each, and what its agents may
// spawn. It reads templates.json each time, as `up` may have published new ones since the last call.
func (s *server) publishedTemplates() []TemplateInfo {
	published, err := s.readPublished()
	if err != nil {
		return []TemplateInfo{}
	}
	return templateInfos(published)
}

// resolveSpawns turns a template's spawns: into the names its agents may pass to spawn_agent: self becomes the template's own name,
// each once. An empty list means its agents cannot spawn.
func resolveSpawns(template string, spawns []string) []string {
	resolved := make([]string, 0, len(spawns))
	for _, name := range spawns {
		if name == spawnSelf {
			name = template
		}
		resolved = append(resolved, name)
	}
	return uniqueKnown(resolved, nil)
}

// resolveJobs is a template's jobs: list as `agents` shows it: each job template of the project once, and nothing that is not one.
func resolveJobs(jobs []string, templates map[string]config.ResolvedJob) []string {
	return uniqueKnown(jobs, func(name string) bool { _, ok := templates[name]; return ok })
}

// spawnsOfAgent is what an agent may spawn: its template's spawns:, with self made the template's own name, as the published templates
// say. Empty when the agent or its template is not known.
func (s *server) spawnsOfAgent(agent string) []string {
	id, _ := s.readIdentity(agent)
	return canSpawn(s.publishedTemplates(), id.Template)
}

// canSpawn is what an agent of template may spawn, among the published templates.
func canSpawn(templates []TemplateInfo, template string) []string {
	for _, t := range templates {
		if t.Name == template {
			return t.CanSpawn
		}
	}
	return []string{}
}

// spawnAgent is an agent asking for a new agent of a template its spawns: lists, or of its own for self. The new agent is its own, and
// gets the task as a request from it.
func (s *server) spawnAgent(parent, template, name, subject, task string) (operationResult, error) {
	spawns := s.spawnsOfAgent(parent)
	id, _ := s.readIdentity(parent)
	if template == spawnSelf {
		template = id.Template
	}
	if len(spawns) == 0 {
		return operationResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may not spawn agents: it has no spawns:", id.Template)}
	}
	if !slices.Contains(spawns, template) {
		return operationResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may spawn only %s, not %q (its spawns:)", id.Template,
			strings.Join(spawns, ", "), template)}
	}
	if name != "" && !names.Instance(name) {
		return operationResult{}, badRequest("%q cannot be an agent's name", name)
	}
	if !validSubject(subject) || !validText(task) {
		return operationResult{}, badRequest("%s; the task: %s", badSubject, textTooLong)
	}
	return s.operate(hublink.Operation{Verb: verbSpawn, ParentID: parent, Name: name, Template: template, Subject: subject, Task: task}, name)
}

// operateAgent is an agent starting, stopping or removing an agent it spawned. agent is typed: a name or agent:<instance id>.
func (s *server) operateAgent(parent, verb, agent string) (operationResult, error) {
	childID, err := s.resolveAgentTyped(agent)
	if err != nil {
		return operationResult{}, &apiError{http.StatusNotFound, fmt.Sprintf("no agent %q that you spawned", agent)}
	}
	if !s.spawnedBy(parent, childID) {
		return operationResult{}, &apiError{http.StatusNotFound, fmt.Sprintf("no agent %q that you spawned", agent)}
	}
	return s.operate(hublink.Operation{Verb: verb, ParentID: parent, AgentID: childID}, s.agentName(childID))
}

func (s *server) spawnedBy(parent, child string) bool {
	if !names.InstanceID(parent) || !names.InstanceID(child) || !s.knownAgent(child) {
		return false
	}
	childID, _ := s.readIdentity(child)
	me, _ := s.readIdentity(parent)
	return owns(parent, me, childID)
}

// owns says whether the agent parent (instance id), of identity me, spawned the agent of identity child: the child's actor is
// agent:<parent id> and its principal is the parent's. A name can come back; the id never does.
func owns(parent string, me, child Identity) bool {
	return child.Starter == "agent:"+parent && child.Principal == me.Principal
}

// canRunJobsOf is what an agent of template may run, among the published templates.
func canRunJobsOf(templates []TemplateInfo, template string) []string {
	for _, t := range templates {
		if t.Name == template {
			return t.CanRunJobs
		}
	}
	return []string{}
}
