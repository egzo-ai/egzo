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
