// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package access is what an agent is told about what it may reach: the egress profile of its template, the hosts it allows,
// each service with how to use it, and the ssh servers. It holds no secret and no reference to one. Core builds it from the
// template at `up` and spawn, the control sidecar keeps it per agent and serves it (`GET /v1/access`, the `access` tool), and
// when `up` changes it for a running agent, the agent is told what changed (Changes).
package access

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egzo-ai/egzo/internal/config"
)

// Credential kinds of a service.
const (
	Placeholder = "placeholder" // the agent has a variable holding its stand-in, which the proxy swaps for the secret
	SignIn      = "sign-in"     // an OAuth sign-in, the project's, kept by the proxy
	None        = "none"        // no credential: the hosts are reachable (and logged when inspected)
)

// OtherHosts is what an agent is told of every host its profile does not name.
const OtherHosts = "every other host is refused by the proxy"

// Service is one service of the profile, as the agent uses it.
type Service struct {
	Name       string   `json:"name"`
	Hosts      []string `json:"hosts"`
	Paths      []string `json:"paths,omitempty"`
	Credential string   `json:"credential"`
	Variable   string   `json:"variable,omitempty"` // the placeholder variable
	// Fields and Headers are where the stand-in is swapped: fields of a form or JSON body, headers.
	Fields  []string `json:"fields,omitempty"`
	Headers []string `json:"headers,omitempty"`
	// GitCredentialHelper says git's credential helper answers with the stand-in for the hosts.
	GitCredentialHelper bool   `json:"git_credential_helper,omitempty"`
	Inspect             bool   `json:"inspect,omitempty"`
	How                 string `json:"how"`
}

// Access is what an agent may reach.
type Access struct {
	Profile    string    `json:"profile"`
	Allow      []string  `json:"allow"`
	OtherHosts string    `json:"other_hosts"`
	Services   []Service `json:"services"`
	SSH        []string  `json:"ssh"`
}

// Of describes a resolved egress profile as an agent of it is told: its name, the hosts it allows, each service with how
// to use its credential (the proxy's) and its ssh servers. It names no secret and no vault.
func Of(profileName string, profile *config.ResolvedProfile) Access {
	out := Access{Profile: profileName, Allow: []string{}, OtherHosts: OtherHosts, Services: []Service{}, SSH: []string{}}
	if profile == nil {
		return out
	}
	out.Allow = append(out.Allow, profile.Allow...)
	for _, name := range sortedKeys(profile.Services) {
		service := profile.Services[name]
		entry := Service{Name: name, Hosts: append([]string{}, service.Hosts...), Paths: service.Paths, Inspect: service.Inspect, Credential: None}
		switch {
		case service.OAuth():
			entry.Credential = SignIn
		case service.Placeholder != "" && service.SecretRef() != "":
			entry.Credential, entry.Variable = Placeholder, service.Placeholder
			entry.Fields, entry.Headers = service.Fields, service.Headers
			entry.GitCredentialHelper = service.GitCredentialHelper != nil
		}
		entry.How = How(entry)
		out.Services = append(out.Services, entry)
	}
	out.SSH = append(out.SSH, sortedKeys(profile.SSH)...)
	return out
}

// JobService is one service of a job's egress profile as a job's author sees it: the service's hosts and credential, how the
// job uses it, whether the job template's services: allowlist lets a request name it, and its description when it does.
type JobService struct {
	Service
	Requestable bool   `json:"requestable"`
	Description string `json:"description,omitempty"`
}

// JobEgress is the egress profile of a job template as an agent sees it: the same description access gives for an agent's
// own profile, with each service marked as requestable by the job template and how a job uses it.
type JobEgress struct {
	Profile    string       `json:"profile"`
	Allow      []string     `json:"allow"`
	OtherHosts string       `json:"other_hosts"`
	Services   []JobService `json:"services"`
	SSH        []string     `json:"ssh"`
}

// JobOf describes the egress profile of a job template. allowed is the template's services: allowlist, name to description.
// A service in it gets a stand-in made for the job alone, only when the request names it and a person approves it; another
// service of the profile is still listed: its hosts are reachable, but the job gets no credential for it.
func JobOf(profileName string, profile *config.ResolvedProfile, allowed map[string]string) JobEgress {
	base := Of(profileName, profile)
	out := JobEgress{Profile: base.Profile, Allow: base.Allow, OtherHosts: base.OtherHosts,
		Services: make([]JobService, 0, len(base.Services)), SSH: base.SSH}
	for _, service := range base.Services {
		entry := JobService{Service: service}
		description, listed := allowed[service.Name]
		switch {
		case listed && service.Credential == Placeholder:
			entry.Requestable, entry.Description = true, description
			entry.GitCredentialHelper = false // a job has no egzo setup for git's credential helper
			entry.How = jobHow(service)
		case listed:
			// The template lists it, but the profile gives it no secret credential a job can stand in for.
			entry.Requestable = true
			entry.Credential, entry.Variable, entry.Fields, entry.Headers, entry.GitCredentialHelper = None, "", nil, nil, false
			entry.How = "reachable, with no credential: a job gets a stand-in only for a service with a secret credential, not a sign-in or a bare host"
		default:
			entry.Credential, entry.Variable, entry.Fields, entry.Headers, entry.GitCredentialHelper = None, "", nil, nil, false
			entry.How = fmt.Sprintf("reachable, but gets no credential: this job template's services: does not list %q, so a job request cannot name it and its hosts get no stand-in or credential", service.Name)
		}
		out.Services = append(out.Services, entry)
	}
	return out
}

func jobHow(s Service) string {
	places := swapPlaces(s)
	how := fmt.Sprintf("use $%s as the job's stand-in in %s: the stand-in is made for this job alone, and the proxy swaps it for the "+
		"service's credential there, on the job's requests to these hosts, only when the request names this service and a person approves "+
		"it; anywhere else, and from anyone else, it stays a meaningless string; a request without it gets no credential",
		s.Variable, strings.Join(places, ", or "))
	return how
}

// swapPlaces names where the proxy swaps a stand-in: fields of a form or JSON body, headers, or the places the service names.
func swapPlaces(s Service) []string {
	var places []string
	if len(s.Fields) > 0 {
		places = append(places, "the form or JSON field "+strings.Join(s.Fields, ", "))
	}
	if len(s.Headers) > 0 {
		places = append(places, "the header "+strings.Join(s.Headers, ", "))
	}
	if places == nil {
		places = []string{"the places its service names"}
	}
	return places
}

// ReachableHosts lists the hosts an Access describes: its profile's allowed hosts, each ssh server's host and each service's
// hosts, deduplicated in that order, and serviceHosts by service name. The hub's approval view is built from it, from the
// same description an agent sees.
func ReachableHosts(a Access, profile *config.ResolvedProfile) (allowed []string, serviceHosts map[string][]string) {
	allowed = []string{}
	serviceHosts = map[string][]string{}
	add := func(host string) {
		if host != "" && !slices.Contains(allowed, host) {
			allowed = append(allowed, host)
		}
	}
	for _, host := range a.Allow {
		add(host)
	}
	if profile != nil {
		for _, name := range sortedKeys(profile.SSH) {
			if server := profile.SSH[name]; server != nil {
				add(server.Host)
			}
		}
	}
	for _, service := range a.Services {
		for _, host := range service.Hosts {
			if host == "" {
				continue
			}
			add(host)
			if !slices.Contains(serviceHosts[service.Name], host) {
				serviceHosts[service.Name] = append(serviceHosts[service.Name], host)
			}
		}
	}
	return allowed, serviceHosts
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// Equal reports whether two descriptions say the same.
func Equal(a, b Access) bool {
	return a.Profile == b.Profile && a.OtherHosts == b.OtherHosts && slices.Equal(a.Allow, b.Allow) && slices.Equal(a.SSH, b.SSH) &&
		slices.EqualFunc(a.Services, b.Services, func(x, y Service) bool {
			return x.Name == y.Name && x.Credential == y.Credential && x.Variable == y.Variable && x.Inspect == y.Inspect && x.How == y.How &&
				slices.Equal(x.Hosts, y.Hosts) && slices.Equal(x.Paths, y.Paths) && slices.Equal(x.Fields, y.Fields) && slices.Equal(x.Headers, y.Headers)
		})
}

// How says how an agent uses a service (its name, its kind of credential, its placeholder variable and where it goes),
// with a hint for the clients that are known to need one.
func How(s Service) string {
	switch s.Credential {
	case Placeholder:
		how := fmt.Sprintf("use $%s as the secret in %s: the proxy swaps it for the secret there, on your requests to these hosts; "+
			"anywhere else, and from anyone else, it stays a meaningless string; a request without it gets no credential", s.Variable, strings.Join(swapPlaces(s), ", or "))
		if s.GitCredentialHelper {
			how += " (git over HTTPS to these hosts gets it from its credential helper)"
		}
		return how
	case SignIn:
		return "the project's sign-in, kept by the proxy: sign in from the client when it asks, once for every agent of the project"
	}
	return "reachable, with no credential"
}

// Text is the description for a person or a harness without MCP (`egzo agent access`).
func (a Access) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "egress profile: %s\n", a.Profile)
	if len(a.Allow) > 0 {
		fmt.Fprintf(&b, "allowed hosts: %s\n", strings.Join(a.Allow, ", "))
	} else {
		b.WriteString("allowed hosts: none besides the services below\n")
	}
	for _, s := range a.Services {
		fmt.Fprintf(&b, "service %s: %s", s.Name, strings.Join(s.Hosts, ", "))
		if len(s.Paths) > 0 {
			fmt.Fprintf(&b, " (paths %s)", strings.Join(s.Paths, ", "))
		}
		fmt.Fprintf(&b, ": %s\n", s.How)
	}
	if len(a.SSH) > 0 {
		fmt.Fprintf(&b, "ssh servers: %s (`ssh <name>`)\n", strings.Join(a.SSH, ", "))
	}
	b.WriteString(a.OtherHosts + "\n")
	return b.String()
}

// Changes says, in a few words for the agent, what differs from before to after: the hosts, services and ssh servers added
// and taken away, and the profile when it is another. Empty when nothing the agent can tell changed.
func Changes(before, after Access) string {
	var parts []string
	if before.Profile != after.Profile {
		parts = append(parts, fmt.Sprintf("your egress profile is now %s", after.Profile))
	}
	add := func(what string, before, after []string) {
		if added := missing(after, before); len(added) > 0 {
			parts = append(parts, fmt.Sprintf("%s now allowed: %s", what, strings.Join(added, ", ")))
		}
		if removed := missing(before, after); len(removed) > 0 {
			parts = append(parts, fmt.Sprintf("%s no longer allowed: %s", what, strings.Join(removed, ", ")))
		}
	}
	add("hosts", before.Allow, after.Allow)
	names := func(services []Service) []string {
		out := make([]string, len(services))
		for i, s := range services {
			out[i] = s.Name + " (" + strings.Join(s.Hosts, ", ") + ")"
		}
		return out
	}
	add("services", names(before.Services), names(after.Services))
	add("ssh servers", before.SSH, after.SSH)
	if len(parts) == 0 && !Equal(before, after) {
		parts = append(parts, "how a service is used changed")
	}
	return strings.Join(parts, "; ")
}

// missing lists what is in a and not in b, in a's order.
func missing(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}
