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
				"openai": {Hosts: []string{"api.openai.com"}, Inject: &config.Inject{Header: "Authorization"}}}},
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
