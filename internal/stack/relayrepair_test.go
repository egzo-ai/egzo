// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"reflect"
	"testing"
)

func relayCase(agentState, relayState string, networks []string, hostPorts, published []int) Observed {
	return Observed{Resources: []Resource{
		{Type: "container", Name: "p-coder-1-agent-1", Kind: kindAgent, Instance: "coder-1", State: agentState},
		{Type: "container", Name: "p-coder-1-relay-1", ID: "r1", Kind: kindRelay, Instance: "coder-1", State: relayState,
			Networks: networks, HostPorts: hostPorts, Published: published},
	}}
}

func TestARelayThatLostItsLocalPortsNetworkIsConnectedAgainWithoutARestart(t *testing.T) {
	both := []string{"p_coder-1", "p_local_ports"}
	cases := []struct {
		name     string
		observed Observed
		want     []string
	}{
		{"publishes everything", relayCase("running", "running", both, []int{30001, 30002}, []int{30001, 30002}), nil},
		{"lost the network (#551)", relayCase("running", "running", []string{"p_coder-1"}, []int{30001}, nil),
			[]string{"connect network p_local_ports to p-coder-1-relay-1"}},
		{"on the network, publishing too little", relayCase("running", "running", both, []int{30001, 30002}, []int{30001}),
			[]string{"disconnect network p_local_ports from p-coder-1-relay-1", "connect network p_local_ports to p-coder-1-relay-1"}},
		{"failed to start at boot", relayCase("running", "exited", both, []int{30001}, nil), []string{"start container p-coder-1-relay-1"}},
		{"its agent is stopped", relayCase("exited", "exited", []string{"p_coder-1"}, []int{30001}, nil), nil},
	}
	for _, c := range cases {
		var got []string
		for _, a := range relayRepairs(c.observed, "p") {
			got = append(got, a.String())
			if a.ID != "r1" {
				t.Errorf("%s: %s does not name the relay's container", c.name, a)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: repairs = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPsDoesNotShowALocalPortTheRelayDoesNotPublish(t *testing.T) {
	report := map[string]Report{"coder-1": {Activity: "idle", Exposed: []Exposure{
		{Name: "web", Port: 3000, Where: "local", Address: "http://192.0.2.10:30001/"},
		{Name: "app", Port: 8080, Where: "hub", Address: "https://x.example/"},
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
	broken := rowOf(relayCase("running", "running", []string{"p_coder-1"}, []int{30001}, nil))
	if len(broken.Exposed) != 1 || broken.Exposed[0].Where != "hub" {
		t.Errorf("exposed = %v, want only the hub's port", broken.Exposed)
	}
	if broken.Status != LocalPortsNotPublished {
		t.Errorf("status = %q", broken.Status)
	}
	fine := rowOf(relayCase("running", "running", []string{"p_coder-1", "p_local_ports"}, []int{30001}, []int{30001}))
	if len(fine.Exposed) != 2 || fine.Status != "" {
		t.Errorf("a relay that publishes its ports: exposed = %v, status = %q", fine.Exposed, fine.Status)
	}
}

func TestTheInstancesWhoseLocalPortsAreDownAreNamedByNameAndID(t *testing.T) {
	down := relayCase("running", "running", []string{"p_coder-1"}, []int{30001}, nil)
	down.Resources[0].InstanceID = "i-1"
	if got := LocalPortsDown(down); !reflect.DeepEqual(got, map[string]bool{"coder-1": true, "i-1": true}) {
		t.Errorf("a relay that lost its network: %v", got)
	}
	for _, observed := range []Observed{
		relayCase("running", "running", []string{"p_coder-1", "p_local_ports"}, []int{30001}, []int{30001}),
		relayCase("exited", "exited", []string{"p_coder-1"}, []int{30001}, nil),
	} {
		if got := LocalPortsDown(observed); len(got) != 0 {
			t.Errorf("nothing is down: %v", got)
		}
	}
}
