// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/egzo-ai/egzo/internal/config"
)

// JobHashInput is the canonical encoding one approval covers: sha256 over this as JSON, with the map's keys sorted by
// encoding/json, no whitespace, and the secret references and service names sorted. An edited or replayed request changes it.
type JobHashInput struct {
	Template  string            `json:"template"`
	Image     string            `json:"image"` // the repository at the resolved digest
	Egress    string            `json:"egress"`
	Timeout   string            `json:"timeout"`
	Resources config.Resources  `json:"resources"`
	Runtime   string            `json:"runtime"`
	Command   []string          `json:"command"`
	Files     map[string]string `json:"files"`
	Secrets   []string          `json:"secrets"`
	Services  []string          `json:"services"`
}

// JobHash is the hash of a request: control computes it when it prepares a request and the link recomputes it from what it is
// about to run, so both compare the same bytes.
func JobHash(in JobHashInput) string {
	secrets, services := append([]string{}, in.Secrets...), append([]string{}, in.Services...)
	sort.Strings(secrets)
	sort.Strings(services)
	in.Secrets, in.Services = secrets, services
	data, err := json.Marshal(in)
	if err != nil { // only strings, slices and maps of strings: nothing here can fail
		panic("job hash: " + err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
