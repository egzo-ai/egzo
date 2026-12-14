// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"net/url"
	"strings"

	"github.com/egzo-ai/egzo/internal/config"
)

// Policy is what the CLI pushes to the proxy through its operator API: the egress profiles, with the
// secret values their services swap in, and the job templates with the secret values a job may fetch (#365). It only ever
// travels through exec stdin and lives in the proxy's memory. Who may use which profile is a separate matter (Binding): an
// instance is bound to a profile when it is spawned, by name and token alone, so spawning never needs a secret.
type Policy struct {
	// Hash identifies the policy, secret values included, so the CLI can tell whether the proxy
	// already has it without ever reading a secret back.
	Hash string `json:"hash"`
	// Project and SecretKey derive the keys that seal what the proxy keeps at rest (see package seal).
	Project   string             `json:"project"`
	SecretKey string             `json:"secret_key"`
	Profiles  map[string]Profile `json:"profiles"`
	// Jobs are the job templates of the file, by name: what a job credential may ask for, and the profile its container uses.
	Jobs     map[string]JobPolicy `json:"jobs,omitempty"`
	Upstream *Upstream            `json:"upstream,omitempty"`
}

// JobPolicy is one job template as the proxy enforces it (#363, #365): the egress profile a job of it runs under, its timeout,
// the secrets a request may name with the values the proxy alone holds, and the services a request may name. The proxy checks a
// request against these itself, so the hub's approval alone cannot get a secret or service outside them.
type JobPolicy struct {
	Profile string `json:"profile"`
	// TimeoutMs is how long a job may run: with it the proxy bounds the job's credential, should the link never revoke it.
	TimeoutMs int64 `json:"timeout_ms,omitempty"`
	// Secrets maps each reference the template allows to its value: a value never leaves the proxy except through a job's one
	// fetch of the request that was approved.
	Secrets map[string]string `json:"secrets,omitempty"`
	// Services are the names of the services a request may name; the proxy makes the job's stand-ins for the approved ones.
	Services []string `json:"services,omitempty"`
}

// Profile is one egress profile: what an agent bound to it may reach, and what is swapped in on the way.
type Profile struct {
	Allow    []string    `json:"allow"`
	Services []Service   `json:"services"`
	SSH      []SSHServer `json:"ssh,omitempty"`
}

// SSHServer is a server an agent of the profile may ssh to under Name. Key is the private key itself (it travels
// with the policy, like a service's secret, and never reaches an agent); HostKey is the pinned key, a SHA256
// fingerprint or a public key line.
type SSHServer struct {
	Name    string `json:"name"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	Key     string `json:"key"`
	HostKey string `json:"host_key"`
}

// Binding ties an agent's proxy credentials to the profile it runs under.
type Binding struct {
	// Instance is the instance's id: the name of an agent can come back, the id never does. Every audit event of the agent has it.
	Instance string `json:"instance"`
	Token    string `json:"token"`
	Profile  string `json:"profile"`
	// SSHKey is the agent's ssh identity: an ed25519 public key line. It is an identity, not a secret; the agent's private
	// half signs in to the proxy's ssh listener. Empty means the agent has no ssh access.
	SSHKey string `json:"ssh_key,omitempty"`
}

// Service is a set of hosts and, when the service has a credential, how the proxy puts it in.
type Service struct {
	Name  string   `json:"name"`
	Hosts []string `json:"hosts"`
	// Paths, when set, limits the swap (or an OAuth token) to requests whose path lies under one of these prefixes.
	Paths   []string `json:"paths,omitempty"`
	Secret  string   `json:"secret,omitempty"`
	Inspect bool     `json:"inspect,omitempty"`
	// Fields and Headers are where the proxy swaps the agent's stand-in (StandIn) for Secret: the fields of a form or JSON body
	// (at any depth), and headers, by name, where the password of a Basic credential counts too. Nowhere else. A service with
	// either is a placeholder service.
	Fields  []string `json:"fields,omitempty"`
	Headers []string `json:"headers,omitempty"`
	// OAuth makes the service's credential a sign-in: the proxy swaps the stand-in bearer token a client sends on
	// Hosts (and Paths) for the real one, and answers at the token and revoke URLs. An OAuth service has no Fields or Headers.
	OAuth *OAuth `json:"oauth,omitempty"`
}

// Injection is the sign-in of an OAuth service on an intercepted host: the proxy swaps the stand-in bearer token a client sends,
// on every request or with Paths only on requests under one of them. Service names it in the audit.
type Injection struct {
	Service string
	Paths   []string
	OAuth   OAuth
}

// Endpoint is the token and revoke URLs of an OAuth service, on a host it intercepts: the proxy answers there.
type Endpoint struct {
	Service string
	OAuth   OAuth
	Token   string // the path of the token URL on this host, or ""
	Revoke  string // the path of the revoke URL on this host, or ""
}

// covers says whether a request to escaped (the path as it goes on the wire) lies under paths (nil is every path). Under one of
// the prefixes, a path that may mean another one to the server (config.PathProblem) is refused, with the reason: the caller
// answers it with an error.
func covers(paths []string, escaped string) (inject bool, refuse string) {
	if paths == nil {
		return true, ""
	}
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return false, config.PathProblem(escaped) // a '%' that is not an escape
	}
	for _, prefix := range paths {
		if config.PathUnder(prefix, path) {
			if reason := config.PathProblem(escaped); reason != "" {
				return false, reason
			}
			return true, ""
		}
	}
	return false, ""
}

// Substitution is a stand-in the proxy replaces with a secret value on requests to an intercepted host. Placeholder is the
// stand-in of the agent that sends the request (StandIn): Decide leaves it empty, and an empty one is never swapped.
type Substitution struct {
	Service     string // names it in the audit
	Placeholder string
	Secret      string
	// Fields and Headers are the only places it is swapped (Service.Fields, Service.Headers), and Paths the only requests.
	Fields, Headers, Paths []string
}

// Decision is what the policy says about a connection to a host.
type Decision struct {
	Allowed bool
	Service string     // the service that covers the host, if any
	OAuth   *Injection // set when the host must be intercepted to swap an OAuth stand-in
	Inspect bool
	// Substitutions are the stand-ins to swap on this host: it is intercepted, and when one has fields its request
	// bodies are bounded and scanned. A profile may have several, from several services.
	Substitutions []Substitution
	// Endpoints are the OAuth token and revoke URLs on this host: it is intercepted, and the proxy answers them.
	Endpoints []Endpoint
	Reason    string
}

// Intercepted reports whether the proxy terminates TLS for the host.
func (d Decision) Intercepted() bool {
	return d.OAuth != nil || d.Inspect || len(d.Substitutions) > 0 || len(d.Endpoints) > 0
}

// endpointOn is the endpoint of an OAuth service on host, when its token or revoke URL is there. The host of the token
// URL is reached through the service: nothing else needs to allow it, and nothing there gets a token.
func endpointOn(service Service, host string) (Endpoint, bool) {
	endpoint := Endpoint{Service: service.Name, OAuth: *service.OAuth}
	for _, raw := range []string{service.OAuth.TokenURL, service.OAuth.RevokeURL} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		if raw == service.OAuth.TokenURL {
			endpoint.Token = u.EscapedPath()
		} else {
			endpoint.Revoke = u.EscapedPath()
		}
	}
	return endpoint, endpoint.Token != "" || endpoint.Revoke != ""
}

// Decide applies an agent's profile to a host: a service covering the host wins (and may swap a credential in),
// then the profile's allow list. Anything else is denied.
func (a *Profile) Decide(host string) Decision {
	host = strings.ToLower(host)
	var decision Decision
	named := false // the decision's service lists the host exactly
	for _, service := range a.Services {
		if service.OAuth != nil {
			if endpoint, ok := endpointOn(service, host); ok {
				if !decision.Allowed {
					decision = Decision{Allowed: true, Service: service.Name}
				}
				decision.Endpoints = append(decision.Endpoints, endpoint)
			}
		}
		covers, exact := false, false
		for _, pattern := range service.Hosts {
			pattern = strings.ToLower(pattern)
			if config.MatchHost(pattern, host) {
				covers = true
				exact = exact || pattern == host
			}
		}
		if !covers {
			continue
		}
		// The first service covering the host names it, unless a later one lists the host exactly
		// (the audit names the most specific service); every covering service may add its placeholder.
		if !decision.Allowed {
			decision = Decision{Allowed: true, Service: service.Name}
			named = exact
		} else if exact && !named {
			decision.Service = service.Name
			named = true
		}
		decision.Inspect = decision.Inspect || service.Inspect
		if service.OAuth != nil && decision.OAuth == nil {
			decision.OAuth = &Injection{Service: service.Name, Paths: service.Paths, OAuth: *service.OAuth}
		}
		if service.swaps() {
			decision.Substitutions = append(decision.Substitutions, Substitution{Service: service.Name, Secret: service.Secret,
				Fields: service.Fields, Headers: service.Headers, Paths: service.Paths})
		}
	}
	if decision.Allowed {
		return decision
	}
	for _, pattern := range a.Allow {
		if config.MatchHost(strings.ToLower(pattern), host) {
			return Decision{Allowed: true}
		}
	}
	return Decision{Reason: "not allowed by the agent's egress profile"}
}

// swaps reports whether the service swaps an agent's stand-in for its secret.
func (s Service) swaps() bool { return len(s.Fields) > 0 || len(s.Headers) > 0 }
