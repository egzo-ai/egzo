// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"errors"
	"slices"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func left(name, actor string) links.RemovedAgent {
	return links.RemovedAgent{Name: name, Template: "coder", Actor: actor, Items: []links.AgentData{{Kind: hublink.DataHome, Name: "web_" + name + "-home"}}}
}

func TestAnyUserOfAProjectSeesReusesAndCleansUpWhatRemovedAgentsLeft(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	r.operator()
	alice, bob, vera, stranger := r.login("alice"), r.login("bob"), r.login("vera"), r.login("stranger")
	project := r.id("web")
	r.store.SetRole(ctx, project, alice.ID, rbac.User)
	r.store.SetRole(ctx, project, bob.ID, rbac.User)
	r.store.SetRole(ctx, project, vera.ID, rbac.Viewer)
	web.SetRemoved(left("old", rbac.Actor(alice.ID)), left("older", rbac.Actor(alice.ID)))

	list, err := r.hub.Removed(ctx, bob, project)
	if err != nil || len(list) != 2 || list[0].Name != "old" || list[0].Actor != rbac.Actor(alice.ID) || list[0].Task != nil {
		t.Fatalf("removed = %+v %v", list, err)
	}
	if _, err := r.hub.Removed(ctx, vera, project); err == nil {
		t.Error("a viewer sees what removed agents left")
	}
	if _, err := r.hub.StartPrune(ctx, vera, project, "old"); err == nil {
		t.Error("a viewer cleans up")
	}
	if _, err := r.hub.StartPrune(ctx, stranger, project, "old"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a stranger: %v", err)
	}

	pruned, err := r.hub.StartPrune(ctx, bob, project, "old")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.hub.waitTask(ctx, pruned.ID); err != nil {
		t.Fatal(err)
	}
	reused, err := r.hub.StartSpawn(ctx, bob, project, Spawning{Template: "coder", Name: "older", Reuse: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.hub.waitTask(ctx, reused.ID); err != nil {
		t.Fatal(err)
	}
	if spawns := web.Spawns(); len(spawns) != 1 || !spawns[0].Reuse {
		t.Errorf("spawns = %+v", spawns)
	}
	if list, err := r.hub.Removed(ctx, bob, project); err != nil || len(list) != 0 {
		t.Errorf("removed at the end = %+v %v", list, err)
	}
	entries, err := r.store.AuditOf(ctx, project, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(entries, func(e store.AuditEntry) bool {
		return e.Action == "agent.prune" && e.Allowed && e.Detail == "old" && e.Actor == rbac.Actor(bob.ID)
	}) {
		t.Errorf("the clean-up is not in the audit log: %+v", entries)
	}
}

func TestACleanUpIsOnItsNameAndNotOnAnAgentAndAFailedOneCanBeDismissed(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	r.operator()
	alice, bob := r.login("alice"), r.login("bob")
	project := r.id("web")
	r.store.SetRole(ctx, project, alice.ID, rbac.User)
	r.store.SetRole(ctx, project, bob.ID, rbac.User)
	web.SetRemoved(left("old", "operator"))
	web.Hold()
	web.FailNext("the volume is in use")
	pruned, err := r.hub.StartPrune(ctx, alice, project, "old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.hub.StartSpawn(ctx, bob, project, Spawning{Template: "coder", Name: "old", Reuse: true}); !errors.As(err, new(BusyError)) {
		t.Errorf("a spawn under a name that is being cleaned up: %v", err)
	}
	if _, n := r.agentIn(bob, project, "old"); n != 0 {
		t.Error("a clean-up shows as an agent")
	}
	web.Release()
	r.hub.WaitForTasks()
	list, err := r.hub.Removed(ctx, bob, project)
	if err != nil || len(list) != 1 || list[0].Task == nil || list[0].Task.State != store.TaskFailed || list[0].Task.Err != "the volume is in use" {
		t.Fatalf("after a failure: %+v %v", list, err)
	}
	if _, n := r.agentIn(bob, project, "old"); n != 0 {
		t.Error("a failed clean-up shows as an agent")
	}
	if err := r.hub.DismissTask(ctx, bob, project, pruned.ID); err != nil {
		t.Errorf("dismiss: %v", err)
	}
	if list, _ := r.hub.Removed(ctx, bob, project); len(list) != 1 || list[0].Task != nil {
		t.Errorf("once dismissed: %+v", list)
	}

	web.SetAgent(agent("alive", "operator"))
	eventually(t, "the agent", func() bool { _, n := r.agentIn(bob, project, "alive"); return n == 1 })
	if _, err := r.hub.StartPrune(ctx, bob, project, "alive"); !errors.As(err, new(ExistsError)) {
		t.Errorf("a clean-up of an agent that exists: %v", err)
	}
}

func TestALinkWithoutAgentDataIsNotAskedToKeepReuseOrCleanUpData(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeatures(without(hublink.Features, hublink.FeatureAgentData))
	web := r.adopt(f)
	web.SetAgent(agent("alive", "operator"))
	op, project := r.operator(), r.id("web")
	eventually(t, "the agent", func() bool { _, n := r.agentIn(op, project, "alive"); return n == 1 })
	off := func(what string, err error) {
		t.Helper()
		var unsupported *hublink.Unsupported
		if !errors.As(err, &unsupported) || unsupported.Feature != hublink.FeatureAgentData {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := r.hub.Removed(ctx, op, project)
	off("removed", err)
	_, err = r.hub.StartPrune(ctx, op, project, "old")
	off("prune", err)
	_, err = r.hub.StartSpawn(ctx, op, project, Spawning{Template: "coder", Name: "old", Reuse: true})
	off("reuse", err)
	_, err = r.hub.StartOperation(ctx, op, VerbRm, project, r.aid(project, "alive"), true)
	off("keep data", err)
	if err := r.hub.Operate(ctx, op, VerbRm, project, r.aid(project, "alive")); err != nil {
		t.Errorf("a removal needs no feature: %v", err)
	}
}
