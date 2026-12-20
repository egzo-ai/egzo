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
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/harness"
)

// standInEnv is what a new instance is given of its placeholder services: each one's variable, holding the instance's own
// stand-in, which the proxy derives from the secret key and the instance's id and swaps for the secret on this agent's
// requests alone. The proxy must have bound the instance. A service with git_credential_helper also gives git's credential
// helper for its hosts, which answers with the stand-in, so git over HTTPS sends it.
func standInEnv(ctx context.Context, c *engine.Client, project string, profile *config.ResolvedProfile, agentID, name string) (map[string]string, error) {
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
	result, err := SidecarRequest(ctx, c, project+"-proxy-1", "proxy", "GET", "/agents/"+agentID+"/stand-ins", nil)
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
	for _, name := range sortedKeys(profile.Services) {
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

// gitIdentityEnv gives git an agent's commit identity through GIT_CONFIG_COUNT, beside any credential helpers standInEnv set, and
// tells the agent's instructions what the identity is and whether they may add a Co-authored-by: trailer. The repository's own
// configuration is never touched.
func gitIdentityEnv(env map[string]string, id gitident.Identity) {
	if id.IsZero() {
		return
	}
	gitident.Env(env, id)
	env[harness.GitNameEnv] = id.Name
	env[harness.GitEmailEnv] = id.Email
	if id.CoAuthor {
		env[harness.CoAuthorEnv] = "1"
	} else {
		env[harness.CoAuthorEnv] = "0"
	}
}
