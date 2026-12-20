// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package store

import (
	"errors"
	"testing"
	"time"
)

func TestAnAgentIsKeptByItsIdAfterItIsRemovedAndANewOneMayTakeItsName(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	other := registered(t, s, "other")
	at := time.Now().Truncate(time.Millisecond)
	first, second := "01JBX7Q0000000000000000001", "01JBX7Q0000000000000000002"
	if err := s.SeeAgents(ctx, web, []SeenAgent{{ID: first, Name: "coder-1", Template: "coder", Owner: "user:u1"}}, at); err != nil {
		t.Fatal(err)
	}
	// coder-1 is removed, and a new agent takes its name
	if err := s.SeeAgents(ctx, web, []SeenAgent{{ID: second, Name: "coder-1", Template: "coder"}}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	gone, err := s.Agent(ctx, web, first)
	if err != nil || gone.Name != "coder-1" || !gone.Gone() || !gone.Removed.Equal(at.Add(time.Minute)) || !gone.Created.Equal(at) || gone.Owner != "user:u1" {
		t.Fatalf("the removed agent = %+v, %v", gone, err)
	}
	live, err := s.Agent(ctx, web, second)
	if err != nil || live.Gone() || live.Template != "coder" {
		t.Fatalf("the new agent = %+v, %v", live, err)
	}
	all, err := s.AgentsOf(ctx, web)
	if err != nil || len(all) != 2 || all[first].Name != "coder-1" || all[second].Gone() {
		t.Fatalf("agents = %+v, %v", all, err)
	}

	// a project names only its own agents: another project reporting the same id gets a row of its own
	if err := s.SeeAgents(ctx, other, []SeenAgent{{ID: second, Name: "impostor"}}, at); err != nil {
		t.Fatal(err)
	}
	if live, _ := s.Agent(ctx, web, second); live.Name != "coder-1" {
		t.Errorf("another project renamed web's agent: %+v", live)
	}
	if _, err := s.Agent(ctx, web, "01JBX7Q0000000000000000009"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}

	// a rename is kept, and an agent the project has again is no longer removed
	if err := s.SeeAgents(ctx, web, []SeenAgent{{ID: first, Name: "coder-9"}, {ID: second, Name: "coder-1"}}, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if back, _ := s.Agent(ctx, web, first); back.Gone() || back.Name != "coder-9" || !back.Created.Equal(at) {
		t.Errorf("the agent back = %+v", back)
	}
}

func TestAnAgentsGitIdentityIsKeptWithItsHistory(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	at := time.Now().Truncate(time.Millisecond)
	id := "01JBX7Q0000000000000000001"
	if err := s.SeeAgents(ctx, web, []SeenAgent{{ID: id, Name: "ada", Template: "coder", Owner: "user:u1",
		GitName: "Ada Lovelace", GitEmail: "ada@example.com", GitCoAuthor: true}}, at); err != nil {
		t.Fatal(err)
	}
	if a, err := s.Agent(ctx, web, id); err != nil || a.GitName != "Ada Lovelace" || a.GitEmail != "ada@example.com" || !a.GitCoAuthor {
		t.Fatalf("the agent = %+v, %v", a, err)
	}
	if err := s.SeeAgents(ctx, web, nil, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if gone, err := s.Agent(ctx, web, id); err != nil || !gone.Gone() || gone.GitName != "Ada Lovelace" || gone.GitEmail != "ada@example.com" || !gone.GitCoAuthor {
		t.Errorf("the removed agent = %+v, %v", gone, err)
	}
}
