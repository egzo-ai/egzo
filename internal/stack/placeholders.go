// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/names"
)

// standInEnv is what a new instance is given of its placeholder services: each one's variable, holding the instance's own
// stand-in, which the proxy derives from the secret key and the instance's id and swaps for the secret on this agent's
// requests alone. The proxy must have bound the instance. A service with git_credential_helper also gives git's credential
// helper for its hosts, which answers with the stand-in, so git over HTTPS sends it.
func standInEnv(ctx context.Context, c *engine.Client, project string, profile *config.ResolvedProfile, name string) (map[string]string, error) {
	if profile == nil {
		return nil, nil
	}
	variables := map[string]string{} // service -> variable
	for service, def := range profile.Services {
		if def.Placeholder != "" && def.SecretRef() != "" {
			variables[service] = def.Placeholder
		}
	}
	if len(variables) == 0 {
		return nil, nil
	}
	result, err := SidecarRequest(ctx, c, project+"-proxy-1", "proxy", "GET", "/agents/"+name+"/stand-ins", nil)
	if err != nil {
		return nil, fmt.Errorf("get the stand-ins of %s: %w", name, err)
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf("get the stand-ins of %s: %s", name, strings.TrimSpace(string(result.Stderr)))
	}
	standIns := map[string]string{}
	if err := json.Unmarshal(result.Stdout, &standIns); err != nil {
		return nil, fmt.Errorf("get the stand-ins of %s: %w", name, err)
	}
	env := map[string]string{}
	for service, variable := range variables {
		if standIns[service] == "" {
			return nil, fmt.Errorf("get the stand-ins of %s: the proxy has none for service %s", name, service)
		}
		env[variable] = standIns[service]
	}
	maps.Copy(env, gitCredentialEnv(profile, variables))
	return env, nil
}

// gitCredentialEnv configures git, through its environment, with a credential helper for each host of each service with
// git_credential_helper (and a stand-in in variables, by service), which answers with the service's user name and the
// stand-in as the password. It names the variable, not the value. None when no service has one.
func gitCredentialEnv(profile *config.ResolvedProfile, variables map[string]string) map[string]string {
	env := map[string]string{}
	count := 0
	for _, name := range names.SortedKeys(profile.Services) {
		service := profile.Services[name]
		if service.GitCredentialHelper == nil || variables[name] == "" {
			continue
		}
		helper := `!f() { test "$1" = get && echo username=` + service.GitCredentialHelper.Username + ` && echo "password=$` + variables[name] + `"; }; f`
		for _, host := range service.Hosts {
			env[fmt.Sprintf("GIT_CONFIG_KEY_%d", count)] = "credential.https://" + host + ".helper"
			env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)] = helper
			count++
		}
	}
	if count == 0 {
		return nil
	}
	env["GIT_CONFIG_COUNT"] = fmt.Sprint(count)
	return env
}
