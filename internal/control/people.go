// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// Person is what the hub says of one of its users who started agents of this project (the `people` verb): their name. A hub user is
// always reachable: what an agent sends them waits in their inbox on the hub.
type Person struct {
	Name string `json:"name"`
}

// maxPersonName is the longest name of a person, as the hub gives it.
const maxPersonName = 100

// people is what the hub last said of the project's starters.
type people struct {
	mu sync.Mutex
}

func (s *server) peopleFile() string { return filepath.Join(s.dir, "people.json") }

// readPeople is what the hub last said, by user:<id>; nothing when it never said.
func (s *server) readPeople() map[string]Person {
	out := map[string]Person{}
	data, err := os.ReadFile(s.peopleFile())
	if err != nil || json.Unmarshal(data, &out) != nil {
		return map[string]Person{}
	}
	return out
}

// putPeople takes what the hub says of the project's starters now, all of them: it replaces what it said before.
func (s *server) putPeople(w http.ResponseWriter, r *http.Request) {
	var body map[string]Person
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTemplates)).Decode(&body); err != nil {
		http.Error(w, "expected a JSON object of user:<id> to {name}", http.StatusBadRequest)
		return
	}
	for id, p := range body {
		if !strings.HasPrefix(id, "user:") || !names.Actor(id, "user") {
			http.Error(w, fmt.Sprintf("%q is not a hub user: user:<id>", id), http.StatusBadRequest)
			return
		}
		if !validPersonName(p.Name) {
			http.Error(w, fmt.Sprintf("the name of %s is not one line of at most %d characters", id, maxPersonName), http.StatusBadRequest)
			return
		}
	}
	s.people.mu.Lock()
	defer s.people.mu.Unlock()
	data, _ := json.Marshal(body)
	if err := os.MkdirAll(s.dir, 0o755); err == nil {
		err = writeAtomic(s.peopleFile(), data)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// knownPerson reports whether a hub user is one this project knows, so an agent cannot fill the log with messages to people who
// will never read them: one the hub listed (people.json), one who started an agent, or the other party of the thread re is part of.
func (s *server) knownPerson(address, re string) bool {
	if _, ok := s.readPeople()[address]; ok {
		return true
	}
	if re != "" {
		if parent, ok := s.events.message(re); ok && (parent.From == address || parent.To == address) {
			return true
		}
	}
	for _, agent := range s.projectAgents() {
		if identity, ok := s.readIdentity(agent); ok && identity.Starter == address {
			return true
		}
	}
	return false
}

func validPersonName(name string) bool {
	return len(name) <= maxPersonName && termsafe.Line(name) == name && !strings.ContainsAny(name, "\n\r")
}

// Creator is who started an agent, as `agents` shows it: their id and, when known, their name (a parent agent's or a hub user's).
type Creator struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// startedBy is who started an agent; nil when it is not known (an agent registered before egzo said).
func (s *server) startedBy(id string) *Creator {
	identity, ok := s.readIdentity(id)
	if !ok || identity.Starter == "" {
		return nil
	}
	return &Creator{ID: identity.Starter, Name: nameOfStarter(identity, s.readPeople())}
}

// nameOfStarter is the name a starter is known by: a parent agent's or a hub user's name, else the name spawn gave.
func nameOfStarter(identity Identity, people map[string]Person) string {
	if id, ok := strings.CutPrefix(identity.Starter, "agent:"); ok {
		if identity.StarterName != "" {
			return identity.StarterName
		}
		return id
	}
	if p, ok := people[identity.Starter]; ok && p.Name != "" {
		return p.Name
	}
	return identity.StarterName
}
