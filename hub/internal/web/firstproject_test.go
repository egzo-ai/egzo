package web

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/vault"
)

// firstProject is what the first-project page writes for one choice: harness, provider and credential.
type firstProject struct{ Choice, Project, Env string }

// firstProjects is everything the page can write. The web app's own test (firstproject.test.ts) keeps the list equal to the page.
func firstProjects(t *testing.T) []firstProject {
	t.Helper()
	data, err := os.ReadFile("../../web/src/lib/testdata/firstproject.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []firstProject
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("no file to check")
	}
	return all
}

// A provider type added to egzo is on the page, and one removed is not.
func TestFirstProjectOffersEveryProviderType(t *testing.T) {
	var offered []string
	for _, c := range firstProjects(t) {
		if words := strings.Fields(c.Choice); words[0] == "opencode" && words[1] != "free" { // OpenCode takes them all
			offered = append(offered, words[1])
		}
	}
	slices.Sort(offered)
	if want := config.ProviderTypes(); !slices.Equal(offered, want) {
		t.Errorf("hub/web/src/lib/firstproject.ts offers %v, internal/config/providers.go has %v", offered, want)
	}
}

// Every file the first-project page can write is one egzo takes, without a warning, and its .env holds the secrets it names.
func TestFirstProjectFilesAreValid(t *testing.T) {
	reference := regexp.MustCompile(`env/([A-Z_]+)`)
	for _, c := range firstProjects(t) {
		t.Run(c.Choice, func(t *testing.T) {
			file, err := config.Parse([]byte(c.Project))
			if err != nil {
				t.Fatalf("%v\n%s", err, c.Project)
			}
			resolved, warnings, err := config.Resolve(file, "my-project", t.TempDir())
			if err != nil || len(warnings) > 0 {
				t.Fatalf("err %v, warnings %v\n%s", err, warnings, c.Project)
			}
			if len(resolved.Agents) != 1 {
				t.Errorf("%d agents, want 1", len(resolved.Agents))
			}
			for _, m := range reference.FindAllStringSubmatch(c.Project, -1) {
				if !strings.Contains(c.Env, "\n"+m[1]+"=") {
					t.Errorf(".env has no %s:\n%s", m[1], c.Env)
				}
			}
			_, after, _ := strings.Cut(c.Env, "EGZO_PROJECT_SECRET_KEY=")
			key, _, _ := strings.Cut(after, "\n")
			if err := vault.CheckKeyLength(key); err != nil {
				t.Error(err)
			}
		})
	}
}
