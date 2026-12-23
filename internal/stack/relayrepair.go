// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/egzo-ai/egzo/internal/engine"
)

// A relay publishes an instance's declared ports on the host from the project's local_ports network. The engine can start it without that
// network: when a start fails because the bind address is not there yet (Docker started before the host's address at boot), Docker drops
// the relay's endpoint on it, and the next start joins only the instance's network, publishing nothing and saying nothing (#551).

// relayPublishes says whether a relay publishes every host port it was made with.
func relayPublishes(relay Resource) bool {
	if relay.State != "running" {
		return false
	}
	for _, port := range relay.HostPorts {
		if !slices.Contains(relay.Published, port) {
			return false
		}
	}
	return true
}

// relayOf is the relay of an instance, if it has one.
func relayOf(observed Observed, instance string) *Resource {
	for i, r := range observed.Resources {
		if r.Type == "container" && r.Kind == kindRelay && r.Instance == instance {
			return &observed.Resources[i]
		}
	}
	return nil
}

// relayRepairs is what puts back the published ports of the relays of running instances: a relay that is not running is started, one
// that is not on the local_ports network is connected to it, and one that is on it and still publishes too little is connected again,
// which makes the engine publish its ports. None restarts the relay. The relay of a stopped instance is left alone: it stopped with it.
func relayRepairs(observed Observed, project string) []Action {
	localPorts := LocalPortsNetwork(project)
	var actions []Action
	for _, agent := range observed.Resources {
		if agent.Type != "container" || agent.Kind != kindAgent || agent.State != "running" {
			continue
		}
		relay := relayOf(observed, agent.Instance)
		if relay == nil || relayPublishes(*relay) {
			continue
		}
		switch {
		case relay.State != "running":
			actions = append(actions, Action{Verb: "start", Type: "container", Name: relay.Name, ID: relay.ID})
		case slices.Contains(relay.Networks, localPorts):
			actions = append(actions,
				Action{Verb: "disconnect", Type: "network", Name: localPorts, Peer: relay.Name, ID: relay.ID},
				Action{Verb: "connect", Type: "network", Name: localPorts, Peer: relay.Name, ID: relay.ID})
		default:
			actions = append(actions, Action{Verb: "connect", Type: "network", Name: localPorts, Peer: relay.Name, ID: relay.ID})
		}
	}
	return actions
}

// RepairRelays makes the relays of the project's running instances publish their ports again (relayRepairs), and says whether it tried
// anything. A repair the engine refuses (the bind address is still missing) is a warning that names the relay: it does not keep the rest
// of the project down, and the next `up` tries again.
func RepairRelays(ctx context.Context, c *engine.Client, project string, dryRun bool, out io.Writer) (bool, error) {
	observed, err := Observe(ctx, c, project)
	if err != nil {
		return false, err
	}
	actions := relayRepairs(observed, project)
	failed := map[string]bool{}
	for _, a := range actions {
		if failed[a.Peer+a.Name] {
			continue
		}
		fmt.Fprintln(out, a)
		if dryRun {
			continue
		}
		switch a.Verb {
		case "start":
			err = c.API.ContainerStart(ctx, a.ID, container.StartOptions{})
		case "disconnect":
			err = c.API.NetworkDisconnect(ctx, a.Name, a.ID, true)
		case "connect":
			err = c.API.NetworkConnect(ctx, a.Name, a.ID, &network.EndpointSettings{})
		}
		if err != nil {
			failed[a.Peer+a.Name] = true
			fmt.Fprintf(out, "warning: %s: %v (is the local_ports bind address on the host?)\n", a, err)
		}
	}
	return len(actions) > 0, nil
}

// LocalPortsDown are the running instances whose relay does not publish their local ports, by instance name and by instance id: what
// they say is open for the local machine is not reachable, and nothing should say it is. RepairRelays is what puts them back.
func LocalPortsDown(observed Observed) map[string]bool {
	down := map[string]bool{}
	for _, agent := range observed.Resources {
		if agent.Type != "container" || agent.Kind != kindAgent || agent.State != "running" {
			continue
		}
		if relay := relayOf(observed, agent.Instance); relay != nil && !relayPublishes(*relay) {
			down[agent.Instance] = true
			if agent.InstanceID != "" {
				down[agent.InstanceID] = true
			}
		}
	}
	return down
}
