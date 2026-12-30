package web

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/vault"
)

// Every file the first-project page can write is one egzo takes, without a warning, and its .env holds the secrets it names.
// The web app's own test (firstproject.test.ts) keeps the list equal to what the page writes.
func TestFirstProjectFilesAreValid(t *testing.T) {
	data, err := os.ReadFile("../../web/src/lib/testdata/firstproject.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []struct{ Choice, Project, Env string }
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("no file to check")
	}
	reference := regexp.MustCompile(`env/([A-Z_]+)`)
	for _, c := range all {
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
