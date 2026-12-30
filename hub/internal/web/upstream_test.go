//go:build upstream

package web

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
)

// What egzo knows by hand of the model providers, against what upstream says today: the types (internal/config/providers.go), and the
// models the first-project page writes (hub/web/src/lib/firstproject.ts). It needs the network, so it runs apart from the other tests:
// `make check-providers`, and .github/workflows/providers.yml. internal/config/PROVIDERS.md says what to do when it fails.

// upstreamModel is a model in models.dev.
type upstreamModel struct {
	Status      string `json:"status"`
	ToolCall    bool   `json:"tool_call"`
	Family      string `json:"family"`
	ReleaseDate string `json:"release_date"`
	Cost        struct {
		Input, Output *float64
	} `json:"cost"`
}

func (m upstreamModel) usable() bool { return m.Status != "deprecated" && m.ToolCall }

// upstreamProvider is a provider in models.dev, whose catalog OpenCode uses.
type upstreamProvider struct {
	Env    []string                 `json:"env"`
	API    string                   `json:"api"` // empty for one whose SDK holds the address
	Models map[string]upstreamModel `json:"models"`
}

// piProvider is a provider in pi's own list: the variables it reads, and the address of each model.
type piProvider struct {
	source string
	models map[string]string
}

func fetch(t *testing.T, address string) io.ReadCloser {
	t.Helper()
	client := http.Client{Timeout: time.Minute}
	response, err := client.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s", address, response.Status)
	}
	return response.Body
}

func modelsDev(t *testing.T) map[string]upstreamProvider {
	t.Helper()
	var all map[string]upstreamProvider
	if err := json.NewDecoder(fetch(t, "https://models.dev/api.json")).Decode(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

// piProviders reads the package of the pi that egzo's image has, without running any of it.
func piProviders(t *testing.T) map[string]*piProvider {
	t.Helper()
	dockerfile, err := os.ReadFile("../../../harness/pi/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	version := regexp.MustCompile(`(?m)^ARG PI_VERSION=([0-9.]+)$`).FindSubmatch(dockerfile)
	if version == nil {
		t.Fatal("harness/pi/Dockerfile has no PI_VERSION")
	}
	unzipped, err := gzip.NewReader(fetch(t, "https://registry.npmjs.org/@earendil-works/pi-ai/-/pi-ai-"+string(version[1])+".tgz"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]*piProvider{}
	get := func(id string) *piProvider {
		if all[id] == nil {
			all[id] = &piProvider{models: map[string]string{}}
		}
		return all[id]
	}
	for files := tar.NewReader(unzipped); ; {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return all
		}
		if err != nil {
			t.Fatal(err)
		}
		dir, name := path.Split(header.Name)
		switch {
		case dir == "package/dist/providers/" && strings.HasSuffix(name, ".js") && !strings.HasSuffix(name, ".models.js"):
			source, err := io.ReadAll(files)
			if err != nil {
				t.Fatal(err)
			}
			get(strings.TrimSuffix(name, ".js")).source = string(source)
		case dir == "package/dist/providers/data/" && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, "."):
			var byAPI map[string]map[string]struct{ ID, BaseURL string }
			if err := json.NewDecoder(files).Decode(&byAPI); err != nil {
				t.Fatalf("%s: %v (pi changed its format: update this test)", header.Name, err)
			}
			for _, models := range byAPI {
				for _, m := range models {
					get(strings.TrimSuffix(name, ".json")).models[m.ID] = m.BaseURL
				}
			}
		}
	}
}

// covers reports whether the proxy lets the key go to the address.
func covers(service *config.ResolvedService, address string) bool {
	u, err := url.Parse(address)
	if err != nil || !slices.Contains(service.Hosts, u.Hostname()) {
		return false
	}
	return len(service.Paths) == 0 || slices.ContainsFunc(service.Paths, func(p string) bool { return strings.HasPrefix(u.Path+"/", p) })
}

func TestProvidersMatchUpstream(t *testing.T) {
	catalog, pi := modelsDev(t), piProviders(t)
	for _, c := range firstProjects(t) {
		harness, rest, _ := strings.Cut(c.Choice, " ")
		typeName, auth, _ := strings.Cut(rest, " ")
		if auth != "" && auth != "key" {
			continue // a sign-in: no list has them (docs/reference/oauth.md)
		}
		t.Run(c.Choice, func(t *testing.T) {
			if typeName == "free" {
				for _, m := range catalog["opencode"].Models {
					if m.usable() && m.Cost.Input != nil && *m.Cost.Input == 0 && m.Cost.Output != nil && *m.Cost.Output == 0 {
						return
					}
				}
				t.Fatal("OpenCode has no free model left: the page's default needs one")
			}

			file, err := config.Parse([]byte(c.Project))
			if err != nil {
				t.Fatal(err)
			}
			var name, model string
			for n, agent := range file.Agents {
				name, model = n, agent.Model
				if model == "" {
					agent.Model = "any" // so that the resolved one shows the harness's id of the provider
					file.Agents[n] = agent
				}
			}
			resolved, _, err := config.Resolve(file, "my-project", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			agent := resolved.Agents[name]
			service := resolved.ProfileOf(agent).Services[agent.Provider]

			known, ok := catalog[typeName]
			if !ok {
				t.Fatalf("models.dev has no provider %q", typeName)
			}
			if model != "" {
				m, ok := known.Models[model]
				if !ok || !m.usable() {
					t.Errorf("the page's model %q is gone from %s, deprecated or without tools (in models.dev: %v, status %q)", model, typeName, ok, m.Status)
				}
				for id, other := range known.Models {
					if harness == "opencode" && ok && other.usable() && other.Family == m.Family && other.ReleaseDate > m.ReleaseDate {
						t.Logf("newer than %s in %s: %s (%s)", model, typeName, id, other.ReleaseDate)
					}
				}
			}
			switch harness {
			case "opencode":
				if !slices.Contains(known.Env, service.Placeholder) {
					t.Errorf("OpenCode reads the key from %v, egzo sets %s", known.Env, service.Placeholder)
				}
				if known.API != "" && !covers(service, known.API) {
					t.Errorf("OpenCode calls %s, egzo sends the key to %v %v only", known.API, service.Hosts, service.Paths)
				}
			case "pi":
				id, _, _ := strings.Cut(agent.Model, "/")
				p := pi[id]
				if p == nil || p.source == "" || len(p.models) == 0 {
					t.Fatalf("pi has no provider %q", id)
				}
				if !strings.Contains(p.source, `"`+service.Placeholder+`"`) && typeName != "anthropic" { // pi names Anthropic's variables elsewhere
					t.Errorf("pi's provider %q does not read %s", id, service.Placeholder)
				}
				if _, ok := p.models[model]; model != "" && !ok {
					t.Errorf("pi does not know the page's model %q in %q", model, id)
				}
				for m, address := range p.models {
					if !covers(service, address) {
						t.Errorf("pi calls %s for %s, egzo sends the key to %v %v only", address, m, service.Hosts, service.Paths)
						break
					}
				}
			}
		})
	}
}
