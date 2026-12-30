// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/proxy"
	"github.com/egzo-ai/egzo/internal/stack"
)

const servicesFile = `
providers:
  work: { type: openai, credential: env/OPENAI_API_KEY }
  chatgpt: { type: openai, credential: { method: oauth } }
egress:
  keys:
    services:
      github: env/GITHUB_TOKEN
  other:
    services:
      github: env/OTHER_TOKEN
  own:
    services:
      own: { hosts: [api.own.test], placeholder: OWN_KEY, headers: [X-Api-Key], credential: env/OWN_KEY }
      docs: { hosts: [docs.own.test] }
agents:
  coder: { harness: codex, egress: keys, provider: work }
  signs-in: { harness: codex, egress: other, provider: chatgpt }
  plain: { harness: custom, image: example/img:1, egress: own }
`

// resolvedThroughSnapshot resolves the file and reads it back from a spec snapshot, as the link does.
func resolvedThroughSnapshot(t *testing.T) *config.Resolved {
	t.Helper()
	file, err := config.Parse([]byte(servicesFile))
	if err != nil {
		t.Fatal(err)
	}
	resolved, _, err := config.Resolve(file, "p", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(stack.Snapshot{Config: resolved})
	if err != nil {
		t.Fatal(err)
	}
	var snapshot stack.Snapshot
	if err := yaml.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot.Config
}

func TestServicesSayTheKindTheSecretsNameTheSignInAndEachTemplatesModel(t *testing.T) {
	statuses := map[string]proxy.SignInStatus{"chatgpt": {State: "ended", Ended: "the provider refused the refresh"}}
	got := servicesOf(resolvedThroughSnapshot(t), statuses, nil)
	byName := map[string][]hublink.ServiceInfo{}
	var names []string
	for _, s := range got.Services {
		byName[s.Name] = append(byName[s.Name], s)
		names = append(names, s.Name)
	}
	if want := []string{"chatgpt", "docs", "github", "github", "own", "work"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("services %v, want %v (github bound to two secrets is there twice)", names, want)
	}
	if g := byName["github"]; g[0].Secret == g[1].Secret || len(g[0].Profiles) != 1 {
		t.Errorf("github: %+v", g)
	}
	if o := byName["work"][0]; o.Kind != hublink.CredentialPlaceholder || o.Placeholder != "OPENAI_API_KEY" || o.Secret != "env/OPENAI_API_KEY" || o.SignIn != nil {
		t.Errorf("work: %+v", o)
	}
	if o := byName["own"][0]; o.Kind != hublink.CredentialPlaceholder || o.Placeholder != "OWN_KEY" || o.Secret != "env/OWN_KEY" {
		t.Errorf("own: %+v", o)
	}
	if d := byName["docs"][0]; d.Kind != hublink.CredentialNone || d.Secret != "" {
		t.Errorf("docs: %+v", d)
	}
	if c := byName["chatgpt"][0]; c.Kind != hublink.CredentialOAuth || c.SignIn == nil || c.SignIn.State != "ended" || c.SignIn.Ended == "" {
		t.Errorf("chatgpt: %+v", c)
	}
	want := map[string]hublink.TemplateServices{
		"coder":    {Profile: "keys", Services: []string{"github", "work"}, Model: []string{"work"}},
		"signs-in": {Profile: "other", Services: []string{"chatgpt", "github"}, Model: []string{"chatgpt"}},
		"plain":    {Profile: "own", Services: []string{"docs", "own"}},
	}
	if !reflect.DeepEqual(got.Templates, want) {
		t.Errorf("templates %+v, want %+v", got.Templates, want)
	}
}

// The harnesses of one account can read its key from different variables: one is named only when it is every agent's.
func TestAProvidersVariableIsTheOneItsAgentsHave(t *testing.T) {
	file, err := config.Parse([]byte(`
providers:
  one: { type: opencode-go, credential: env/A }
  several: { type: opencode-go, credential: env/B }
  unused: { type: opencode-go, credential: env/C }
egress: { default: {} }
agents:
  claude: { harness: claude-code, provider: one, model: m }
  claude-too: { harness: claude-code, provider: several, model: m }
  open: { harness: opencode, provider: several, model: m }
`))
	if err != nil {
		t.Fatal(err)
	}
	resolved, _, err := config.Resolve(file, "p", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"one": "ANTHROPIC_AUTH_TOKEN", "several": "", "unused": "OPENCODE_API_KEY"}
	for _, s := range servicesOf(resolved, nil, nil).Services {
		if s.Kind != hublink.CredentialPlaceholder || s.Placeholder != want[s.Name] {
			t.Errorf("%s: kind %s, placeholder %q, want %q", s.Name, s.Kind, s.Placeholder, want[s.Name])
		}
	}
}

func TestServicesWithoutTheProxySayWhyAndNoSignIn(t *testing.T) {
	got := servicesOf(resolvedThroughSnapshot(t), nil, errors.New("no proxy"))
	if got.SignInError != "no proxy" {
		t.Errorf("SignInError %q", got.SignInError)
	}
	for _, s := range got.Services {
		if s.SignIn != nil {
			t.Errorf("%s has a sign-in state the proxy did not give", s.Name)
		}
	}
	// a sign-in the proxy does not list (it has not loaded the policy yet) is none
	got = servicesOf(resolvedThroughSnapshot(t), map[string]proxy.SignInStatus{}, nil)
	encoded, _ := json.Marshal(got)
	if !strings.Contains(string(encoded), `"SignIn":{"state":"none"`) {
		t.Errorf("no state for an unlisted sign-in: %s", encoded)
	}
}
