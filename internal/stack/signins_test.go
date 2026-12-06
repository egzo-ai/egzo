// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"slices"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
)

func TestSignInServicesAreTheOAuthServicesOfTheHarnessSignInHost(t *testing.T) {
	oauth := &config.Credential{Method: config.MethodOAuth}
	profile := &config.ResolvedProfile{Services: map[string]*config.ResolvedService{
		"aaa":     {Hosts: []string{"idp.example.test"}, Credential: oauth}, // sorts first, covers neither host
		"chatgpt": {Hosts: []string{"chatgpt.com"}, Credential: oauth},
		"claude":  {Hosts: []string{"api.anthropic.com", "mcp-proxy.anthropic.com"}, Credential: oauth},
		"openai":  {Hosts: []string{"api.openai.com"}, Credential: &config.Credential{Method: config.MethodSecret, Secret: "env/OPENAI_API_KEY"}},
	}}
	for harnessName, want := range map[string][]string{"codex": {"chatgpt"}, "claude-code": {"claude"}, "opencode": nil} {
		if got := SignInServices(profile, harnessName); !slices.Equal(got, want) {
			t.Errorf("%s: SignInServices = %v, want %v", harnessName, got, want)
		}
	}
	if got := SignInServices(nil, "codex"); got != nil {
		t.Errorf("no profile: SignInServices = %v, want none", got)
	}
	for harnessName, want := range map[string][]string{"codex": {"chatgpt"}, "claude-code": {"claude"}, "custom": {"aaa", "chatgpt", "claude"}} {
		if got := SignInsOf(profile, harnessName); !slices.Equal(got, want) {
			t.Errorf("%s: SignInsOf = %v, want %v", harnessName, got, want)
		}
	}
}

func TestSignInWarningsNameTheTemplatesThatGetNoSignIn(t *testing.T) {
	oauth := &config.Credential{Method: config.MethodOAuth}
	claude := &config.ResolvedService{Hosts: []string{"api.anthropic.com"}, Credential: oauth}
	project := &config.Resolved{
		Egress: map[string]*config.ResolvedProfile{
			"shared": {Services: map[string]*config.ResolvedService{"claude": claude}},
			"key": {Services: map[string]*config.ResolvedService{"claude": claude,
				"openai": {Hosts: []string{"api.openai.com"}, Placeholder: "VAR_1", Headers: []string{"Authorization"}}}},
			"none": {Services: map[string]*config.ResolvedService{}},
		},
		Agents: map[string]config.ResolvedAgent{
			"codex":  {Harness: "codex", Egress: "shared"},
			"claude": {Harness: "claude-code", Egress: "shared"},
			"keyed":  {Harness: "codex", Egress: "key"},
			"plain":  {Harness: "codex", Egress: "none"},
			"custom": {Harness: "custom", Egress: "shared"},
		},
	}
	want := []string{`warning: codex agents of template "codex" get no sign-in: no OAuth service of egress profile "shared" covers chatgpt.com`}
	if got := SignInWarnings(project); !slices.Equal(got, want) {
		t.Errorf("SignInWarnings = %q, want %q", got, want)
	}
}

func TestModelServicesAreTheSignInOrTheServiceThatHoldsTheKey(t *testing.T) {
	oauth := &config.Credential{Method: config.MethodOAuth}
	secret := func(ref string) *config.Credential {
		return &config.Credential{Method: config.MethodSecret, Secret: ref}
	}
	keys := &config.ResolvedProfile{Services: map[string]*config.ResolvedService{
		"anthropic": {Hosts: []string{"api.anthropic.com"}, Placeholder: "VAR_2", Headers: []string{"x-api-key"}, Credential: secret("env/A")},
		"openai":    {Hosts: []string{"api.openai.com"}, Placeholder: "VAR_3", Headers: []string{"Authorization"}, Credential: secret("env/O")},
		"opencode":  {Hosts: []string{"opencode.ai"}, Placeholder: "VAR_4", Headers: []string{"Authorization"}, Credential: secret("env/C")},
		"github":    {Hosts: []string{"github.com"}, Placeholder: "VAR_5", Headers: []string{"Authorization"}, Credential: secret("env/G")},
		"unbound":   {Hosts: []string{"api.openai.com"}}, // no credential: an allow entry holds no key
	}}
	signIns := &config.ResolvedProfile{Services: map[string]*config.ResolvedService{
		"chatgpt": {Hosts: []string{"chatgpt.com"}, Credential: oauth},
		"claude":  {Hosts: []string{"api.anthropic.com"}, Credential: oauth},
		"openai":  {Hosts: []string{"api.openai.com"}, Placeholder: "VAR_6", Headers: []string{"Authorization"}, Credential: secret("env/O")},
	}}
	for _, c := range []struct {
		profile *config.ResolvedProfile
		harness string
		want    []string
	}{
		{keys, "claude-code", []string{"anthropic"}},
		{keys, "codex", []string{"openai"}},
		{keys, "opencode", []string{"anthropic", "opencode"}},
		{keys, "custom", nil},
		{signIns, "codex", []string{"chatgpt"}}, // the sign-in, which Codex uses before a key
		{signIns, "claude-code", []string{"claude"}},
		{nil, "codex", nil},
	} {
		if got := ModelServices(c.profile, c.harness); !slices.Equal(got, c.want) {
			t.Errorf("%s: ModelServices = %v, want %v", c.harness, got, c.want)
		}
	}
}
