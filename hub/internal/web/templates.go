// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/gitident"
)

// snapshotRuntime is a template's runtime in the spec snapshot. The resolved project stores it as a mapping of its name and settings
// (`runtime: {name: kata, disk: 8GB}`), even where the project file used the short form (`runtime: kata`); accept the bare name too.
// It never fails the unmarshal: one value this reader does not know (a newer egzo's form, or a hand-edited snapshot) leaves the
// template's runtime empty rather than making the whole templates page unreadable.
type snapshotRuntime struct {
	Name string `yaml:"name"`
}

func (r *snapshotRuntime) UnmarshalYAML(node *yaml.Node) error {
	*r = snapshotRuntime{}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!str" {
			r.Name = node.Value
		}
	case yaml.MappingNode:
		type plain snapshotRuntime
		var p plain
		if node.Decode(&p) == nil {
			*r = snapshotRuntime(p)
		}
	}
	return nil
}

// The templates are read from the project's spec snapshot: the resolved project file as `egzo project up` applied it. Only what the
// page shows is read, so a snapshot of a newer egzo with more keys still parses.
type snapshotFile struct {
	Config struct {
		Agents map[string]struct {
			Harness    string `yaml:"harness"`
			Image      string `yaml:"image"`
			Build      any    `yaml:"build"`
			Egress     string `yaml:"egress"`
			Provider   string `yaml:"provider"`
			Workspaces []struct{ Name, Mount, Mode string }
			Model      string          `yaml:"model"`
			Settings   map[string]any  `yaml:"settings"`
			Runtime    snapshotRuntime `yaml:"runtime"`
			Spawns     []string        `yaml:"spawns"`
			Ports      map[string]struct {
				Port     int    `yaml:"port"`
				Protocol string `yaml:"protocol"`
			} `yaml:"ports"`
		} `yaml:"agents"`
		Workspaces map[string]struct {
			Git *struct {
				URL    string `yaml:"url"`
				Branch string `yaml:"branch"`
				Layout string `yaml:"layout"`
			} `yaml:"git"`
		} `yaml:"workspaces"`
		Egress map[string]*struct {
			Allow    []string       `yaml:"allow"`
			Services map[string]any `yaml:"services"`
			SSH      map[string]any `yaml:"ssh"`
		} `yaml:"egress"`
	} `yaml:"config"`
}

// wantsGitIdentity says whether the spawn form asks for a commit identity for a template: core keeps it by the same rule.
func (f snapshotFile) wantsGitIdentity(template string) bool {
	return gitident.Wanted(template, func(name string) bool {
		for _, m := range f.Config.Agents[name].Workspaces {
			if f.Config.Workspaces[m.Name].Git != nil {
				return true
			}
		}
		return false
	}, func(name string) []string { return f.Config.Agents[name].Spawns })
}

type templateJSON struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Image   string `json:"image"`
	Built   bool   `json:"built"`
	Model   string `json:"model"`
	// Settings is the template's settings: block, as the harness gets it; empty for the harness's own defaults.
	Settings   map[string]any `json:"settings"`
	Runtime    string         `json:"runtime"` // the engine's OCI runtime its agents run under; empty for the engine's default
	Workspaces []mountJSON    `json:"workspaces"`
	Egress     egressJSON     `json:"egress"`
	Ports      []portJSON     `json:"ports"`
	// GitIdentity says a spawn takes a commit identity: the template has a git workspace, or can spawn one that has.
	GitIdentity bool `json:"gitIdentity"`
}

type mountJSON struct {
	Name  string   `json:"name"`
	Mount string   `json:"mount"`
	Mode  string   `json:"mode"`
	Git   *gitJSON `json:"git,omitempty"`
}

// gitJSON is the repository a git workspace holds: where it comes from, its branch, and whether each agent gets a worktree or a clone.
type gitJSON struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	Layout string `json:"layout"`
}

// repoURL is a workspace's remote as the page may show it: a user or password written in it, and its query string, are dropped. An
// address the page cannot read (an scp-like address, or one with bad escapes) is not shown rather than risking a credential.
func repoURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	return u.String()
}

type egressJSON struct {
	Profile  string   `json:"profile"`
	Allow    []string `json:"allow"`
	Services []string `json:"services"`
	SSH      []string `json:"ssh"`
}

type portJSON struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// jsonSettings is the settings: block as JSON can carry it, never null: YAML reads a mapping with keys that are not strings (which `egzo
// project check` refuses) as one JSON cannot hold, so such a key is written as a string.
func jsonSettings(settings map[string]any) map[string]any {
	out := make(map[string]any, len(settings))
	for key, value := range settings {
		out[key] = jsonValue(value)
	}
	return out
}

func jsonValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return jsonSettings(v)
	case map[any]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[fmt.Sprint(key)] = jsonValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = jsonValue(item)
		}
		return out
	}
	return value
}

// templates answers what each template of the project gives an agent, read from its spec snapshot.
func (s *Server) templates(w http.ResponseWriter, r *http.Request, user store.User) {
	spec, err := s.hub.Spec(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	var snap snapshotFile
	if err := yaml.Unmarshal(spec, &snap); err != nil {
		s.apiFail(w, http.StatusBadGateway, "bad_spec", fmt.Sprintf("The project's spec cannot be read: %v.", err))
		return
	}
	out := make([]templateJSON, 0, len(snap.Config.Agents))
	for _, name := range sortedKeys(snap.Config.Agents) {
		a := snap.Config.Agents[name]
		t := templateJSON{Name: name, Harness: a.Harness, Image: a.Image, Built: a.Build != nil, Model: a.Model, Settings: jsonSettings(a.Settings), Runtime: a.Runtime.Name, GitIdentity: snap.wantsGitIdentity(name),
			Workspaces: []mountJSON{}, Ports: []portJSON{}, Egress: egressJSON{Profile: a.Egress, Allow: []string{}, Services: []string{}, SSH: []string{}}}
		for _, m := range a.Workspaces {
			mj := mountJSON{Name: m.Name, Mount: m.Mount, Mode: m.Mode}
			if g := snap.Config.Workspaces[m.Name].Git; g != nil {
				layout := g.Layout
				if layout == "" {
					layout = "worktree"
				}
				mj.Git = &gitJSON{URL: repoURL(g.URL), Branch: g.Branch, Layout: layout}
			}
			t.Workspaces = append(t.Workspaces, mj)
		}
		for _, p := range sortedKeys(a.Ports) {
			t.Ports = append(t.Ports, portJSON{Name: p, Port: a.Ports[p].Port, Protocol: a.Ports[p].Protocol})
		}
		if profile := snap.Config.Egress[a.Egress]; profile != nil {
			t.Egress.Allow = append(t.Egress.Allow, profile.Allow...)
			t.Egress.Services = sortedKeys(profile.Services)
			t.Egress.SSH = sortedKeys(profile.SSH)
		}
		if a.Provider != "" { // to the page one more service: it is not the egress profile's
			t.Egress.Services = append(t.Egress.Services, a.Provider)
			slices.Sort(t.Egress.Services)
		}
		out = append(out, t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": out})
}
