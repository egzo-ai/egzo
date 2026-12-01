// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package about is what a control sidecar says of itself (GET /v1/about): its release and its features. It is its own package so that
// what reads it (the CLI, the link, and through the link the hub) does not take in the control sidecar.
package about

// The features of the control sidecar (docs/reference/hub-link.md, "The control sidecar and the CLI"): what a CLI, or a link, of another
// release can count on. A new operator API, or one whose meaning changes, is a new name; the status log's format keeps its own number.
const (
	FeatureAgents    = "agents"    // GET /v1/agents: what each agent said of itself
	FeatureStatus    = "status"    // the status lines on standard output, format 1
	FeatureEvents    = "events"    // GET /v1/events
	FeatureMessages  = "messages"  // /v1/messages: send, list, resolve, undelivered
	FeaturePeople    = "people"    // PUT /v1/people
	FeatureTasks     = "tasks"     // PUT /v1/agents/{name}/task
	FeatureExposures = "exposures" // ports, and the preview template
	FeatureSpecs     = "specs"     // /v1/specs and /v1/templates: what up publishes
)

// Features is what this control sidecar supports, sorted.
var Features = []string{FeatureAgents, FeatureEvents, FeatureExposures, FeatureMessages, FeaturePeople, FeatureSpecs, FeatureStatus, FeatureTasks}

// About is what a control sidecar says of itself: GET /v1/about.
type About struct {
	Release  string
	Features []string
}
