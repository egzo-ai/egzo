// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"net/http"

	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

type resourcesJSON struct {
	Agent   string     `json:"agent"`
	Runtime string     `json:"runtime"`
	Memory  int64      `json:"memory"` // bytes: 0 is no limit
	CPUs    float64    `json:"cpus"`   // 0 is no limit
	Usage   *usageJSON `json:"usage"`  // null when the agent does not run, or the link could not tell
}

type usageJSON struct {
	Memory int64    `json:"memory"`
	CPUs   *float64 `json:"cpus"` // null when the engine does not say (Podman)
}

// resources answers each agent's runtime, its limits and what it uses, as the project's link reads them now.
func (s *Server) resources(w http.ResponseWriter, r *http.Request, user store.User) {
	list, err := s.hub.Resources(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	out := make([]resourcesJSON, 0, len(list))
	for _, a := range list {
		row := resourcesJSON{Agent: termsafe.Truncate(termsafe.Line(a.AgentID), 200), Runtime: termsafe.Truncate(termsafe.Line(a.Runtime), 100),
			Memory: max(a.Memory, 0), CPUs: max(a.CPUs, 0)}
		if a.Usage != nil {
			row.Usage = &usageJSON{Memory: max(a.Usage.Memory, 0)}
			if a.Usage.CPUs != nil {
				cpus := max(*a.Usage.CPUs, 0)
				row.Usage.CPUs = &cpus
			}
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"resources": out})
}
