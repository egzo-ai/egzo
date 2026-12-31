// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"net/http"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// removedJSON is an agent that is gone and left data in the project.
type removedJSON struct {
	Name     string         `json:"name"`
	Template string         `json:"template,omitempty"`
	Creator  *actorJSON     `json:"creator,omitempty"` // who spawned it, when its data says
	Items    []leftItemJSON `json:"items"`
	Task     *taskJSON      `json:"task,omitempty"` // its clean-up, while it runs or once it failed
}

type leftItemJSON struct {
	Kind      string     `json:"kind"` // home, disk, worktree or branch
	Workspace string     `json:"workspace,omitempty"`
	Name      string     `json:"name"`
	Bytes     *int64     `json:"bytes,omitempty"`     // a disk's, on the host
	Unpushed  *int       `json:"unpushed,omitempty"`  // a branch's commits that were not pushed
	Committed *time.Time `json:"committed,omitempty"` // a branch's last commit
}

// removed lists what the agents that are gone left in the project, as its link reads it now.
func (s *Server) removed(w http.ResponseWriter, r *http.Request, user store.User) {
	project := r.PathValue("project")
	list, err := s.hub.Removed(r.Context(), user, project)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	line := func(text string) string { return termsafe.Truncate(termsafe.Line(text), 300) }
	out := make([]removedJSON, 0, len(list))
	for _, left := range list {
		row := removedJSON{Name: line(left.Name), Template: line(left.Template), Items: []leftItemJSON{}}
		if left.Actor != "" {
			creator := n.ref(project, left.Actor)
			row.Creator = &creator
		}
		for _, item := range left.Items {
			row.Items = append(row.Items, leftItemJSON{Kind: line(item.Kind), Workspace: line(item.Workspace), Name: line(item.Name),
				Bytes: item.Bytes, Unpushed: item.Unpushed, Committed: item.Committed})
		}
		if left.Task != nil {
			task := taskOf(*left.Task, n)
			task.CanDismiss = left.Task.Over()
			row.Task = &task
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": out})
}

// prune deletes what a removed agent left: answered at once, like spawn.
func (s *Server) prune(w http.ResponseWriter, r *http.Request, user store.User) {
	t, err := s.hub.StartPrune(r.Context(), user, r.PathValue("project"), r.PathValue("name"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]taskJSON{"task": taskOf(t, s.namer(r.Context()))})
}
