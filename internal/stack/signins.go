// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"slices"
	"sort"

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
// that cover one host with different injection, so there is at most one. A new instance is given its stand-ins (signInEnv), spawn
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
