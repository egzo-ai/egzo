// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
)

func TestAContainerSetAsideStandsForItsInstanceOnlyWhenThereIsNoOther(t *testing.T) {
	agent := func(name, instance string) Resource {
		return Resource{Type: "container", Name: name, Kind: kindAgent, Instance: instance, State: "running"}
	}
	relay := func(name, instance string) Resource {
		return Resource{Type: "container", Name: name, Kind: kindRelay, Instance: instance, HostPorts: []int{4000}}
	}
	observed := Observed{Resources: []Resource{
		agent("p-a", "a"), agent("p-a.old", "a"), agent("p-b.old", "b"), agent("p-c", "c"), relay("p-b-relay.old", "b"),
	}}
	observed.splitReplaced()
	if len(observed.Replaced) != 1 || observed.Replaced[0].Name != "p-a.old" || observed.find("container", "p-a.old") != nil {
		t.Errorf("replaced = %+v", observed.Replaced)
	}
	names := func(o oldContainers) (agent string, strays int) {
		if o.agent != nil {
			agent = o.agent.Name
		}
		return agent, len(o.strays)
	}
	for _, c := range []struct {
		instance, agent string
		strays          int
	}{{"a", "p-a", 1}, {"b", "p-b.old", 0}, {"c", "p-c", 0}, {"gone", "", 0}} {
		if agent, strays := names(instanceContainers(observed, c.instance)); agent != c.agent || strays != c.strays {
			t.Errorf("%s: agent %q and %d strays, want %q and %d", c.instance, agent, strays, c.agent, c.strays)
		}
	}
	if relay := instanceContainers(observed, "b").relay; relay == nil || relay.Name != "p-b-relay.old" {
		t.Errorf("relay = %+v", relay)
	}
	if got := observed.InstanceNames(); len(got) != 3 {
		t.Errorf("instances = %v, want each once", got)
	}
	if taken := portsInUse(observed, "p-b-relay"); len(taken) != 0 {
		t.Errorf("a relay made again can keep its own ports: %v", taken)
	}
	if taken := portsInUse(observed, "p-c-relay"); !taken[4000] {
		t.Error("another relay cannot take them")
	}
}

func TestARecreateSaysWhatItTakes(t *testing.T) {
	observed := Observed{Resources: []Resource{
		{Type: "volume", Name: "p_a-home", Kind: kindAgent, Instance: "a"},
		{Type: "volume", Name: WorktreeVolume("p", "shop", "a"), Kind: kindWorkspace, Workspace: "shop", Instance: "a"},
		{Type: "volume", Name: WorktreeVolume("p", "past", "a"), Kind: kindWorkspace, Workspace: "past", Instance: "a"},
		{Type: "volume", Name: WorkspaceVolume("p", "notes"), Kind: kindWorkspace, Workspace: "notes"},
	}}
	old := Resource{Type: "container", Kind: kindAgent, Instance: "a",
		Volumes: []string{"p_a-home", WorktreeVolume("p", "shop", "a"), WorkspaceVolume("p", "notes")}}
	template := func(layout string) Template {
		return Template{Agent: config.ResolvedAgent{Harness: "claude-code"},
			Workspaces: map[string]config.ResolvedWorkspace{"shop": {Git: &config.Git{Layout: layout}}}}
	}
	if hidden := hiddenVolumes(observed, "p", template(""), old); len(hidden) != 0 {
		t.Errorf("hidden = %q: a shared workspace is not the instance's, and `past` is one it no longer saw", hidden)
	}
	if hidden := hiddenVolumes(observed, "p", template("clone"), old); len(hidden) != 1 || !strings.Contains(hidden[0], `worktree of "shop"`) {
		t.Errorf("hidden = %q", hidden)
	}
	if hidden := hiddenVolumes(observed, "p", Template{Agent: config.ResolvedAgent{Harness: "custom"}}, old); len(hidden) != 2 {
		t.Errorf("hidden = %q, want the home and the worktree", hidden)
	}
	err := lossError([]recreateLoss{{instance: "a", running: true, hidden: []string{"x"}}, {instance: "b", hidden: []string{"y"}}}, "use --force")
	if text := err.Error(); !strings.Contains(text, "  a: running, x\n  b: y\nstop the running ones, or use --force") {
		t.Errorf("error = %s", text)
	}
}
