// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/harness"
	"github.com/egzo-ai/egzo/internal/proxy"
)

// signInEnv is what a new instance is given of the sign-in its harness uses, when the harness's client keeps one itself
// (harness.SignsIn): Codex's auth.json, or the refresh token Claude Code signs in with, made of the stand-ins of the
// project's sign-in. Nothing when the profile has no OAuth service for the harness's host or the proxy no live sign-in:
// the client then asks to sign in.
func signInEnv(ctx context.Context, c *engine.Client, project string, view *config.Resolved, name string) map[string]string {
	agent, ok := view.Agents[name] // the view of a spawn has the instance under its own name
	if !ok {
		return nil
	}
	integration, ok := harness.For(agent.Harness)
	if !ok {
		return nil
	}
	signsIn, ok := integration.(harness.SignsIn)
	if !ok {
		return nil
	}
	for _, service := range SignInServices(view.Egress[agent.Egress], agent.Harness) {
		result, err := c.Exec(ctx, project+"-proxy-1", []string{"/egzo", "proxy", "request", "GET", "/oauth/" + service + "/stand-ins"}, nil)
		if err != nil || result.ExitCode != 0 {
			continue
		}
		var standIns proxy.StandIns
		if json.Unmarshal(result.Stdout, &standIns) != nil || standIns.Access == "" {
			continue
		}
		return signsIn.SignInEnv(harness.SignIn{Access: standIns.Access, Refresh: standIns.Refresh, ID: standIns.ID, Scope: standIns.Scope,
			Refreshed: standIns.Refreshed})
	}
	return nil
}

// SignInServices is the rule for which sign-in an agent uses: the OAuth services of its profile that cover the sign-in host of
// its harness, when the harness's client keeps a sign-in itself (harness.SignsIn), sorted. The config check refuses two services
// that cover one host with different credentials, so there is at most one. A new instance is given its stand-ins (signInEnv), spawn
// notes it when it has no sign-in, and a template's hash covers it (agentFacing).
func SignInServices(profile *config.ResolvedProfile, harnessName string) []string {
	integration, ok := harness.For(harnessName)
	if !ok || profile == nil {
		return nil
	}
	signsIn, ok := integration.(harness.SignsIn)
	if !ok {
		return nil
	}
	var services []string
	for name, service := range profile.Services {
		if service.OAuth() && slices.Contains(service.Hosts, signsIn.SignInHost()) {
			services = append(services, name)
		}
	}
	sort.Strings(services)
	return services
}

// SignInsOf lists, sorted, the OAuth services whose sign-in an agent depends on: for a harness whose client keeps its sign-in
// itself, the one of SignInServices; for any other (a custom image that signs in on its own), every OAuth service of its
// profile. Other OAuth services of the project are not the agent's.
func SignInsOf(profile *config.ResolvedProfile, harnessName string) []string {
	if integration, ok := harness.For(harnessName); ok {
		if _, signsIn := integration.(harness.SignsIn); signsIn {
			return SignInServices(profile, harnessName)
		}
	}
	if profile == nil {
		return nil
	}
	var services []string
	for name, service := range profile.Services {
		if service.OAuth() {
			services = append(services, name)
		}
	}
	sort.Strings(services)
	return services
}

// keyHosts is where a harness that signs in can send an API key instead: a profile with a service for one there needs no sign-in.
var keyHosts = map[string]string{"codex": "api.openai.com", "claude-code": "api.anthropic.com"}

// SignInWarnings says which templates get no sign-in although their profile has OAuth services: the harness's client
// signs in itself (harness.SignsIn) and none of them covers its host (SignInServices), as a profile with only `claude`
// gives Codex agents. A profile without an OAuth service, or one with a service for an API key of the harness, is not warned.
func SignInWarnings(project *config.Resolved) []string {
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(project.Agents)) {
		agent := project.Agents[name]
		integration, ok := harness.For(agent.Harness)
		if !ok {
			continue
		}
		signsIn, ok := integration.(harness.SignsIn)
		profile := project.Egress[agent.Egress]
		if !ok || profile == nil || len(SignInServices(profile, agent.Harness)) > 0 {
			continue
		}
		oauth, key := false, false
		for _, service := range profile.Services {
			oauth = oauth || service.OAuth()
			key = key || (service.Placeholder != "" && slices.Contains(service.Hosts, keyHosts[agent.Harness]))
		}
		if oauth && !key {
			warnings = append(warnings, fmt.Sprintf("warning: %s agents of template %q get no sign-in: no OAuth service of egress profile %q covers %s",
				agent.Harness, name, agent.Egress, signsIn.SignInHost()))
		}
	}
	return warnings
}

// ModelServices is the rule for the credential an agent's harness uses for the model, which the hub shows on a template: the sign-in of
// SignInServices when the harness's client keeps one and the profile has it; otherwise the services of the profile that cover a host
// the harness calls its model on (harness.Models) with a credential, sorted. None for the custom harness.
func ModelServices(profile *config.ResolvedProfile, harnessName string) []string {
	if signIns := SignInServices(profile, harnessName); len(signIns) > 0 {
		return signIns
	}
	integration, ok := harness.For(harnessName)
	if !ok || profile == nil {
		return nil
	}
	models, ok := integration.(harness.Models)
	if !ok {
		return nil
	}
	var services []string
	for name, service := range profile.Services {
		credential := service.OAuth() || service.SecretRef() != ""
		if credential && slices.ContainsFunc(service.Hosts, func(host string) bool { return slices.Contains(models.ModelHosts(), host) }) {
			services = append(services, name)
		}
	}
	sort.Strings(services)
	return services
}

// SignInStatuses asks the project's proxy for the state of the sign-in of each of its OAuth services: never a token.
func SignInStatuses(ctx context.Context, c *engine.Client, project string) (map[string]proxy.SignInStatus, error) {
	result, err := c.Exec(ctx, project+"-proxy-1", []string{"/egzo", "proxy", "request", "GET", "/oauth"}, nil)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf("the proxy says: %s", strings.TrimSpace(string(result.Stderr)))
	}
	statuses := map[string]proxy.SignInStatus{}
	if err := json.Unmarshal(result.Stdout, &statuses); err != nil {
		return nil, fmt.Errorf("the proxy's answer about its sign-ins: %w", err)
	}
	return statuses, nil
}
