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
		{controlabout.About{Release: "1.2.0", Core: 1}, nil, ""},
		{controlabout.About{}, errors.New("is the project up?"), ""},
		{controlabout.About{}, ErrNoAbout, "older than this egzo (1.2.0): it does not say what it supports: run `egzo project up`"},
		{controlabout.About{Release: "1.1.0", Core: 1}, nil, "egzo 1.1.0, older than this egzo (1.2.0): run `egzo project up`"},
		{controlabout.About{Release: "1.3.0", Core: 1}, nil, "egzo 1.3.0, newer than this egzo (1.2.0): upgrade egzo on this machine"},
		{controlabout.About{Release: "dev", Core: 1}, nil, "egzo dev, not this egzo (1.2.0)"},
		{controlabout.About{Release: "dev", Core: 0}, nil, "egzo dev, older than this egzo (1.2.0); its core is version 0, this egzo's 1"},
		{controlabout.About{Release: "dev", Core: 2}, nil, "egzo dev, newer than this egzo (1.2.0); its core is version 2"},
	} {
		if got := ControlLag(c.about, c.err); !strings.HasPrefix(got, c.want) || (c.want == "") != (got == "") {
			t.Errorf("%+v %v: %q", c.about, c.err, got)
		}
	}
}
