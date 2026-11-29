package web

import (
	"net/http"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/store"
)

type credentialServiceJSON struct {
	Name        string      `json:"name"`
	Hosts       []string    `json:"hosts"`
	Paths       []string    `json:"paths"`
	Kind        string      `json:"kind"`
	Secret      string      `json:"secret,omitempty"`
	Header      string      `json:"header,omitempty"`
	Placeholder string      `json:"placeholder,omitempty"`
	Profiles    []string    `json:"profiles"`
	Templates   []string    `json:"templates"`
	SignIn      *signInJSON `json:"signIn,omitempty"`
	Use         *useJSON    `json:"use,omitempty"`
	State       string      `json:"state"`
	Text        string      `json:"text"`
}

type signInJSON struct {
	State   string     `json:"state"`
	Ended   string     `json:"ended,omitempty"`
	Expires *time.Time `json:"expires,omitempty"`
}

type useJSON struct {
	LastUsed       *time.Time `json:"lastUsed,omitempty"`
	LastOK         *time.Time `json:"lastOk,omitempty"`
	LastRejected   *time.Time `json:"lastRejected,omitempty"`
	RejectedStatus int        `json:"rejectedStatus,omitempty"`
}

type templateServicesJSON struct {
	Name     string   `json:"name"`
	Profile  string   `json:"profile"`
	Services []string `json:"services"`
	Model    []string `json:"model"`
	SignIn   string   `json:"signIn,omitempty"`
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// services answers the project's services, the credential each uses (names, never a value) and whether it works.
func (s *Server) services(w http.ResponseWriter, r *http.Request, user store.User) {
	view, err := s.hub.Services(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	services := make([]credentialServiceJSON, 0, len(view.Services))
	for _, v := range view.Services {
		row := credentialServiceJSON{Name: v.Name, Hosts: orEmpty(v.Hosts), Paths: orEmpty(v.Paths), Kind: v.Kind, Secret: v.Secret, Header: v.Header,
			Placeholder: v.Placeholder, Profiles: orEmpty(v.Profiles), Templates: orEmpty(v.Templates), State: v.State, Text: v.Text}
		if v.SignIn != nil {
			row.SignIn = &signInJSON{State: v.SignIn.State, Ended: v.SignIn.Ended, Expires: timeOrNil(v.SignIn.Expires)}
		}
		if v.Use != nil {
			row.Use = &useJSON{LastUsed: timeOrNil(v.Use.LastUsed), LastOK: timeOrNil(v.Use.LastOK), LastRejected: timeOrNil(v.Use.LastRejected),
				RejectedStatus: v.Use.RejectedStatus}
		}
		services = append(services, row)
	}
	templates := make([]templateServicesJSON, 0, len(view.Templates))
	for _, t := range view.Templates {
		templates = append(templates, templateServicesJSON{Name: t.Name, Profile: t.Profile, Services: orEmpty(t.Services), Model: orEmpty(t.Model), SignIn: t.SignIn})
	}
	body := map[string]any{"services": services, "templates": templates}
	if view.SignInError != "" {
		body["signInError"] = view.SignInError
	}
	writeJSON(w, http.StatusOK, body)
}
