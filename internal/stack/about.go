// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	controlabout "github.com/egzo-ai/egzo/internal/control/about"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/termsafe"
	"github.com/egzo-ai/egzo/internal/version"
)

// ControlReport is the key of the control sidecar's line in what Rows is given to report: how it stands against this egzo (ControlLag).
const ControlReport = "the control sidecar"

// ErrNoAbout is a control sidecar that does not say what it is: of a release from before it said so.
var ErrNoAbout = errors.New("the control sidecar does not say what it supports")

// ControlAbout asks a project's control sidecar for its release and the version of its core (GET /v1/about). ErrNoAbout when it does not know the
// question; any other error when it could not be asked (it is not running).
func ControlAbout(ctx context.Context, c *engine.Client, project string) (controlabout.About, error) {
	reply, err := ControlRequest(ctx, c, project, "GET", "/v1/about", nil)
	if err != nil {
		// The status is all an older sidecar can say: its `egzo control request` exits 1 with "GET /v1/about: 404 Not Found: ...", the
		// operator API's answer to a path it does not know. One older than the request length refuses its third argument
		// before it looks at the path. Both mean it does not know the question: an older release, to be replaced by up.
		if strings.Contains(err.Error(), "GET /v1/about: 404 ") || errors.Is(err, errOlderSidecar) {
			return controlabout.About{}, ErrNoAbout
		}
		return controlabout.About{}, err
	}
	var about controlabout.About
	if err := json.Unmarshal(reply, &about); err != nil {
		return controlabout.About{}, fmt.Errorf("the control sidecar's answer to /v1/about: %w", err)
	}
	about.Release = termsafe.Truncate(termsafe.Line(about.Release), 64)
	return about, nil
}

// ImageReleases reads the egzo release that built the image of each agent of a project (the label ai.egzo.release), by instance: an
// image without the label is not in it. One inspect per image.
func ImageReleases(ctx context.Context, c *engine.Client, observed Observed) map[string]string {
	releases, byImage := map[string]string{}, map[string]string{}
	for _, r := range observed.Resources {
		if r.Type != "container" || r.Kind != kindAgent || r.ImageID == "" {
			continue
		}
		release, known := byImage[r.ImageID]
		if !known {
			if inspected, err := c.API.ImageInspect(ctx, r.ImageID); err == nil && inspected.Config != nil {
				release = termsafe.Truncate(termsafe.Line(inspected.Config.Labels[engine.LabelRelease]), 64)
			}
			byImage[r.ImageID] = release
		}
		if release != "" {
			releases[r.Instance] = release
		}
	}
	return releases
}

// ImageHint says, of an agent whose image the release named built, that it is not this egzo: "" when it is, or when nothing says.
func ImageHint(release string) string {
	if release == "" || release == version.Version {
		return ""
	}
	return fmt.Sprintf("image of egzo %s; this egzo is %s", release, version.Version)
}

// ControlLag says how a control sidecar stands against this egzo, from what ControlAbout answered: "" when it is this egzo's release, or
// could not be asked. Another core is what matters: this egzo cannot count on what the sidecar answers. Another release of the same core is
// said too, with the fix.
func ControlLag(about controlabout.About, err error) string {
	this := version.Version
	switch {
	case errors.Is(err, ErrNoAbout):
		return fmt.Sprintf("older than this egzo (%s): it does not say what it supports: run `egzo project up`", this)
	case err != nil:
		return ""
	}
	if about.Release == this && about.Core == controlabout.Core {
		return ""
	}
	release := "egzo " + about.Release
	if about.Release == "" {
		release = "an egzo that does not say its release"
	}
	order, comparable := version.Compare(about.Release, this)
	core := ""
	switch {
	case about.Core < controlabout.Core:
		core = fmt.Sprintf("; its core is version %d, this egzo's %d", about.Core, controlabout.Core)
		order, comparable = -1, true // an older core is older, whatever the release is called
	case about.Core > controlabout.Core:
		core = fmt.Sprintf("; its core is version %d, this egzo's %d", about.Core, controlabout.Core)
		order, comparable = 1, true
	}
	switch {
	case comparable && order > 0:
		return fmt.Sprintf("%s, newer than this egzo (%s)%s: upgrade egzo on this machine", release, this, core)
	case comparable:
		return fmt.Sprintf("%s, older than this egzo (%s)%s: run `egzo project up`", release, this, core)
	}
	return fmt.Sprintf("%s, not this egzo (%s): `egzo project up` brings it to this one", release, this)
}
