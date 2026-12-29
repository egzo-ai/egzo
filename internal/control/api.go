// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

// server holds the control sidecar's state on its volume. It is the operator API: reached only
// through `engine exec`, never from the network.
type server struct {
	dir    string
	mu     sync.Mutex
	events *store
	// deliveryMu makes activity changes, claims and acknowledgements one at a time, so two of them
	// never decide from the same state.
	deliveryMu sync.Mutex
	rateMu     sync.Mutex
	sends      map[string][]time.Time
	buckets    map[string]*bucket
	// sendMu makes the checks of a send and its write one step.
	sendMu sync.Mutex
	// access keeps what each agent may reach (access.go).
	access accessStore
	// people keeps what the hub says of the project's starters (people.go).
	people people
	key    []byte // the project key, read once
	// exposureMu makes reading and changing an agent's exposures one step.
	exposureMu sync.Mutex
	// localMax is how many ports may be open for the local machine at once in the project; zero means local ports are off.
	localMax int
	// ops are the operations agents asked for, waiting for the link (operations.go).
	ops operations
	// jobs are the job requests agents made, waiting for a person's approval (jobs.go).
	jobs jobs
	// features are the link's features in use with the hub, as the link last said (jobs.go): a tool whose feature the hub lacks is
	// refused before a request is made. featuresKnown is false before the link says anything.
	featuresMu    sync.Mutex
	features      []string
	featuresKnown bool
	// registry is signalled when an agent is registered or removed, so the status log writes the new list.
	registry chan struct{}
}

// registryChanged tells the status log the list of agents changed.
func (s *server) registryChanged() {
	select {
	case s.registry <- struct{}{}:
	default:
	}
}

func newServer(dir string) (*server, error) {
	events, err := openStore(dir)
	if err != nil {
		return nil, err
	}
	localMax, _ := strconv.Atoi(os.Getenv("EGZO_LOCAL_MAX_EXPOSED")) // absent or unreadable: local ports are off
	srv := &server{dir: dir, events: events, registry: make(chan struct{}, 1), localMax: max(localMax, 0), ops: newOperations(), jobs: newJobs()}
	srv.loadJobs()
	srv.loadFeatures()
	return srv, nil
}

func ensureState(dir string) error { return os.MkdirAll(dir, 0o755) }

func (s *server) handler() http.Handler {
	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	// Everything else is versioned: the hub and the CLI may be built from different releases.
	mux := http.NewServeMux()
	root.Handle("/v1/", http.StripPrefix("/v1", mux))
	mux.HandleFunc("GET /about", s.about)
	mux.HandleFunc("GET /tokens/{id}", s.token)
	mux.HandleFunc("PUT /specs/current", s.putCurrentSpec)
	mux.HandleFunc("GET /specs/current", s.getCurrentSpec)
	mux.HandleFunc("PUT /specs/{hash}", s.putSpec)
	mux.HandleFunc("GET /specs/{hash}", s.getSpec)
	mux.HandleFunc("GET /specs", s.listSpecs)
	mux.HandleFunc("GET /events", s.streamEvents)
	mux.HandleFunc("POST /messages", s.enqueue)
	mux.HandleFunc("GET /messages", s.listMessages)
	mux.HandleFunc("GET /messages/{id}", s.getMessage)
	mux.HandleFunc("POST /messages/{id}/resolve", s.resolveForOperator)
	mux.HandleFunc("POST /messages/{id}/archive", s.archiveForOperator)
	mux.HandleFunc("POST /messages/{id}/undelivered", s.reportUndelivered)
	mux.HandleFunc("GET /agents", s.agents)
	mux.HandleFunc("PUT /agents/{id}", s.registerAgent)
	mux.HandleFunc("DELETE /agents/{id}", s.unregisterAgent)
	mux.HandleFunc("PUT /agents/{id}/ports", s.putPorts)
	mux.HandleFunc("PUT /access", s.putAccess)
	mux.HandleFunc("PUT /identities", s.putIdentities)
	mux.HandleFunc("PUT /people", s.putPeople)
	mux.HandleFunc("PUT /agents/{id}/task", s.putTask)
	mux.HandleFunc("GET /operations", s.streamOperations)
	mux.HandleFunc("POST /operations/{id}/done", s.operationDone)
	mux.HandleFunc("GET /jobs/approving", s.listApprovingJobs)
	mux.HandleFunc("GET /jobs/running", s.jobRunningList)
	mux.HandleFunc("GET /jobs/{id}/state", s.getJobState)
	mux.HandleFunc("PUT /features", s.putFeatures)
	mux.HandleFunc("GET /jobs/approved", s.jobApprovedList)
	mux.HandleFunc("GET /jobs/{id}", s.jobRunRecord)
	mux.HandleFunc("POST /jobs/{id}/running", s.jobRunning)
	mux.HandleFunc("POST /jobs/{id}/done", s.jobEnded)
	mux.HandleFunc("POST /jobs/{id}/kill", s.jobKill)
	mux.HandleFunc("POST /jobs/{id}/approve", s.jobApprove)
	mux.HandleFunc("POST /jobs/{id}/approved", s.jobApproved)
	mux.HandleFunc("POST /jobs/{id}/deny", s.jobDeny)
	mux.HandleFunc("POST /jobs/{id}/failed", s.jobFailed)
	mux.HandleFunc("PUT /templates", s.putTemplates)
	mux.HandleFunc("GET /templates", s.getTemplates)
	mux.HandleFunc("PUT /preview-template", s.putPreviewTemplate)
	return root
}

// projectKey is a random key created on first use. Per-agent tokens are derived from it, so they
// are stable across `up` runs for as long as the control volume exists, without anything being
// stored per agent.
func (s *server) projectKey() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key != nil {
		return s.key, nil
	}
	path := filepath.Join(s.dir, "key")
	key, err := os.ReadFile(path)
	switch {
	case err == nil && len(key) == 32:
		s.key = key
		return key, nil
	case err == nil:
		// Never replace it: a new key would change every token without anyone being told.
		return nil, fmt.Errorf("the project key %s is damaged (%d bytes, want 32): restore it, or delete it to issue new tokens", path, len(key))
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	// Written under a temporary name and then linked into place: the link fails when another sidecar on
	// the same volume got there first, so exactly one key is ever created, and it is never half written.
	temp, err := os.CreateTemp(s.dir, "key.*.tmp")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(temp.Name()) }() // best effort: gone already when it worked
	if _, err := temp.Write(fresh); err != nil {
		_ = temp.Close() // best effort: a failed close changes nothing
		return nil, err
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close() // best effort: a failed close changes nothing
		return nil, err
	}
	if err := temp.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		winner, err := os.ReadFile(path)
		if err != nil || len(winner) != 32 {
			return nil, fmt.Errorf("the project key %s is damaged", path)
		}
		s.key = winner
		return winner, nil
	}
	s.key = fresh
	return fresh, nil
}

// AgentToken derives the token that identifies an agent to the proxy and the control sidecar. The nonce is
// the one the agent's registration holds: a new instance of the same name gets another, so a token that
// leaked out of a removed instance opens nothing.
func AgentToken(key []byte, agent, nonce string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("agent:" + agent + ":" + nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

// agentToken is the token of an agent: stable while the agent stays registered, whatever restarts.
func (s *server) agentToken(agent string) (string, error) {
	key, err := s.projectKey()
	if err != nil {
		return "", err
	}
	path, ok := s.agentFile(agent)
	if !ok {
		return "", errors.New("invalid agent name")
	}
	nonce, _ := os.ReadFile(path)
	return AgentToken(key, agent, strings.TrimSpace(string(nonce))), nil
}

func (s *server) token(w http.ResponseWriter, r *http.Request) {
	agent := r.PathValue("id")
	if !names.InstanceID(agent) {
		http.Error(w, "invalid agent id", http.StatusBadRequest)
		return
	}
	if !s.knownAgent(agent) {
		http.Error(w, fmt.Sprintf("no agent %s in this project", agent), http.StatusNotFound)
		return
	}
	token, err := s.agentToken(agent)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = io.WriteString(w, token) // the client went away: nothing to tell it
}

func (s *server) specPath(hash string) (string, bool) {
	if !names.Hash(hash) {
		return "", false
	}
	return filepath.Join(s.dir, "specs", hash+".yaml"), true
}

// maxSpecSize bounds one snapshot, and maxSpecs how many are kept.
const (
	maxSpecSize = 4 << 20
	maxSpecs    = 50
)

func (s *server) putSpec(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	path, ok := s.specPath(hash)
	if !ok {
		http.Error(w, "invalid hash", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSpecSize))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "the snapshot is larger than the limit", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != hash {
		http.Error(w, "the snapshot is not the one this hash names", http.StatusBadRequest)
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	temp, err := os.CreateTemp(dir, "spec.*.tmp")
	if err == nil {
		defer func() { _ = os.Remove(temp.Name()) }() // best effort: gone already when it worked
		_, err = temp.Write(body)
		if closeErr := temp.Close(); err == nil {
			err = closeErr
		}
	}
	if err == nil {
		err = os.Chmod(temp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.setCurrentSpec(hash, path); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	retireSpecs(dir, maxSpecs)
	w.WriteHeader(http.StatusNoContent)
}

// currentSpecPath holds the hash of the snapshot the latest `up` applied. Which one that is cannot be told from the snapshots: a change
// that leaves the control sidecar as it is stores a snapshot that holds the same control config hash as the one before, and a project can
// go back to a configuration it had before, whose snapshot is stored already.
func (s *server) currentSpecPath() string { return filepath.Join(s.dir, "spec-current") }

// setCurrentSpec records hash as the current snapshot, and makes it the newest, so that it is the last to be retired.
func (s *server) setCurrentSpec(hash, path string) error {
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		return err
	}
	return writeAtomic(s.currentSpecPath(), []byte(hash+"\n"))
}

// putCurrentSpec says which stored snapshot the project now runs: `up` sends it every time, also when the snapshot was stored before.
func (s *server) putCurrentSpec(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 256))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hash := strings.TrimSpace(string(body))
	path, ok := s.specPath(hash)
	if !ok {
		http.Error(w, "invalid hash", http.StatusBadRequest)
		return
	}
	// a snapshot that is not stored, or was retired since, cannot be current
	if err := s.setCurrentSpec(hash, path); errors.Is(err, os.ErrNotExist) {
		http.Error(w, "no snapshot "+hash+" is stored", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getCurrentSpec answers the hash of the snapshot the latest `up` applied: the one it recorded while that is still stored, else the newest.
// With none stored, it answers nothing (204), which is not an error: the project has not been up yet.
func (s *server) getCurrentSpec(w http.ResponseWriter, r *http.Request) {
	if data, err := os.ReadFile(s.currentSpecPath()); err == nil {
		hash := strings.TrimSpace(string(data))
		if path, ok := s.specPath(hash); ok {
			if _, err := os.Stat(path); err == nil {
				_, _ = io.WriteString(w, hash+"\n") // the client went away: nothing to tell it
				return
			}
		}
	}
	entries, _ := os.ReadDir(filepath.Join(s.dir, "specs"))
	newest, newestTime := "", time.Time{}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		if newest == "" || info.ModTime().After(newestTime) {
			newest, newestTime = strings.TrimSuffix(entry.Name(), ".yaml"), info.ModTime()
		}
	}
	if newest == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	_, _ = io.WriteString(w, newest+"\n") // the client went away: nothing to tell it
}

// retireSpecs keeps the newest `keep` snapshots.
func retireSpecs(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	type snapshot struct {
		name string
		time time.Time
	}
	var all []snapshot
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && strings.HasSuffix(entry.Name(), ".yaml") {
			all = append(all, snapshot{entry.Name(), info.ModTime()})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].time.After(all[j].time) })
	for i := keep; i < len(all); i++ {
		_ = os.Remove(filepath.Join(dir, all[i].name)) // best effort: what is left is cleaned up next time
	}
}

func (s *server) getSpec(w http.ResponseWriter, r *http.Request) {
	path, ok := s.specPath(r.PathValue("hash"))
	if !ok {
		http.Error(w, "invalid hash", http.StatusBadRequest)
		return
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(data) // the client went away: nothing to tell it
}

func (s *server) listSpecs(w http.ResponseWriter, r *http.Request) {
	entries, _ := os.ReadDir(filepath.Join(s.dir, "specs"))
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, strings.TrimSuffix(entry.Name(), ".yaml"))
	}
	sort.Strings(names)
	_, _ = io.WriteString(w, strings.Join(names, "\n")) // the client went away: nothing to tell it
	if len(names) > 0 {
		_, _ = io.WriteString(w, "\n") // the client went away: nothing to tell it
	}
}

// streamEvents writes the event stream as JSON lines; with follow=1 it stays open for new events. A negative after, only what comes
// next, begins with a line {"type":"start","seq":N}: where that is, so that a reader who follows again resumes there and misses nothing.
func (s *server) streamEvents(w http.ResponseWriter, r *http.Request) {
	asked, _ := strconv.Atoi(r.URL.Query().Get("after"))
	after := s.events.start(asked)
	agent := r.URL.Query().Get("agent")
	follow := r.URL.Query().Get("follow") == "1"
	flusher, _ := w.(http.Flusher)
	encoder := json.NewEncoder(w)
	if asked < 0 {
		_ = encoder.Encode(map[string]any{"type": "start", "seq": after}) // the client went away: the next write says so
	}
	for {
		events, wake := s.events.since(after, agent)
		for _, event := range events {
			_ = encoder.Encode(event) // the client went away: the next write says so
			after = event.Seq
		}
		if flusher != nil {
			flusher.Flush()
		}
		if !follow {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		}
	}
}

// enqueue is a person sending a request to an agent: the CLI, and later the hub for its users.
func (s *server) enqueue(w http.ResponseWriter, r *http.Request) {
	var body struct {
		To        string `json:"to"`
		From      string `json:"from"`
		Subject   string `json:"subject"`
		Text      string `json:"text"`
		Interrupt bool   `json:"interrupt"`
		Key       string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, "expected {\"to\": \"agent:<name or id>\", \"text\": message}", http.StatusBadRequest)
		return
	}
	if body.From == "" {
		body.From = "operator"
	}
	to, err := s.resolveSendAddress(body.To)
	if err != nil {
		fail(w, err)
		return
	}
	// an agent sends only the task of an agent it spawned, which the link's spawn gives for it (keyed spawn:<instance id>)
	if !names.Actor(body.From, "user", "agent") || !isHuman(body.From) && !(strings.HasPrefix(body.Key, "spawn:") && s.spawnedBy(agentOf(body.From), agentOf(to))) {
		http.Error(w, "from must be operator or user:<id>, or the agent that spawned the recipient", http.StatusBadRequest)
		return
	}
	message, event, err := s.send(sendRequest{From: body.From, To: to, Subject: body.Subject, Text: body.Text, Interrupt: body.Interrupt, Key: body.Key})
	if err != nil {
		fail(w, err)
		return
	}
	reply := map[string]any{"id": message.ID}
	if event.Seq > 0 {
		reply["seq"] = event.Seq
	}
	_ = json.NewEncoder(w).Encode(reply) // the client went away: nothing to tell it
}

// listMessages is `egzo message ls`: the open requests and questions, or with all=1 everything. agent=
// narrows it to the messages an agent sent or received, kind= to one kind.
func (s *server) listMessages(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	agent, kind, all := query.Get("agent"), query.Get("kind"), query.Get("all") == "1"
	messages := s.events.selectMessages(func(m Message) bool {
		if agent != "" && m.To != "agent:"+agent && m.From != "agent:"+agent {
			return false
		}
		if kind != "" && m.Kind != kind {
			return false
		}
		if all {
			return true
		}
		return (m.Kind == kindRequest || m.Kind == kindQuestion) && m.State != stateResolved && !m.Archived
	})
	_ = json.NewEncoder(w).Encode(messages) // the client went away: nothing to tell it
}

func (s *server) getMessage(w http.ResponseWriter, r *http.Request) {
	message, ok := s.events.message(r.PathValue("id"))
	if !ok {
		http.Error(w, errNoSuchMessage.Text, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(message) // the client went away: nothing to tell it
}

// archiveForOperator is a person archiving a message an agent sent them, without answering it or notifying the agent.
func (s *server) archiveForOperator(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Actor string `json:"actor"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, "expected {\"actor\": \"operator or user:<id>\"}", http.StatusBadRequest)
		return
	}
	if body.Actor == "" {
		body.Actor = "operator"
	}
	if !names.Actor(body.Actor, "user", "agent") || !isHuman(body.Actor) {
		http.Error(w, "invalid actor", http.StatusBadRequest)
		return
	}
	if err := s.archiveForPerson(body.Actor, r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resolveForOperator is a person answering a question or closing a request addressed to them. It answers the resolution's id, and
// already: true when the person had resolved it before, in which case nothing changed (see resolveForPerson).
func (s *server) resolveForOperator(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Actor   string `json:"actor"`
		Text    string `json:"text"`
		Outcome string `json:"outcome"`
		Key     string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, "expected {\"text\": answer, \"outcome\": done|declined|failed}", http.StatusBadRequest)
		return
	}
	if body.Actor == "" {
		body.Actor = "operator"
	}
	if body.Outcome == "" {
		body.Outcome = "done"
	}
	if !names.Actor(body.Actor, "user", "agent") || !isHuman(body.Actor) {
		http.Error(w, "invalid actor", http.StatusBadRequest)
		return
	}
	resolution, already, err := s.resolveForPerson(body.Actor, r.PathValue("id"), body.Text, body.Outcome, body.Key)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"id": resolution, "already": already})
}

func (s *server) agents(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(s.agentStatuses()) // the client went away: nothing to tell it
}

// agentRegistration is what the control sidecar keeps of a live agent by its instance id: the name to show and resolve
// typed names against, and the nonce its token is derived with.
type agentRegistration struct {
	Name  string `json:"name"`
	Nonce string `json:"nonce"`
}

// agentFile is the registration of one agent: a file of its own, keyed by instance id, so adding and removing agents never
// reads, rewrites or races over a list.
func (s *server) agentFile(id string) (string, bool) {
	if !names.InstanceID(id) {
		return "", false
	}
	return filepath.Join(s.dir, "agents", id), true
}

func (s *server) readAgentRegistration(id string) (agentRegistration, bool) {
	path, ok := s.agentFile(id)
	if !ok {
		return agentRegistration{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return agentRegistration{}, false
	}
	var reg agentRegistration
	if json.Unmarshal(data, &reg) != nil || reg.Name == "" || reg.Nonce == "" {
		return agentRegistration{}, false
	}
	return reg, true
}

// agentName is the name of the live agent of id, empty when it is not registered.
func (s *server) agentName(id string) string {
	reg, _ := s.readAgentRegistration(id)
	return reg.Name
}

// agentIDByName finds the live agent of name. Names are unique among the live instances of a project.
func (s *server) agentIDByName(name string) (string, bool) {
	for _, id := range s.projectAgents() {
		if reg, ok := s.readAgentRegistration(id); ok && reg.Name == name {
			return id, true
		}
	}
	return "", false
}

// registerAgent makes an agent known by its instance id: messages can be sent to it and its name resolves while it lives.
// Registering twice keeps the nonce: the agent is the same agent.
func (s *server) registerAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path, ok := s.agentFile(id)
	if !ok {
		http.Error(w, "invalid agent id", http.StatusBadRequest)
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "expected a JSON body {\"name\": the agent's name}", http.StatusBadRequest)
		return
	}
	if body.Name != "" && !names.Instance(body.Name) {
		http.Error(w, fmt.Sprintf("%q is not an agent name", body.Name), http.StatusBadRequest)
		return
	}
	existing, existed := s.readAgentRegistration(id)
	if !existed && body.Name == "" {
		http.Error(w, "a new agent needs a name", http.StatusBadRequest)
		return
	}
	reg := existing
	if body.Name != "" {
		reg.Name = body.Name
	}
	if existed && reg.Name != existing.Name {
		http.Error(w, "an agent's name cannot change", http.StatusBadRequest)
		return
	}
	if !existed {
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		reg = agentRegistration{Name: body.Name, Nonce: hex.EncodeToString(nonce)}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data, _ := json.Marshal(reg)
	if err := writeAtomic(path, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.registryChanged()
	w.WriteHeader(http.StatusNoContent)
}

// unregisterAgent forgets an agent: nothing more can be sent to it, what was still asked of it is closed as failed (the
// sender is told), and its status disappears. Unknown ids are fine.
func (s *server) unregisterAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path, ok := s.agentFile(id)
	if !ok {
		http.Error(w, "invalid agent id", http.StatusBadRequest)
		return
	}
	name := s.agentName(id)
	// A send that already found the agent registered finishes before the agent is retired.
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	registered := s.knownAgent(id)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.forgetExposures(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.forgetAccess(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.forgetIdentity(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.forgetTask(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !registered {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := s.retire(id, name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.registryChanged()
	w.WriteHeader(http.StatusNoContent)
}

// projectAgents lists the registered agents' instance ids, sorted.
func (s *server) projectAgents() []string {
	entries, err := os.ReadDir(filepath.Join(s.dir, "agents"))
	if err != nil {
		return nil
	}
	agents := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && names.InstanceID(entry.Name()) {
			agents = append(agents, entry.Name())
		}
	}
	sort.Strings(agents)
	return agents
}

// knownAgent reports whether id is a registered agent of the project.
func (s *server) knownAgent(id string) bool {
	path, ok := s.agentFile(id)
	if !ok {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// resolveAgentTyped turns an agent argument a person or an agent typed, a name or agent:<id> or a bare id, into the live
// agent's instance id. A valid instance id that is not a live agent is "that agent was removed".
func (s *server) resolveAgentTyped(raw string) (string, error) {
	value := raw
	if prefix, after, found := strings.Cut(raw, ":"); found {
		if prefix != "agent" {
			return "", badRequest("%q is not an agent: use an agent's name or agent:<instance id>", raw)
		}
		value = after
	}
	if names.InstanceID(value) {
		if s.knownAgent(value) {
			return value, nil
		}
		return "", &apiError{http.StatusNotFound, fmt.Sprintf("agent %s: that agent was removed", value)}
	}
	if !names.Instance(value) {
		return "", badRequest("%q is not an agent's name or instance id", raw)
	}
	id, ok := s.agentIDByName(value)
	if !ok {
		return "", &apiError{http.StatusNotFound, fmt.Sprintf("no agent %q in this project", value)}
	}
	return id, nil
}

// resolveSendAddress turns a message address a sender typed into the stored form: agent:<instance id>, user:<id>, operator.
// An agent name becomes the live agent's id at that moment; a removed id fails clearly.
func (s *server) resolveSendAddress(raw string) (string, error) {
	if raw == "operator" {
		return raw, nil
	}
	if strings.HasPrefix(raw, "user:") && names.Actor(raw, "user") {
		return raw, nil
	}
	if strings.HasPrefix(raw, "agent:") {
		id, err := s.resolveAgentTyped(raw)
		if err != nil {
			if failure, ok := err.(*apiError); ok {
				return "", failure
			}
			return "", badRequest("%s", err.Error())
		}
		return "agent:" + id, nil
	}
	return "", badRequest("%q is not an address: use operator, user:<id> or agent:<name or instance id>", raw)
}

// maxTemplates bounds the published templates.
const maxTemplates = 4 << 20

// putTemplates stores the templates `up` published: what a spawn instantiates. The body is opaque to
// the control sidecar.
func (s *server) putTemplates(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTemplates))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "the templates are larger than the limit", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(body) == 0 {
		http.Error(w, "no templates", http.StatusBadRequest)
		return
	}
	temp, err := os.CreateTemp(s.dir, "templates.*.tmp")
	if err == nil {
		defer func() { _ = os.Remove(temp.Name()) }() // best effort: gone already when it worked
		_, err = temp.Write(body)
		if closeErr := temp.Close(); err == nil {
			err = closeErr
		}
	}
	if err == nil {
		err = os.Chmod(temp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(temp.Name(), filepath.Join(s.dir, "templates.json"))
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) getTemplates(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "no templates published: run `egzo project up`", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(data) // the client went away: nothing to tell it
}
