// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/egzo-ai/egzo/internal/names"
)

// Identity is what other agents may know of an agent besides its name and activity: the template it is an instance of,
// the harness it runs, who started it and whom it works for. Core gives it at spawn and at every `up` (`PUT /identities`).
// Nothing else of the template (workspaces, egress, prompt, env) is shown to anyone: what agents need to know of each
// other is for the project owner's prompts.
type Identity struct {
	Template string `json:"template"`
	Harness  string `json:"harness"`
	// Starter is who started the agent (operator, user:<id> or agent:<name>), and StarterName a hub user's name, as spawn gave it.
	// `up` gives no name, and the one spawn gave is kept.
	Starter     string `json:"starter,omitempty"`
	StarterName string `json:"starter_name,omitempty"`
	// Principal is who the agent works for in the end (operator or user:<id>): its starter's, for an agent's child. It is the hub's
	// `ai.egzo.principal` label, so it holds when the parent is removed, and a later agent of the parent's name with another principal
	// does not inherit the children.
	Principal string `json:"principal,omitempty"`
}

func (s *server) identityFile(agent string) string {
	return filepath.Join(s.dir, "identity", agent+".json")
}

func (s *server) readIdentity(agent string) (Identity, bool) {
	data, err := os.ReadFile(s.identityFile(agent))
	if err != nil {
		return Identity{}, false
	}
	var id Identity
	if json.Unmarshal(data, &id) != nil {
		return Identity{}, false
	}
	return id, true
}

// principalOf is who an agent works for in the end, as spawn and `up` told control: operator or user:<id>. Empty when unknown.
func (s *server) principalOf(agent string) string {
	id, ok := s.readIdentity(agent)
	if !ok {
		return ""
	}
	return id.Principal
}

func (s *server) forgetIdentity(agent string) error {
	if err := os.Remove(s.identityFile(agent)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// putIdentities stores the template and harness of each named agent. Unknown agents are skipped, as for access: an
// instance being removed may still be listed by the `up` that runs alongside.
func (s *server) putIdentities(w http.ResponseWriter, r *http.Request) {
	var body map[string]Identity
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTemplates)).Decode(&body); err != nil {
		http.Error(w, "expected a JSON object of agent names to their template and harness", http.StatusBadRequest)
		return
	}
	for _, agent := range sortedNames(body) {
		if _, ok := s.agentFile(agent); !ok || !s.knownAgent(agent) {
			continue
		}
		id := body[agent]
		if before, ok := s.readIdentity(agent); ok {
			if id.StarterName == "" && id.Starter == before.Starter {
				id.StarterName = before.StarterName
			}
			// `up` reads the principal from the container label; a container made before the label existed keeps what it had.
			if id.Principal == "" {
				id.Principal = before.Principal
			}
		}
		if id.Starter != "" && !names.Actor(id.Starter, "user", "agent") ||
			id.Principal != "" && !names.Actor(id.Principal, "user") ||
			!validPersonName(id.StarterName) {
			http.Error(w, "a starter is operator, user:<id> or agent:<name>, a principal operator or user:<id>, and a name one short line", http.StatusBadRequest)
			return
		}
		data, err := json.Marshal(id)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(s.identityFile(agent)), 0o755)
		}
		if err == nil {
			err = writeAtomic(s.identityFile(agent), data)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
