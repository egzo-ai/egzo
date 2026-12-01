// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"errors"
	"strings"
	"testing"

	controlabout "github.com/egzo-ai/egzo/internal/control/about"
	"github.com/egzo-ai/egzo/internal/version"
)

func TestTheControlSidecarIsMeasuredAgainstThisEgzo(t *testing.T) {
	saved := version.Version
	defer func() { version.Version = saved }()
	version.Version = "1.2.0"
	for _, c := range []struct {
		about controlabout.About
		err   error
		want  string
	}{
		{controlabout.About{Release: "1.2.0", Features: controlabout.Features}, nil, ""},
		{controlabout.About{}, errors.New("is the project up?"), ""},
		{controlabout.About{}, ErrNoAbout, "older than this egzo (1.2.0): it does not say what it supports: run `egzo project up`"},
		{controlabout.About{Release: "1.1.0", Features: controlabout.Features}, nil, "egzo 1.1.0, older than this egzo (1.2.0): run `egzo project up`"},
		{controlabout.About{Release: "1.1.0", Features: []string{"agents"}}, nil, "egzo 1.1.0, older than this egzo (1.2.0); lacks events, exposures"},
		{controlabout.About{Release: "1.3.0", Features: controlabout.Features}, nil, "egzo 1.3.0, newer than this egzo (1.2.0): upgrade egzo on this machine"},
		{controlabout.About{Release: "dev", Features: controlabout.Features}, nil, "egzo dev, not this egzo (1.2.0)"},
		{controlabout.About{Release: "dev", Features: []string{"agents"}}, nil, "egzo dev, older than this egzo (1.2.0); lacks"},
	} {
		if got := ControlLag(c.about, c.err); !strings.HasPrefix(got, c.want) || (c.want == "") != (got == "") {
			t.Errorf("%+v %v: %q", c.about, c.err, got)
		}
	}
}
