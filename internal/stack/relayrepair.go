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

// PortBinding is one port a container publishes on the host: its own port and protocol, and the host's address and port.
type PortBinding struct {
	Port     int
	Protocol string // tcp or udp
	HostIP   string // empty or a wildcard for every address
	HostPort int
}

// serves says whether a binding the engine reports publishes the one a container was made with: the same ports and protocol, and the
// same address when one was asked for.
func (b PortBinding) serves(want PortBinding) bool {
	if b.Port != want.Port || b.Protocol != want.Protocol || b.HostPort != want.HostPort {
		return false
	}
	return wildcardIP(want.HostIP) || b.HostIP == want.HostIP
}

func wildcardIP(ip string) bool { return ip == "" || ip == "0.0.0.0" || ip == "::" }

// unpublished are the bindings a relay was made with that the engine does not publish now: all of them while it is not running.
func unpublished(relay Resource) []PortBinding {
	if relay.State != "running" {
		return relay.Bindings
	}
	var missing []PortBinding
	for _, want := range relay.Bindings {
		if !slices.ContainsFunc(relay.Published, func(b PortBinding) bool { return b.serves(want) }) {
			missing = append(missing, want)
		}
	}
	return missing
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

// brokenRelays are the relays of running instances that do not publish all their ports, with what they miss. The relay of a stopped
// instance is left out: it stopped with it.
func brokenRelays(observed Observed) []brokenRelay {
	var broken []brokenRelay
	for _, agent := range observed.Resources {
		if agent.Type != "container" || agent.Kind != kindAgent || agent.State != "running" {
			continue
		}
		if relay := relayOf(observed, agent.Instance); relay != nil {
			if missing := unpublished(*relay); len(missing) > 0 {
				broken = append(broken, brokenRelay{relay: *relay, agent: agent, missing: missing})
			}
		}
	}
	return broken
}

type brokenRelay struct {
	relay, agent Resource
	missing      []PortBinding
}

// relayRepair is what puts back one relay's published ports, in order.
type relayRepair struct {
	instance string
	relay    Resource
	steps    []Action
}

// relayRepairs puts back the published ports of the relays of running instances, without restarting any. A relay that is not on the
// local_ports network is connected to it first: started without it, it would run publishing nothing (#551). A relay on it that runs and
// still publishes too little is disconnected and connected again, which makes the engine publish its ports again and drops the
// connections open through it; with keepConnections it is left as it is. A relay that is not running is then started.
func relayRepairs(observed Observed, project string, keepConnections bool) []relayRepair {
	localPorts := LocalPortsNetwork(project)
	var repairs []relayRepair
	for _, b := range brokenRelays(observed) {
		relay := b.relay
		connect := Action{Verb: "connect", Type: "network", Name: localPorts, Peer: relay.Name, ID: relay.ID}
		var steps []Action
		switch {
		case !slices.Contains(relay.Networks, localPorts):
			steps = append(steps, connect)
		case relay.State == "running" && !keepConnections:
			steps = append(steps, Action{Verb: "disconnect", Type: "network", Name: localPorts, Peer: relay.Name, ID: relay.ID}, connect)
		}
		if relay.State != "running" {
			steps = append(steps, Action{Verb: "start", Type: "container", Name: relay.Name, ID: relay.ID})
		}
		if len(steps) > 0 {
			repairs = append(repairs, relayRepair{instance: b.agent.Instance, relay: relay, steps: steps})
		}
	}
	return repairs
}

// RelayRepairOptions say how RepairRelays goes about it.
type RelayRepairOptions struct {
	// DryRun only says what it would do.
	DryRun bool
	// KeepConnections never disconnects a running relay, which would drop the connections open through it: a relay that runs on the
	// network and publishes too little is left to `project up`. For a repair nobody asked for, such as the link's.
	KeepConnections bool
	// Instances, when set, are the only instances whose relay is repaired.
	Instances []string
}

// RelayRepaired is how the repair of one instance's relay went: Err is the step the engine refused, nil when it took every step.
type RelayRepaired struct {
	Instance string
	Relay    string
	Err      error
}

// RepairRelays makes the relays of the project's running instances publish their ports again (relayRepairs), and says what it tried.
// A repair the engine refuses (the bind address is still missing) is a warning that names the relay: it does not keep the rest of the
// project down, and the next `up` tries again. It is one function for `up` and for the link, which heals relays by itself. The caller
// holds the project's lock.
func RepairRelays(ctx context.Context, c *engine.Client, project string, opts RelayRepairOptions, out io.Writer) ([]RelayRepaired, error) {
	observed, err := Observe(ctx, c, project)
	if err != nil {
		return nil, err
	}
	var done []RelayRepaired
	for _, repair := range relayRepairs(observed, project, opts.KeepConnections) {
		if opts.Instances != nil && !slices.Contains(opts.Instances, repair.instance) {
			continue
		}
		result := RelayRepaired{Instance: repair.instance, Relay: repair.relay.Name}
		if opts.DryRun {
			for _, step := range repair.steps {
				fmt.Fprintf(out, "would %s\n", step)
			}
		} else {
			result.Err = repairRelay(ctx, c, repair, out)
		}
		done = append(done, result)
	}
	return done, nil
}

// repairRelay runs one relay's steps, and returns the error of the one that stopped it. A disconnect that fails does not stop the
// connect that follows: the relay may be off the network already. A connect that fails stops the start: a relay started without the
// network runs publishing nothing, which is what is repaired.
func repairRelay(ctx context.Context, c *engine.Client, repair relayRepair, out io.Writer) error {
	for _, step := range repair.steps {
		fmt.Fprintln(out, step)
		var err error
		switch step.Verb {
		case "start":
			err = c.API.ContainerStart(ctx, step.ID, container.StartOptions{})
		case "disconnect":
			err = c.API.NetworkDisconnect(ctx, step.Name, step.ID, true)
		case "connect":
			err = c.API.NetworkConnect(ctx, step.Name, step.ID, &network.EndpointSettings{})
		}
		if err == nil {
			continue
		}
		fmt.Fprintf(out, "warning: %s: %v (is the local_ports bind address on the host?)\n", step, err)
		if step.Verb != "disconnect" {
			return fmt.Errorf("%s: %w", step, err)
		}
	}
	return nil
}

// Unpublished are the local ports of running instances that their relay does not publish, by instance name and by instance id. What an
// instance says is open for the local machine on one of them is not reachable, and nothing should say it is. RepairRelays puts them back.
type Unpublished map[string][]PortBinding

// UnpublishedPorts reads them from what Observe saw.
func UnpublishedPorts(observed Observed) Unpublished {
	down := Unpublished{}
	for _, b := range brokenRelays(observed) {
		down.add(b.agent.Instance, b.agent.InstanceID, b.missing)
	}
	return down
}

// RelayHealth is what the relays alone (ObserveRelays) say, by instance name and by instance id: for a reader that knows the instances it
// asks about run, as the control sidecar's status says of an instance with an open port.
type RelayHealth struct {
	// Unpublished are the ports each relay does not publish.
	Unpublished Unpublished
	// Present are the instances that have a relay.
	Present map[string]bool
	// Healable are the instances whose relay does not publish all its ports and is down or off local_ports: what a repair that never
	// disconnects a running relay (KeepConnections) can put back.
	Healable map[string]bool
}

// RelayHealthOf reads RelayHealth from the project's relays.
func RelayHealthOf(observed Observed, project string) RelayHealth {
	health := RelayHealth{Unpublished: Unpublished{}, Present: map[string]bool{}, Healable: map[string]bool{}}
	localPorts := LocalPortsNetwork(project)
	for _, relay := range observed.Resources {
		if relay.Type != "container" || relay.Kind != kindRelay {
			continue
		}
		keys := slices.DeleteFunc([]string{relay.Instance, relay.InstanceID}, func(k string) bool { return k == "" })
		missing := unpublished(relay)
		for _, k := range keys {
			health.Present[k] = true
			if len(missing) > 0 {
				health.Unpublished[k] = missing
				health.Healable[k] = relay.State != "running" || !slices.Contains(relay.Networks, localPorts)
			}
		}
	}
	return health
}

func (u Unpublished) add(instance, id string, missing []PortBinding) {
	if instance != "" {
		u[instance] = missing
	}
	if id != "" {
		u[id] = missing
	}
}

// Hides says whether a port an instance (by name or id) opened for the local machine is one its relay does not publish. protocol is the
// declared one: http goes over tcp.
func (u Unpublished) Hides(instance string, port int, protocol string) bool {
	if protocol != "udp" {
		protocol = "tcp"
	}
	return slices.ContainsFunc(u[instance], func(b PortBinding) bool { return b.Port == port && b.Protocol == protocol })
}
