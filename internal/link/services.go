// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/proxy"
	"github.com/egzo-ai/egzo/internal/stack"
)

// Services answers the services verb: the services of the project as `up` last applied it (its spec snapshot), and the state of each
// sign-in, which its proxy keeps. Names and states, never a secret's value: the snapshot holds references, and the proxy says no token.
func (d *Engine) Services(ctx context.Context, project string) (hublink.Services, error) {
	data, err := d.Spec(ctx, project)
	if err != nil {
		return hublink.Services{}, err
	}
	var snapshot stack.Snapshot
	if err := yaml.Unmarshal(data, &snapshot); err != nil {
		return hublink.Services{}, err
	}
	if snapshot.Config == nil {
		return hublink.Services{}, errors.New("the project's spec snapshot has no configuration: run `egzo project up`")
	}
	statuses, err := stack.SignInStatuses(ctx, d.client, project)
	return servicesOf(snapshot.Config, statuses, err), nil
}

// servicesOf is what the services verb says of a resolved project, with the sign-ins' states (or why they are not known).
func servicesOf(resolved *config.Resolved, statuses map[string]proxy.SignInStatus, statusErr error) hublink.Services {
	out := hublink.Services{Services: []hublink.ServiceInfo{}, Templates: map[string]hublink.TemplateServices{}}
	if statusErr != nil {
		out.SignInError = statusErr.Error()
	}
	type entry struct {
		def  *config.ResolvedService
		info hublink.ServiceInfo
	}
	byName := map[string][]*entry{}
	profiles := make([]string, 0, len(resolved.Egress))
	for name := range resolved.Egress {
		profiles = append(profiles, name)
	}
	sort.Strings(profiles)
	for _, profile := range profiles {
		if resolved.Egress[profile] == nil {
			continue
		}
		for name, def := range resolved.Egress[profile].Services {
			if def == nil {
				continue
			}
			i := slices.IndexFunc(byName[name], func(e *entry) bool { return reflect.DeepEqual(e.def, def) })
			if i < 0 {
				byName[name] = append(byName[name], &entry{def: def, info: serviceInfo(name, def, statuses, statusErr)})
				i = len(byName[name]) - 1
			}
			byName[name][i].info.Profiles = append(byName[name][i].info.Profiles, profile)
		}
	}
	// A provider is listed as a service is: to the proxy it is one, of the profiles of the agents that use it.
	for name, provider := range resolved.Providers {
		var in, variables []string
		for _, agent := range resolved.Agents {
			if agent.Provider != name {
				continue
			}
			if !slices.Contains(in, agent.Egress) {
				in = append(in, agent.Egress)
			}
			if variable := resolved.ProfileOf(agent).Services[name].Placeholder; !slices.Contains(variables, variable) {
				variables = append(variables, variable)
			}
		}
		sort.Strings(in)
		info := serviceInfo(name, provider.Service(), statuses, statusErr)
		info.Profiles = in
		if info.Placeholder != "" && len(variables) > 0 { // the harness decides the variable: none is named when they differ
			info.Placeholder = ""
			if len(variables) == 1 {
				info.Placeholder = variables[0]
			}
		}
		byName[name] = append(byName[name], &entry{info: info})
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, e := range byName[name] {
			out.Services = append(out.Services, e.info)
		}
	}
	for name, agent := range resolved.Agents {
		profile := resolved.ProfileOf(agent)
		t := hublink.TemplateServices{Profile: agent.Egress, Services: []string{}, Model: stack.ModelServices(resolved, agent)}
		if profile != nil {
			for service := range profile.Services {
				t.Services = append(t.Services, service)
			}
			sort.Strings(t.Services)
		}
		out.Templates[name] = t
	}
	return out
}

func serviceInfo(name string, def *config.ResolvedService, statuses map[string]proxy.SignInStatus, statusErr error) hublink.ServiceInfo {
	info := hublink.ServiceInfo{Name: name, Hosts: def.Hosts, Paths: def.Paths, Kind: hublink.CredentialNone, Secret: def.SecretRef()}
	switch {
	case def.OAuth():
		info.Kind = hublink.CredentialOAuth
		if statusErr == nil {
			status, ok := statuses[name]
			if !ok {
				status = proxy.SignInStatus{State: "none"} // a policy the proxy has not loaded yet
			}
			info.SignIn = &status
		}
	case info.Secret != "" && def.Placeholder != "":
		info.Kind, info.Placeholder = hublink.CredentialPlaceholder, def.Placeholder
	}
	return info
}
