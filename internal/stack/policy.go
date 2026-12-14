// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/proxy"
)

// BuildPolicy turns the egress profiles agents use into the policy the proxy enforces, one entry per
// profile. It embeds secret values, so it must only travel through exec stdin, never a label,
// environment variable or file visible to `inspect`. Which agent uses which profile is a matter of
// bindings (see BindingFor), which carry no secret; each agent's stand-ins are derived from the secret key (proxy.StandIn).
func BuildPolicy(project *config.Resolved, secrets map[string]string) proxy.Policy {
	policy := proxy.Policy{Project: project.Name, SecretKey: secrets[project.SecretKey], Profiles: map[string]proxy.Profile{}, Jobs: map[string]proxy.JobPolicy{}}
	if project.Proxy != nil && project.Proxy.Upstream != nil {
		policy.Upstream = &proxy.Upstream{CA: secrets[upstreamCAKey], PrivateHosts: project.Proxy.Upstream.PrivateHosts}
	}
	for _, name := range usedProfiles(project) {
		profile := project.Egress[name]
		entry := proxy.Profile{Allow: append([]string{}, profile.Allow...)}
		for _, serviceName := range sortedKeys(profile.Services) {
			service := profile.Services[serviceName]
			service2 := proxy.Service{Name: serviceName, Hosts: service.Hosts, Paths: service.Paths, Secret: secrets[service.SecretRef()], Inspect: service.Inspect}
			if service.OAuth() {
				service2.OAuth = &proxy.OAuth{TokenURL: service.Credential.TokenURL, RevokeURL: service.Credential.RevokeURL}
			}
			if service.Placeholder != "" {
				service2.Fields, service2.Headers = service.Fields, service.Headers
			}
			entry.Services = append(entry.Services, service2)
		}
		for _, serverName := range sortedKeys(profile.SSH) {
			server := profile.SSH[serverName]
			entry.SSH = append(entry.SSH, proxy.SSHServer{
				Name: serverName, Host: server.Host, Port: server.Port, User: server.User, Key: secrets[server.Key], HostKey: server.HostKey,
			})
		}
		policy.Profiles[name] = entry
	}
	// The job templates and their allowlists, with the values the proxy alone serves to an approved job (#365). The profiles
	// only jobs use are in the policy too: a job signs in under its template's profile like an agent under its own.
	for _, name := range sortedKeys(project.Jobs) {
		job := project.Jobs[name]
		entry := proxy.JobPolicy{Profile: job.Egress, Services: sortedKeys(job.Services), Secrets: map[string]string{}}
		for ref := range job.Secrets {
			entry.Secrets[ref] = secrets[ref]
		}
		if timeout, err := time.ParseDuration(job.Timeout); err == nil {
			entry.TimeoutMs = timeout.Milliseconds()
		}
		policy.Jobs[name] = entry
	}
	data, _ := json.Marshal(policy)
	sum := sha256.Sum256(data)
	policy.Hash = hex.EncodeToString(sum[:])
	return policy
}

// usedProfiles lists, sorted, the egress profiles some agent or job template of the project runs under.
func usedProfiles(project *config.Resolved) []string {
	seen := map[string]bool{}
	for _, agent := range project.Agents {
		if project.Egress[agent.Egress] != nil {
			seen[agent.Egress] = true
		}
	}
	for _, job := range project.Jobs {
		if project.Egress[job.Egress] != nil {
			seen[job.Egress] = true
		}
	}
	return sortedKeys(seen)
}

// BindingFor is what the proxy needs to let an instance through: its id, its credentials, the profile of its template and
// the public half of its ssh identity. It holds no secret.
func BindingFor(id, token, profile string) proxy.Binding {
	// The ssh identity is derived from the token, so it needs nothing more; an instance without a token has none.
	identity, _ := proxy.IdentityPublicKey(token)
	return proxy.Binding{Instance: id, Token: token, Profile: profile, SSHKey: identity}
}

// upstreamCAKey is where ResolveSecrets puts the upstream CA it reads with the secrets: not a secret, but read at the
// same time, from the file. A secret reference always has a '/', this key none.
const upstreamCAKey = "proxy.upstream.ca"

// ResolveSecrets reads the value of every secret the services and ssh servers of an agent's or a job's profile need, the values
// a job may request, the secret key, and the upstream CA. A secret that cannot be read is an error: an agent must not start
// without the credentials its profile promises, and a job must not be approvable when its secret is gone.
func ResolveSecrets(project *config.Resolved, dir string) (map[string]string, error) {
	// Every profile an agent or a job template runs under: a profile only jobs use holds the credentials of their services too.
	profiles := map[string]bool{}
	for _, agent := range project.Agents {
		profiles[agent.Egress] = true
	}
	for _, job := range project.Jobs {
		profiles[job.Egress] = true
	}
	needed := map[string]bool{}
	keys := map[string]bool{}
	for name := range profiles {
		profile := project.Egress[name]
		if profile == nil {
			continue
		}
		for _, service := range profile.Services {
			if service.Placeholder != "" && service.SecretRef() != "" {
				needed[service.SecretRef()] = true
			}
		}
		for _, server := range profile.SSH {
			keys[server.Key] = true
		}
	}
	values := map[string]string{}
	var problems []string
	if missing := project.MissingSecretKey(); missing != "" {
		problems = append(problems, missing)
	} else {
		value, err := ReadSecretKey(project.Secrets[project.SecretKey], dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("secret %s (the secret key): %v", project.SecretKey, err))
		} else {
			values[project.SecretKey] = value
		}
	}
	for _, ref := range sortedKeys(keys) {
		value, err := ReadSecretText(project.Secrets[ref], dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("secret %s: %v", ref, err))
			continue
		}
		if reason := sshKeyProblem(value); reason != "" {
			problems = append(problems, fmt.Sprintf("secret %s is not usable as an ssh key: %s", ref, reason))
			continue
		}
		values[ref] = value
	}
	refs := make([]string, 0, len(needed))
	for ref := range needed {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		value, err := ReadSecret(project.Secrets[ref], dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("secret %s: %v", ref, err))
			continue
		}
		values[ref] = value
	}
	// The secrets a job may request, which no profile need swap in (#363). A job gets the value itself, so it is read whole:
	// one of them can be a multi-line ssh key. A secret a profile or an ssh server already uses keeps how it was read.
	jobSecrets := map[string]bool{}
	for _, job := range project.Jobs {
		for ref := range job.Secrets {
			jobSecrets[ref] = true
		}
	}
	for _, ref := range sortedKeys(jobSecrets) {
		if _, read := values[ref]; read {
			continue
		}
		value, err := ReadSecretText(project.Secrets[ref], dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("secret %s (a job may request it): %v", ref, err))
			continue
		}
		values[ref] = value
	}
	if project.Proxy != nil && project.Proxy.Upstream != nil && project.Proxy.Upstream.CA != "" {
		if data, err := config.ReadUpstreamCA(project.Proxy.Upstream.CA); err != nil {
			problems = append(problems, fmt.Sprintf("proxy.upstream.ca: %v", err))
		} else {
			values[upstreamCAKey] = string(data)
		}
	}
	problems = append(problems, checkCredentialKinds(project, values)...)
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return values, nil
}

// sshKeyProblem says why a secret cannot be the private key of an ssh server, or returns "". It never quotes the value.
func sshKeyProblem(value string) string {
	_, err := ssh.ParsePrivateKey([]byte(value))
	var missing *ssh.PassphraseMissingError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &missing):
		return "it is protected by a passphrase, which is not supported: use a key without one (a dedicated key, for a low-privilege account)"
	}
	return "it is not an unencrypted private key in PEM or OpenSSH format"
}

// checkCredentialKinds catches the one mix-up that is certain to fail and is easy to make: a Claude
// subscription token (`claude setup-token`, sk-ant-oat...) is not an API key. api.anthropic.com takes the
// token only as `Authorization: Bearer` and a key only as x-api-key; sent the other way it answers 401
// "API key is invalid". The message never contains the value.
func checkCredentialKinds(project *config.Resolved, values map[string]string) []string {
	var problems []string
	seen := map[string]bool{}
	for _, agent := range project.Agents {
		for name, service := range project.Egress[agent.Egress].Services {
			if service.Placeholder == "" || service.SecretRef() == "" || !contains(service.Hosts, "api.anthropic.com") || seen[name+service.SecretRef()] {
				continue
			}
			seen[name+service.SecretRef()] = true
			value := values[service.SecretRef()]
			bearer := slices.ContainsFunc(service.Headers, func(header string) bool { return strings.EqualFold(header, "Authorization") })
			switch {
			case !bearer && strings.HasPrefix(value, "sk-ant-oat"):
				problems = append(problems, fmt.Sprintf("secret %s is a Claude subscription (OAuth) token, but service %q sends it as %s, "+
					"which api.anthropic.com only accepts for API keys: bind the secret to the anthropic-oauth service instead", service.SecretRef(), name, strings.Join(service.Headers, ", ")))
			case bearer && strings.HasPrefix(value, "sk-ant-api"):
				problems = append(problems, fmt.Sprintf("secret %s is an Anthropic API key, but service %q sends it as a bearer token, "+
					"which api.anthropic.com only accepts for subscription tokens: bind the secret to the anthropic service instead", service.SecretRef(), name))
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
