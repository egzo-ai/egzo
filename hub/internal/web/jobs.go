package web

import (
	"net/http"

	"github.com/egzo-ai/egzo/hub/internal/store"
)

// jobs lists the project's job requests, newest first, for its admins and owners (#367).
func (s *Server) jobs(w http.ResponseWriter, r *http.Request, user store.User) {
	list, err := s.hub.Jobs(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": list})
}

// job is one job request with what its approval view shows: its bundle's files, the descriptions and hosts, and the requesting
// agent's recent job requests.
func (s *Server) job(w http.ResponseWriter, r *http.Request, user store.User) {
	detail, err := s.hub.Job(r.Context(), user, r.PathValue("project"), r.PathValue("job"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": detail})
}

// approveJob is an admin's or owner's approval of a pending request, bound to the request hash they saw.
func (s *Server) approveJob(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct{ Request string }
	if !decode(w, r, &body) {
		return
	}
	if err := s.hub.ApproveJob(r.Context(), user, r.PathValue("project"), r.PathValue("job"), body.Request); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// denyJob is an admin's or owner's denial of a pending request, with an optional denied_reason that reaches the agent.
func (s *Server) denyJob(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct {
		Request      string
		DeniedReason string `json:"denied_reason"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.hub.DenyJob(r.Context(), user, r.PathValue("project"), r.PathValue("job"), body.Request, body.DeniedReason); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// killJob is an admin's or owner's request to stop a running job: it is bound to the request hash they approved.
func (s *Server) killJob(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct{ Request string }
	if !decode(w, r, &body) {
		return
	}
	if err := s.hub.KillJob(r.Context(), user, r.PathValue("project"), r.PathValue("job"), body.Request); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
