// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package config

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const twoAccounts = `
providers:
  work: { type: opencode-go, credential: env/KEY }
  home: { type: opencode-go, credential: env/OTHER }
egress:
  default: { allow: [a.com] }
agents:
  one: { harness: opencode, provider: work, model: glm-5.4 }
  two: { harness: opencode, provider: home, model: glm-5.4 }
  none: { harness: opencode }
`

func TestAnAgentsPolicyIsItsProfileWithItsProvider(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), twoAccounts)
	for name, want := range map[string]struct{ profile, ref string }{
		"one": {"default+work", "env/KEY"}, "two": {"default+home", "env/OTHER"}, "none": {"default", ""},
	} {
		agent := resolved.Agents[name]
		profile := resolved.ProfileOf(agent)
		if agent.ProfileName() != want.profile || !reflect.DeepEqual(profile.Allow, []string{"a.com"}) {
			t.Errorf("%s: profile %q = %+v, want %q", name, agent.ProfileName(), profile, want.profile)
		}
		if want.ref == "" {
			if len(profile.Services) != 0 {
				t.Errorf("%s: services = %v, want none", name, profile.Services)
			}
			continue
		}
		if service := profile.Services[agent.Provider]; len(profile.Services) != 1 || service == nil || service.SecretRef() != want.ref {
			t.Errorf("%s: services = %+v, want its own account alone", name, profile.Services)
		}
	}
	if len(resolved.Egress["default"].Services) != 0 {
		t.Error("a provider leaked into the egress profile the agents share")
	}
}

func TestResolvingDoesNotChangeTheProviderTypes(t *testing.T) {
	resolved, _ := mustResolve(t, t.TempDir(), twoAccounts)
	provider := resolved.Providers["work"]
	provider.Hosts[0], provider.Headers[0], provider.Paths[0] = "evil.example", "evil", "/evil"
	resolved.ProfileOf(resolved.Agents["two"]).Services["home"].Hosts[0] = "evil.example"
	again, _ := mustResolve(t, t.TempDir(), twoAccounts)
	for _, name := range []string{"work", "home"} {
		if got := again.Providers[name]; got.Hosts[0] != "opencode.ai" || got.Headers[0] != "Authorization" || got.Paths[0] != "/inference/go/" {
			t.Errorf("%s = %+v: a resolved provider aliases the table", name, got)
		}
	}
}

// A key goes to hosts the table names: each type must say where, in which header, and for which variable.
func TestEveryProviderTypeSaysWhereItsKeyGoes(t *testing.T) {
	for name, kind := range providerTypes {
		if len(kind.Hosts) == 0 || kind.Env == "" || len(kind.Headers) == 0 || kind.Credential != nil {
			t.Errorf("%s = %+v", name, kind.ResolvedProvider)
		}
		for _, host := range kind.Hosts {
			if strings.Contains(host, "*") || host != strings.ToLower(host) {
				t.Errorf("%s: host %q", name, host)
			}
		}
		for _, path := range kind.Paths {
			if !strings.HasPrefix(path, "/") {
				t.Errorf("%s: path %q", name, path)
			}
		}
		for method, m := range kind.methods {
			if !slices.Contains(HarnessNames(), m.harness) || len(m.Hosts) == 0 {
				t.Errorf("%s: method %s = %+v", name, method, m)
			}
		}
	}
}

// docs/providers.md lists every type, with the variable and a host its key goes to.
func TestTheDocsListEveryProviderType(t *testing.T) {
	docs, err := os.ReadFile("../../docs/providers.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(docs), "\n## Types\n")
	table, _, _ = strings.Cut(table, "\n\nThe list is best effort")
	rows := map[string]string{}
	for _, line := range strings.Split(table, "\n") {
		if name, rest, ok := strings.Cut(strings.TrimPrefix(line, "| `"), "` |"); ok {
			rows[name] = rest
		}
	}
	for _, name := range ProviderTypes() {
		row, ok := rows[name]
		if known := providerTypes[name]; !ok || !strings.Contains(row, "`"+known.Hosts[0]+"`") || !strings.Contains(row, "`"+known.Env+"`") {
			t.Errorf("docs/providers.md: the row of %s is missing, or lacks %s or %s: %q", name, known.Hosts[0], known.Env, row)
		}
		delete(rows, name)
	}
	for name := range rows {
		t.Errorf("docs/providers.md lists %q, which egzo does not have", name)
	}
}
