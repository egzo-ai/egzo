// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// featuresFile is where the features the link has in use are kept, so a control restart keeps refusing a tool the hub cannot approve.
func (s *server) featuresFile() string { return filepath.Join(s.dir, "features.json") }

func (s *server) loadFeatures() {
	data, err := os.ReadFile(s.featuresFile())
	if err != nil {
		return
	}
	var saved struct {
		Features []string `json:"features"`
	}
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	if saved.Features == nil {
		saved.Features = []string{}
	}
	s.featuresMu.Lock()
	s.features, s.featuresKnown = saved.Features, true
	s.featuresMu.Unlock()
}

// putFeatures records the features the link has in use with the hub: { "features": [...] }, empty when no hub has approved the
// project. The link calls it whenever the set changes.
func (s *server) putFeatures(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Features []string `json:"features"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"features": [...]}`, http.StatusBadRequest)
		return
	}
	if body.Features == nil {
		body.Features = []string{}
	}
	s.featuresMu.Lock()
	s.features, s.featuresKnown = body.Features, true
	data, _ := json.Marshal(struct {
		Features []string `json:"features"`
	}{body.Features})
	err := writeAtomic(s.featuresFile(), data)
	s.featuresMu.Unlock()
	if err != nil {
		http.Error(w, "write the features: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// linkFeatures is the set of features in use, and whether the link has said anything yet.
func (s *server) linkFeatures() ([]string, bool) {
	s.featuresMu.Lock()
	defer s.featuresMu.Unlock()
	return append([]string{}, s.features...), s.featuresKnown
}

// publishedFeaturesOff is what the project turned off, from the templates `up` published.
func (s *server) publishedFeaturesOff() []string {
	published, _ := s.readPublished()
	return published.FeaturesOff
}
