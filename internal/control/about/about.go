// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package about is what a control sidecar says of itself (GET /v1/about): its release and the version of its core. It is its own package so
// that what reads it (the CLI, the link, and through the link the hub) does not take in the control sidecar.
package about

// Core is the version of what every client of the control sidecar stands on: its operator API and its status log. A breaking change to
// either bumps it; what is added does not (docs/reference/hub-link.md, "The control sidecar and the CLI").
const Core = 1

// About is what a control sidecar says of itself: GET /v1/about.
type About struct {
	Release string
	Core    int
}
