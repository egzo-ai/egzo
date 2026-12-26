// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/gitident"
)

// Instance is an agent spawned from a template, as the engine shows it. State is "missing" for what is
// left of an instance that has no container any more.
type Instance struct {
	Name     string
	ID       string // see NewInstanceID
	Template string // the key of the template, from the service label
	Actor    string
	// Principal is who the instance works for in the end (the ai.egzo.principal label): its actor's, or its parent's for an agent's child.
	Principal string
	// GitIdentity is the commit identity fixed at spawn, for the agent or only for those it spawns.
	GitIdentity  *gitident.Identity
	Container    string
	State        string
	Created      time.Time
	TemplateHash string
}

// Instances lists the instances of the project, sorted by name: the containers labelled as an agent
// with an instance name.
func (o Observed) Instances() []Instance {
	var instances []Instance
	for _, r := range o.Resources {
		if r.Type == "container" && r.Kind == kindAgent && r.Instance != "" {
			instances = append(instances, Instance{
				Name: r.Instance, ID: r.InstanceID, Template: r.Service, Actor: r.Actor, Principal: r.Principal, GitIdentity: r.GitIdentity,
				Container: r.Name, State: r.State, Created: r.Created, TemplateHash: r.TemplateHash,
			})
		}
	}
	// What is left of an instance whose container is gone (removed by hand, or a spawn that could not undo
	// itself) is still an instance to remove: its network, home volume and registrations stay otherwise. The
	// network says so: `down` keeps the home volumes, and a kept home is not an instance.
	seen := map[string]bool{}
	for _, instance := range instances {
		seen[instance.Name] = true
	}
	for _, r := range o.Resources {
		if r.Kind == kindAgent && r.Instance != "" && r.Type == "network" && !seen[r.Instance] {
			seen[r.Instance] = true
			instances = append(instances, Instance{Name: r.Instance, ID: r.InstanceID, Template: r.Service, Actor: r.Actor, State: "missing", TemplateHash: r.TemplateHash})
		}
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].Name < instances[j].Name })
	return instances
}

// Instance finds one instance by name.
func (o Observed) Instance(name string) (Instance, bool) {
	for _, instance := range o.Instances() {
		if instance.Name == name {
			return instance, true
		}
	}
	return Instance{}, false
}

// InstanceNames lists the names of the instances.
func (o Observed) InstanceNames() []string {
	var names []string
	for _, instance := range o.Instances() {
		names = append(names, instance.Name)
	}
	return names
}

// Stale reports whether the instance no longer matches its template: the template changed since it was
// spawned, or is gone.
func (i Instance) Stale(p Published) bool {
	template, ok := p.Templates[i.Template]
	return !ok || template.Hash != i.TemplateHash
}

// StaleInstances lists the instances that do not match the templates of p.
func StaleInstances(observed Observed, p Published) []Instance {
	var stale []Instance
	for _, instance := range observed.Instances() {
		if instance.Stale(p) {
			stale = append(stale, instance)
		}
	}
	return stale
}

// StaleError is what `up` says when stale instances stand in its way.
func StaleError(stale []Instance) error {
	names := make([]string, len(stale))
	for i, instance := range stale {
		names[i] = instance.Name
	}
	return fmt.Errorf("cannot converge while %d instance(s) are stale (their template changed or is gone): %s\n"+
		"stop them first: `egzo agent rm NAME...` or `egzo agent rm --stale`", len(stale), strings.Join(names, ", "))
}
