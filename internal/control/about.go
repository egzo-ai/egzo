// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"net/http"

	"github.com/egzo-ai/egzo/internal/control/about"
	"github.com/egzo-ai/egzo/internal/version"
)

func (s *server) about(w http.ResponseWriter, _ *http.Request) {
	_ = json.NewEncoder(w).Encode(about.About{Release: version.Version, Features: about.Features}) // the client went away: nothing to tell it
}
