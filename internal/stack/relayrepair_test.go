// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"reflect"
	"testing"
)

// The relay of coder-1 is made to publish 3000/tcp on 192.0.2.10:30001 and 5432/tcp on 192.0.2.10:30002.
var (
	web = PortBinding{Port: 3000, Protocol: "tcp", HostIP: "192.0.2.10", HostPort: 30001}
	db  = PortBinding{Port: 5432, Protocol: "tcp", HostIP: "192.0.2.10", HostPort: 30002}
)

func relayCase(agentState, relayState string, networks []string, published ...PortBinding) Observed {
	return Observed{Resources: []Resource{
		{Type: "container", Name: "p-coder-1-agent-1", Kind: kindAgent, Instance: "coder-1", InstanceID: "i-1", State: agentState},
		{Type: "container", Name: "p-coder-1-relay-1", ID: "r1", Kind: kindRelay, Instance: "coder-1", State: relayState,
			Networks: networks, Bindings: []PortBinding{web, db}, HostPorts: []int{30001, 30002}, Published: published},
	}}
}

var (
	both     = []string{"p_coder-1", "p_local_ports"}
	inner    = []string{"p_coder-1"}
	connect  = "connect network p_local_ports to p-coder-1-relay-1"
	start    = "start container p-coder-1-relay-1"
	dropping = "disconnect network p_local_ports from p-coder-1-relay-1"
)

func TestARelayThatLostItsLocalPortsNetworkIsConnectedAgainWithoutARestart(t *testing.T) {
	cases := []struct {
		name     string
		observed Observed
		want     []string
	}{
		{"publishes everything", relayCase("running", "running", both, web, db), nil},
		{"lost the network (#551)", relayCase("running", "running", inner), []string{connect}},
		{"on the network, publishing too little", relayCase("running", "running", both, web), []string{dropping, connect}},
		{"publishing on another address", relayCase("running", "running", both, web,
			PortBinding{Port: 5432, Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 30002}), []string{dropping, connect}},
		{"publishing the other protocol", relayCase("running", "running", both, web,
			PortBinding{Port: 5432, Protocol: "udp", HostIP: "192.0.2.10", HostPort: 30002}), []string{dropping, connect}},
		{"failed to start at boot, still on the network", relayCase("running", "exited", both), []string{start}},
		{"failed to start at boot and lost the network (#551)", relayCase("running", "exited", inner), []string{connect, start}},
		{"its agent is stopped", relayCase("exited", "exited", inner), nil},
	}
	for _, c := range cases {
		var got []string
		for _, repair := range relayRepairs(c.observed, "p", false) {
			for _, step := range repair.steps {
				got = append(got, step.String())
				if step.ID != "r1" {
					t.Errorf("%s: %s does not name the relay's container", c.name, step)
				}
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: repairs = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestABindingWithNoAddressIsServedOnAnyAddress(t *testing.T) {
	want := PortBinding{Port: 3000, Protocol: "tcp", HostPort: 30001}
	for _, ip := range []string{"0.0.0.0", "::", "192.0.2.10"} {
		if !(PortBinding{Port: 3000, Protocol: "tcp", HostIP: ip, HostPort: 30001}).serves(want) {
			t.Errorf("%s serves a binding that asked for no address", ip)
		}
	}
	if (PortBinding{Port: 3000, Protocol: "tcp", HostIP: "192.0.2.10", HostPort: 30009}).serves(want) {
		t.Error("another host port does not serve it")
	}
}

func TestPsDoesNotShowALocalPortTheRelayDoesNotPublish(t *testing.T) {
	report := map[string]Report{"coder-1": {Activity: "idle", Exposed: []Exposure{
		{Name: "web", Port: 3000, Protocol: "http", Where: "local", Address: "http://192.0.2.10:30001/"},
		{Name: "db", Port: 5432, Protocol: "tcp", Where: "local", Address: "192.0.2.10:30002"},
		{Name: "app", Port: 8080, Protocol: "http", Where: "hub", Address: "https://x.example/"},
	}}}
	rowOf := func(observed Observed) Row {
		for _, row := range Rows(observed, report, nil) {
			if row.Name == "coder-1" {
				return row
			}
		}
		t.Fatal("no row for coder-1")
		return Row{}
	}
	names := func(row Row) (out []string) {
		for _, e := range row.Exposed {
			out = append(out, e.Name)
		}
		return out
	}
	broken := rowOf(relayCase("running", "running", inner))
	if got := names(broken); !reflect.DeepEqual(got, []string{"app"}) || broken.Status != LocalPortsNotPublished {
		t.Errorf("a relay that publishes nothing: exposed = %v, status = %q", got, broken.Status)
	}
	partial := rowOf(relayCase("running", "running", both, web))
	if got := names(partial); !reflect.DeepEqual(got, []string{"web", "app"}) || partial.Status != LocalPortsNotPublished {
		t.Errorf("a relay that publishes web only: exposed = %v, status = %q", got, partial.Status)
	}
	fine := rowOf(relayCase("running", "running", both, web, db))
	if got := names(fine); len(got) != 3 || fine.Status != "" {
		t.Errorf("a relay that publishes its ports: exposed = %v, status = %q", got, fine.Status)
	}
}

func TestWhatARelayDoesNotPublishIsNamedByInstanceNameAndID(t *testing.T) {
	partial := relayCase("running", "running", both, web)
	for _, down := range []Unpublished{UnpublishedPorts(partial), RelayHealthOf(Observed{Resources: partial.Resources[1:]}, "p").Unpublished} {
		if !down.Hides("coder-1", 5432, "tcp") || down.Hides("coder-1", 3000, "http") || down.Hides("coder-1", 5432, "udp") {
			t.Errorf("only db is down: %v", down)
		}
	}
	if !UnpublishedPorts(partial).Hides("i-1", 5432, "tcp") {
		t.Error("an instance is also named by its id")
	}
	for _, observed := range []Observed{relayCase("running", "running", both, web, db), relayCase("exited", "exited", inner)} {
		if got := UnpublishedPorts(observed); len(got) != 0 {
			t.Errorf("nothing is down: %v", got)
		}
	}
}

func TestARepairNobodyAskedForNeverDisconnectsARunningRelay(t *testing.T) {
	cases := []struct {
		name     string
		observed Observed
		want     []string
	}{
		{"lost the network (#551)", relayCase("running", "running", inner), []string{connect}},
		{"on the network, publishing too little", relayCase("running", "running", both, web), nil},
		{"failed to start at boot and lost the network (#551)", relayCase("running", "exited", inner), []string{connect, start}},
		{"failed to start at boot, still on the network", relayCase("running", "exited", both), []string{start}},
	}
	for _, c := range cases {
		var got []string
		for _, repair := range relayRepairs(c.observed, "p", true) {
			if repair.instance != "coder-1" {
				t.Errorf("%s: the repair is of %q", c.name, repair.instance)
			}
			for _, step := range repair.steps {
				got = append(got, step.String())
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: repairs = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTheRelaysAloneSayWhichCanBeHealedWithoutADisconnect(t *testing.T) {
	cases := []struct {
		name     string
		observed Observed
		down     bool
		healable bool
	}{
		{"publishes everything", relayCase("running", "running", both, web, db), false, false},
		{"lost the network (#551)", relayCase("running", "running", inner), true, true},
		{"down, on the network", relayCase("running", "exited", both), true, true},
		{"running on the network, publishing too little", relayCase("running", "running", both, web), true, false},
	}
	for _, c := range cases {
		relays := Observed{Resources: c.observed.Resources[1:]}
		relays.Resources[0].InstanceID = "i-1"
		health := RelayHealthOf(relays, "p")
		for _, key := range []string{"coder-1", "i-1"} {
			if !health.Present[key] || (len(health.Unpublished[key]) > 0) != c.down || health.Healable[key] != c.healable {
				t.Errorf("%s, by %s: present=%v unpublished=%v healable=%v", c.name, key, health.Present[key], health.Unpublished[key], health.Healable[key])
			}
		}
	}
}
