// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"slices"
	"strings"
	"testing"
)

func TestASpawnsStarterTaskAndUnattendedGoTogether(t *testing.T) {
	for _, c := range []struct {
		req   SpawnRequest
		actor string
		ok    bool
	}{
		{SpawnRequest{}, "operator", true},
		{SpawnRequest{StarterName: "Joe", Task: "list the open issues"}, "user:u7", true},
		{SpawnRequest{StarterName: "Joe", Task: "list the open issues", Unattended: true}, "user:u7", true},
		{SpawnRequest{Task: "a task the operator typed"}, "operator", true},
		{SpawnRequest{Unattended: true}, "user:u7", false},              // nothing to start on, and nobody to type it
		{SpawnRequest{Task: "x", Unattended: true}, "operator", true},   // unattended is a nudge: any starter
		{SpawnRequest{StarterName: "Joe"}, "operator", false},           // only a hub user has a name
		{SpawnRequest{StarterName: "two\nlines"}, "user:u7", false},     // one line
		{SpawnRequest{StarterName: "\x1b[2Jcleared"}, "user:u7", false}, // nothing a terminal acts on
		{SpawnRequest{StarterName: strings.Repeat("j", 101)}, "user:u7", false},
		{SpawnRequest{Task: strings.Repeat("t", maxTask+1)}, "user:u7", false},
	} {
		if err := checkStart(c.req, c.actor); (err == nil) != c.ok {
			t.Errorf("%+v by %s: %v, want ok %v", c.req, c.actor, err, c.ok)
		}
	}
}

func TestAnAgentChildNeedsItsParentsInstanceIdAndOnlyItHasOne(t *testing.T) {
	const parent = "01JAB3C4D5E6F7G8H9JKMNPQRS"
	for _, c := range []struct {
		actor, parent string
		ok            bool
	}{
		{"operator", "", true},
		{"user:u7", "", true},
		{"agent:coder-1", parent, true},
		{"agent:coder-1", "", false},     // its parent's id, never only its name
		{"operator", parent, false},      // only an agent's child has one
		{"user:u7", parent, false},       // only an agent's child has one
		{"agent:coder-1", "nope", false}, // an instance id is a ULID
	} {
		if err := checkParent(c.actor, c.parent); (err == nil) != c.ok {
			t.Errorf("%s with parent %q: %v, want ok %v", c.actor, c.parent, err, c.ok)
		}
	}
}

func TestAnAgentsEnvironmentSaysWhoStartedIt(t *testing.T) {
	if got := starterEnv(InstanceIdentity{}); !slices.Equal(got, []string{"EGZO_STARTER=operator"}) {
		t.Errorf("no actor = %v", got)
	}
	got := starterEnv(InstanceIdentity{Actor: "user:u7", StarterName: "Joe", Unattended: true})
	if want := []string{"EGZO_STARTER=user:u7", "EGZO_STARTER_NAME=Joe", "EGZO_UNATTENDED=1"}; !slices.Equal(got, want) {
		t.Errorf("a hub user's unattended agent = %v, want %v", got, want)
	}
}

func TestAnAgentsChildWorksForItsParentsPrincipalAndAnyoneElseForTheirActor(t *testing.T) {
	for _, c := range []struct {
		req   SpawnRequest
		actor string
		want  string // empty: refused
	}{
		{SpawnRequest{}, "user:u7", "user:u7"},
		{SpawnRequest{Principal: "user:u7"}, "agent:coder-1", "user:u7"},
		{SpawnRequest{}, "agent:coder-1", ""},                        // it must say whose
		{SpawnRequest{Principal: "agent:lead"}, "agent:coder-1", ""}, // a principal is never an agent
	} {
		got, err := principalOf(c.req, c.actor)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%+v as %s: %q, %v; want %q", c.req, c.actor, got, err, c.want)
		}
	}
}
