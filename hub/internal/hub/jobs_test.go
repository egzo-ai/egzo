// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func jobEvent(kind, id, agent, actor, state, reason string) links.Event {
	job := &hublink.JobEvent{
		Template: "prod-deploy", Image: "docker.io/library/alpine:3", Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Reference: "docker.io/library/alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Request:   "the-request-hash", Egress: "prod", Timeout: "10m", Runtime: "kata",
		Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}, Command: []string{"./deploy.sh", "--now"},
		Files: []string{"deploy.sh", "notes/plan.txt"}, Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"}, State: state,
		Description: "deploy the release",
	}
	if kind == "job.denied" {
		job.DeniedReason = reason
	} else {
		job.Reason = reason
	}
	return links.Event{Type: kind, ID: id, AgentID: fake.IDOf(agent), AgentName: agent, Actor: actor, Time: time.Now(), Job: job}
}

func TestAPendingJobWaitsInTheInboxOfTheProjectsAdminsAndOwnersOnly(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.Owner)
	r.store.SetRole(ctx, id, carol.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))
	web.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))

	eventually(t, "the request in the approvers' inboxes", func() bool {
		a, _ := r.hub.InboxOpen(ctx, alice)
		b, _ := r.hub.InboxOpen(ctx, bob)
		c, _ := r.hub.InboxOpen(ctx, carol)
		return a == 1 && b == 1 && c == 0
	})
	items, err := r.hub.Inbox(ctx, alice, false)
	if err != nil || len(items) != 1 {
		t.Fatalf("alice's inbox = %+v %v", items, err)
	}
	it := items[0]
	if it.Kind != "job" || it.ID != "j1" || it.Project != id || it.ProjectName != "web" || it.Agent != fake.IDOf("coder-1") || it.AgentName != "coder-1" || it.Job == nil {
		t.Fatalf("the job card = %+v", it)
	}
	if j := it.Job; j.Template != "prod-deploy" || j.Reference != "docker.io/library/alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" ||
		j.Egress != "prod" || j.Timeout != "10m" || j.Runtime != "kata" || j.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) ||
		len(j.Command) != 2 || len(j.Files) != 2 || len(j.Secrets) != 1 || len(j.Services) != 1 || !j.CanDecide || j.State != hublink.JobPending {
		t.Errorf("the job = %+v", j)
	}
	// A user of the project is not an approver, and neither is an operator who holds no role there.
	if n, _ := r.hub.InboxOpen(ctx, carol); n != 0 {
		t.Errorf("a user's inbox counts a job approval: %d", n)
	}
	if _, err := r.hub.Job(ctx, carol, id, "j1"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user reading the approval view: %v", err)
	}
	if _, err := r.hub.Jobs(ctx, carol, id); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user listing the jobs: %v", err)
	}
	// The agent waiting on a job approval is on the approver's graph, not on a user's.
	graph := func(u store.User) GraphAgent {
		g, err := r.hub.Graph(ctx, u, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range g.Agents {
			if a.Name == "coder-1" {
				return a
			}
		}
		t.Fatal("coder-1 is not on the graph")
		return GraphAgent{}
	}
	if a := graph(alice); a.WaitingOnYou != 1 || a.WaitingOnJob != 1 {
		t.Errorf("the approver's graph = %+v", a)
	}
	if a := graph(carol); a.WaitingOnYou != 0 || a.WaitingOnJob != 0 {
		t.Errorf("a user's graph = %+v", a)
	}

	// Once denied, it leaves the inbox and the graph badge.
	web.PushEvent(jobEvent("job.denied", "j1", "coder-1", "user:"+alice.ID, hublink.JobDenied, "no"))
	eventually(t, "the denied job to leave the inbox", func() bool { n, _ := r.hub.InboxOpen(ctx, alice); return n == 0 })
	if a := graph(alice); a.WaitingOnYou != 0 {
		t.Errorf("the graph after the denial = %+v", a)
	}
}

func TestDecisionsAreForAdminsAndOwnersBoundToTheHashAndRecorded(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	if err := r.hub.SetOperator(ctx, r.operator(), carol.ID, true); err != nil {
		t.Fatal(err)
	}
	carol, _ = r.store.User(ctx, carol.ID)
	web.SetAgent(agent("coder-1", "operator"))
	event := jobRequestWith("j1", "coder-1", map[string]string{"deploy.sh": "#!/bin/sh\ntrue\n"}, "deploy the release")
	hash := event.Job.Request
	web.PushEvent(event)
	eventually(t, "the request", func() bool {
		j, _ := r.store.JobByID(ctx, id, "j1")
		return j.State == hublink.JobPending && j.Request != ""
	})

	if err := r.hub.ApproveJob(ctx, bob, id, "j1", hash); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user approving: %v", err)
	}
	if err := r.hub.ApproveJob(ctx, carol, id, "j1", hash); !errors.Is(err, ErrForbidden) {
		t.Errorf("an operator without a role approving: %v", err)
	}
	var conflict ConflictError
	if err := r.hub.ApproveJob(ctx, alice, id, "j1", "another-hash"); !errors.As(err, &conflict) || !strings.Contains(err.Error(), "hash") {
		t.Errorf("a wrong hash: %v", err)
	}
	if err := r.hub.ApproveJob(ctx, alice, id, "j1", hash); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if calls := web.Calls(); !contains(calls, "approve_job j1 "+hash+" user:"+alice.ID) {
		t.Errorf("the link heard %q", calls)
	}
	job, _ := r.store.JobByID(ctx, id, "j1")
	if job.State != hublink.JobApproved || job.Actor != "user:"+alice.ID || job.DecidedAt.IsZero() || job.Request != hash {
		t.Errorf("the recorded decision = %+v", job)
	}
	entries, _ := r.store.AuditOf(ctx, id, 20)
	if len(entries) == 0 || entries[0].Action != "job.approve" || entries[0].Actor != "user:"+alice.ID || !entries[0].Allowed || !strings.Contains(entries[0].Detail, hash) {
		t.Errorf("audit = %+v", entries[:1])
	}
	// A decided job cannot be approved again.
	if err := r.hub.ApproveJob(ctx, alice, id, "j1", hash); !errors.As(err, &conflict) {
		t.Errorf("a second approval: %v", err)
	}

	// Deny with a reason, bound to the same hash; the reason is kept and audited.
	web.PushEvent(jobEvent("job.request", "j2", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	eventually(t, "the second request", func() bool { j, _ := r.store.JobByID(ctx, id, "j2"); return j.State == hublink.JobPending })
	if err := r.hub.DenyJob(ctx, bob, id, "j2", "the-request-hash", "no"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user denying: %v", err)
	}
	if err := r.hub.DenyJob(ctx, alice, id, "j2", "wrong", "no"); !errors.As(err, &conflict) {
		t.Errorf("a wrong hash denying: %v", err)
	}
	if err := r.hub.DenyJob(ctx, alice, id, "j2", "the-request-hash", "it deploys on a Sunday"); err != nil {
		t.Fatalf("deny: %v", err)
	}
	if calls := web.Calls(); !contains(calls, "deny_job j2 the-request-hash user:"+alice.ID+" it deploys on a Sunday") {
		t.Errorf("the link heard %q", calls)
	}
	job, _ = r.store.JobByID(ctx, id, "j2")
	if job.State != hublink.JobDenied || job.DeniedReason != "it deploys on a Sunday" || job.Actor != "user:"+alice.ID || job.DecidedAt.IsZero() {
		t.Errorf("the recorded denial = %+v", job)
	}
	entries, _ = r.store.AuditOf(ctx, id, 20)
	if len(entries) == 0 || entries[0].Action != "job.deny" || !strings.Contains(entries[0].Detail, "it deploys on a Sunday") {
		t.Errorf("audit = %+v", entries[:1])
	}

	// Kill only a running job, with the hash it was approved with.
	web.PushEvent(jobEvent("job.running", "j3", "coder-1", "egzo", hublink.JobRunning, ""))
	eventually(t, "the running job", func() bool { j, _ := r.store.JobByID(ctx, id, "j3"); return j.State == hublink.JobRunning })
	if err := r.hub.KillJob(ctx, bob, id, "j3", "the-request-hash"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user killing: %v", err)
	}
	if err := r.hub.KillJob(ctx, alice, id, "j3", "wrong"); !errors.As(err, &conflict) {
		t.Errorf("a wrong hash kill: %v", err)
	}
	if err := r.hub.KillJob(ctx, alice, id, "j1", hash); !errors.As(err, &conflict) {
		t.Errorf("killing an approved, not running, job: %v", err)
	}
	if err := r.hub.KillJob(ctx, alice, id, "j3", "the-request-hash"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if calls := web.Calls(); !contains(calls, "kill_job j3 the-request-hash user:"+alice.ID) {
		t.Errorf("the link heard %q", calls)
	}
	entries, _ = r.store.AuditOf(ctx, id, 20)
	if len(entries) == 0 || entries[0].Action != "job.kill" || entries[0].Actor != "user:"+alice.ID || !entries[0].Allowed {
		t.Errorf("kill audit = %+v", entries[:1])
	}
	killed := jobEvent("job.killed", "j3", "coder-1", "egzo", hublink.JobKilled, "killed by user:"+alice.ID)
	killed.Job.KilledBy = "user:" + alice.ID
	web.PushEvent(killed)
	eventually(t, "the killed job", func() bool {
		j, _ := r.store.JobByID(ctx, id, "j3")
		return j.State == hublink.JobKilled && j.KilledBy == "user:"+alice.ID && j.KilledAt.IsZero() == false
	})
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestTheApprovalViewShowsTheBundleItsDescriptionsHostsAndRecentRequests(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob := r.login("alice"), r.login("bob")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))
	files := map[string]string{"deploy.sh": "#!/bin/sh\necho hi\n", "notes/plan.txt": "plan\n"}
	job := jobRequestWith("j1", "coder-1", files, "deploy the release")
	web.SetJob("coder-1", "j1", *job.Job)
	web.PushEvent(job)
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "j1"); return j.State == hublink.JobPending })
	// An older request of the same agent shows under recent job requests.
	web.PushEvent(jobEvent("job.request", "j0", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))

	detail, err := r.hub.Job(ctx, alice, id, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Bundle["deploy.sh"] != "#!/bin/sh\necho hi\n" || detail.Bundle["notes/plan.txt"] != "plan\n" {
		t.Errorf("bundle = %+v", detail.Bundle)
	}
	if detail.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) {
		t.Errorf("resources = %+v", detail.Resources)
	}
	if detail.SecretDescriptions["env/DEPLOY_KEY"] != "SSH private key for deploy@prod, PEM" ||
		detail.ServiceDescriptions["db"] != "the production database" {
		t.Errorf("descriptions = %v %v (spec error %q)", detail.SecretDescriptions, detail.ServiceDescriptions, detail.SpecError)
	}
	if !slices.Equal(detail.AllowedHosts, []string{"db.example.com", "prod.example.com", "github.com", "api.github.com"}) {
		t.Errorf("allowed hosts = %v", detail.AllowedHosts)
	}
	if len(detail.SSHServers) != 1 || detail.SSHServers[0] != (SSHServerView{Name: "prod", User: "deploy", Host: "prod.example.com", Port: 22}) {
		t.Errorf("ssh servers = %+v", detail.SSHServers)
	}
	if !slices.Equal(detail.ServiceHosts["github"], []string{"github.com", "api.github.com"}) {
		t.Errorf("service hosts = %v", detail.ServiceHosts)
	}
	if len(detail.RecentJobs) < 2 || detail.RecentJobs[0].Agent != fake.IDOf("coder-1") || !detail.CanDecide {
		t.Errorf("recent jobs = %+v", detail.RecentJobs)
	}
	if _, err := r.hub.Job(ctx, bob, id, "j1"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user reading the approval view: %v", err)
	}
}

func TestATimeoutKillKeepsTheApprovalAndRecordsTheTimeout(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob := r.login("alice"), r.login("bob")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "operator"))
	web.PushEvent(jobEvent("job.request", "jt", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "jt"); return j.State == hublink.JobPending })

	web.PushEvent(jobEvent("job.approved", "jt", "coder-1", "user:"+bob.ID, hublink.JobApproved, ""))
	eventually(t, "the approval", func() bool {
		j, _ := r.store.JobByID(ctx, id, "jt")
		return j.State == hublink.JobApproved && j.Actor == "user:"+bob.ID && !j.DecidedAt.IsZero()
	})
	approved, _ := r.store.JobByID(ctx, id, "jt")
	web.PushEvent(jobEvent("job.running", "jt", "coder-1", "egzo", hublink.JobRunning, ""))
	eventually(t, "the run", func() bool { j, _ := r.store.JobByID(ctx, id, "jt"); return j.State == hublink.JobRunning })

	killed := jobEvent("job.killed", "jt", "coder-1", "egzo", hublink.JobKilled, "it reached the job template's timeout (10m)")
	killed.Job.KilledBy = "timeout"
	web.PushEvent(killed)
	eventually(t, "the timeout kill", func() bool {
		j, _ := r.store.JobByID(ctx, id, "jt")
		return j.State == hublink.JobKilled && j.KilledBy == "timeout" && !j.KilledAt.IsZero()
	})
	job, _ := r.store.JobByID(ctx, id, "jt")
	if job.Actor != "user:"+bob.ID || !job.DecidedAt.Equal(approved.DecidedAt) {
		t.Errorf("the approval was overwritten by the timeout: actor %q decided %v, before %q %v", job.Actor, job.DecidedAt, approved.Actor, approved.DecidedAt)
	}
	if job.KilledBy != "timeout" || !strings.Contains(job.Reason, "timeout") {
		t.Errorf("the end = killed by %q, reason %q", job.KilledBy, job.Reason)
	}
	detail, err := r.hub.Job(ctx, alice, id, "jt")
	if err != nil {
		t.Fatal(err)
	}
	if detail.KilledBy != "timeout" || detail.KilledByName != "timeout" || detail.KilledAt == nil ||
		detail.Actor != "user:"+bob.ID || detail.ActorName != "bob" {
		t.Errorf("the view = killed by %q (%q) at %v, approved by %q (%q)", detail.KilledBy, detail.KilledByName, detail.KilledAt, detail.Actor, detail.ActorName)
	}
}

func TestAHubKillKeepsTheApprovalAndRecordsTheKiller(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob := r.login("alice"), r.login("bob")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "operator"))
	web.PushEvent(jobEvent("job.request", "jk", "coder-1", "agent:"+fake.IDOf("coder-1"), hublink.JobPending, ""))
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "jk"); return j.State == hublink.JobPending })
	web.PushEvent(jobEvent("job.approved", "jk", "coder-1", "user:"+bob.ID, hublink.JobApproved, ""))
	eventually(t, "the approval", func() bool {
		j, _ := r.store.JobByID(ctx, id, "jk")
		return j.State == hublink.JobApproved && j.Actor == "user:"+bob.ID && !j.DecidedAt.IsZero()
	})
	approved, _ := r.store.JobByID(ctx, id, "jk")
	running := jobEvent("job.running", "jk", "coder-1", "egzo", hublink.JobRunning, "")
	web.SetJob("coder-1", "jk", *running.Job)
	web.PushEvent(running)
	eventually(t, "the run", func() bool { j, _ := r.store.JobByID(ctx, id, "jk"); return j.State == hublink.JobRunning })

	if err := r.hub.KillJob(ctx, alice, id, "jk", "the-request-hash"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	eventually(t, "the killed job", func() bool {
		j, _ := r.store.JobByID(ctx, id, "jk")
		return j.State == hublink.JobKilled && j.KilledBy == "user:"+alice.ID && !j.KilledAt.IsZero()
	})
	job, _ := r.store.JobByID(ctx, id, "jk")
	if job.Actor != "user:"+bob.ID || !job.DecidedAt.Equal(approved.DecidedAt) {
		t.Errorf("the approval was overwritten by the hub kill: actor %q decided %v, before %q %v", job.Actor, job.DecidedAt, approved.Actor, approved.DecidedAt)
	}
	detail, err := r.hub.Job(ctx, alice, id, "jk")
	if err != nil {
		t.Fatal(err)
	}
	if detail.KilledBy != "user:"+alice.ID || detail.KilledByName != "alice" || detail.KilledAt == nil ||
		detail.Actor != "user:"+bob.ID || detail.ActorName != "bob" {
		t.Errorf("the view = killed by %q (%q) at %v, approved by %q (%q)", detail.KilledBy, detail.KilledByName, detail.KilledAt, detail.Actor, detail.ActorName)
	}
}

func TestAJobRequestSurvivesTheHubAndKeepsTheApproval(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	_ = web
	first := hublink.JobEvent{Template: "deploy", State: hublink.JobPending, Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}}
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "job.request", ID: "j1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "agent:" + fake.IDOf("coder-1"), Time: time.Now(),
		Job: &first}); err != nil {
		t.Fatal(err)
	}
	approved := first
	approved.State = hublink.JobApproved
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "job.approved", ID: "j1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "user:u1", Time: time.Now(),
		Job: &approved}); err != nil {
		t.Fatal(err)
	}
	running := first
	running.State = hublink.JobRunning
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "job.running", ID: "j1", AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Actor: "egzo", Time: time.Now(),
		Job: &running}); err != nil {
		t.Fatal(err)
	}
	job, err := r.store.JobByID(ctx, id, "j1")
	if err != nil || job.Template != "deploy" || job.State != hublink.JobRunning || job.Actor != "user:u1" ||
		job.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) || job.DecidedAt.IsZero() {
		t.Errorf("job after full events = %+v %v", job, err)
	}
}

func TestAJobEventsResourceLimitsAreCleaned(t *testing.T) {
	out := cleanJobEvent(hublink.JobEvent{Resources: config.Resources{CPUs: -1, Memory: strings.Repeat("x", maxWord+20), Pids: -3}})
	if out.Resources.CPUs != 0 || out.Resources.Pids != 0 || len(out.Resources.Memory) != maxWord {
		t.Errorf("cleaned resources = %+v", out.Resources)
	}
	kept := cleanJobEvent(hublink.JobEvent{Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}})
	if kept.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) {
		t.Errorf("kept resources = %+v", kept.Resources)
	}
	if got := effectiveJobResources(config.Resources{Memory: "512m"}); got.Pids != config.DefaultPids || got.Memory != "512m" {
		t.Errorf("sparse effective resources = %+v, want the default pids", got)
	}
	if got := effectiveJobResources(config.Resources{Pids: 64}); got.Pids != 64 {
		t.Errorf("explicit effective pids = %d, want 64", got.Pids)
	}
	files := make([]string, hublink.MaxJobFiles+5)
	for i := range files {
		files[i] = "file.sh"
	}
	if out := cleanJobEvent(hublink.JobEvent{Files: files}); len(out.Files) != hublink.MaxJobFiles {
		t.Errorf("cleaned files = %d, want the shared limit %d", len(out.Files), hublink.MaxJobFiles)
	}
}

// jobRequestWith returns a job.request event whose hash covers the bundle and description, as control sends it (#463).
func jobRequestWith(id, agent string, bundle map[string]string, description string) links.Event {
	event := jobEvent("job.request", id, agent, "agent:"+agent, hublink.JobPending, "")
	event.Job.Description = description
	event.Job.Bundle = bundle
	event.Job.Request = hublink.JobEventHash(*event.Job, bundle)
	return event
}

func TestTheJobAuditRecordKeepsTheDescriptionBundleAndVerifiedOutput(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob := r.login("alice"), r.login("bob")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.Owner)
	web.SetAgent(agent("coder-1", "operator"))
	files := map[string]string{"deploy.sh": "#!/bin/sh\necho hi\n", "notes/plan.txt": "plan\n"}
	request := jobRequestWith("ja", "coder-1", files, "deploy the release after review")
	web.PushEvent(request)
	eventually(t, "the audited request", func() bool {
		j, _ := r.store.JobByID(ctx, id, "ja")
		return j.State == hublink.JobPending && len(j.Bundle) == 2
	})
	// The hub writes the agent's description into its audit log.
	entries, _ := r.store.AuditOf(ctx, id, 20)
	found := false
	for _, entry := range entries {
		if entry.Action == "job.request" && entry.AgentID == fake.IDOf("coder-1") && strings.Contains(entry.Detail, "deploy the release after review") {
			found = true
		}
	}
	if !found {
		t.Errorf("the audit log does not record the job's description: %+v", entries)
	}

	for _, user := range []store.User{alice, bob} {
		detail, err := r.hub.Job(ctx, user, id, "ja")
		if err != nil {
			t.Fatalf("reading the job: %v", err)
		}
		if detail.Description != "deploy the release after review" {
			t.Errorf("description = %q", detail.Description)
		}
		if detail.Bundle["deploy.sh"] != files["deploy.sh"] || detail.Bundle["notes/plan.txt"] != files["notes/plan.txt"] {
			t.Errorf("bundle = %+v", detail.Bundle)
		}
	}

	// The end carries the output; without clipping its hash must match, and the clipped flag stays what the link said.
	output := "hi\nexit 0\n"
	sum := sha256.Sum256([]byte(output))
	done := jobEvent("job.done", "ja", "coder-1", "egzo", hublink.JobDone, "")
	done.Job.Description = "deploy the release after review"
	done.Job.Exit, done.Job.OutputHash = 0, hex.EncodeToString(sum[:])
	done.Job.Stdout, done.Job.Output = "hi\n", output
	web.PushEvent(done)
	eventually(t, "the output to be kept", func() bool {
		j, _ := r.store.JobByID(ctx, id, "ja")
		return j.State == hublink.JobDone && j.Output == output
	})
	detail, err := r.hub.Job(ctx, alice, id, "ja")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Stdout != "hi\n" || detail.Output != output || detail.OutputHash != hex.EncodeToString(sum[:]) || detail.OutputClipped {
		t.Errorf("the audit output = %+v", detail)
	}
	if detail.Bundle["deploy.sh"] != files["deploy.sh"] {
		t.Errorf("the bundle was lost when the job ended: %+v", detail.Bundle)
	}

	// A clipped output is kept with its flag and the full hash, even though the clipped text cannot match that hash.
	clipped := jobEvent("job.done", "ja", "coder-1", "egzo", hublink.JobDone, "")
	clipped.Job.Exit, clipped.Job.OutputHash = 0, strings.Repeat("f", 64)
	clipped.Job.Stdout, clipped.Job.Output, clipped.Job.OutputClipped = "cut", "cut", true
	// A later snapshot of the same finished state with the clipped flag replaces the record.
	clipped.Job.Description = ""
	clipped.Time = time.Now().Add(time.Second)
	if err := r.hub.handleEvent(ctx, id, clipped); err != nil {
		t.Fatal(err)
	}
	job, _ := r.store.JobByID(ctx, id, "ja")
	if job.Output != "cut" || !job.OutputClipped || job.OutputHash != strings.Repeat("f", 64) {
		t.Errorf("the clipped output = %+v", job)
	}
}

func TestBundlesAreKeptForDeniedAndCancelledRequests(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	web.SetAgent(agent("coder-1", "operator"))
	files := map[string]string{"run.sh": "#!/bin/sh\ntrue\n"}
	for _, state := range []struct{ job, kind, newState string }{
		{"denied-job", "job.denied", hublink.JobDenied},
		{"cancelled-job", "job.cancelled", hublink.JobCancelled},
	} {
		web.PushEvent(jobRequestWith(state.job, "coder-1", files, "why not"))
		eventually(t, "the request", func() bool {
			j, _ := r.store.JobByID(ctx, id, state.job)
			return j.State == hublink.JobPending && len(j.Bundle) == 1
		})
		after := jobEvent(state.kind, state.job, "coder-1", "user:u1", state.newState, "no")
		after.Job.Description = "why not"
		web.PushEvent(after)
		eventually(t, "the decision", func() bool { j, _ := r.store.JobByID(ctx, id, state.job); return j.State == state.newState })
		job, _ := r.store.JobByID(ctx, id, state.job)
		if job.Bundle["run.sh"] != files["run.sh"] || job.Description != "why not" {
			t.Errorf("%s lost its audit record: %+v", state.newState, job)
		}
	}
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	for _, job := range []string{"denied-job", "cancelled-job"} {
		detail, err := r.hub.Job(ctx, alice, id, job)
		if err != nil || detail.Bundle["run.sh"] != files["run.sh"] {
			t.Errorf("the %s bundle after the fact = %+v (%v)", job, detail.Bundle, err)
		}
	}
}

func TestAJobBundleOrOutputThatDoesNotMatchItsHashIsNotKept(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	event := jobRequestWith("bad-bundle", "coder-1", map[string]string{"run.sh": "#!/bin/sh\ntrue\n"}, "a reason")
	event.Job.Request = strings.Repeat("0", 64)
	web.PushEvent(event)
	eventually(t, "the bad request", func() bool { j, _ := r.store.JobByID(ctx, id, "bad-bundle"); return j.State == hublink.JobPending })
	job, _ := r.store.JobByID(ctx, id, "bad-bundle")
	if len(job.Bundle) != 0 {
		t.Errorf("a bundle that does not match the request hash was kept: %+v", job.Bundle)
	}

	web.PushEvent(jobRequestWith("bad-output", "coder-1", map[string]string{"run.sh": "x"}, "ok"))
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "bad-output"); return j.State == hublink.JobPending })
	done := jobEvent("job.done", "bad-output", "coder-1", "egzo", hublink.JobDone, "")
	done.Job.Description, done.Job.Output, done.Job.Stdout, done.Job.OutputHash = "ok", "tampered", "tampered", strings.Repeat("1", 64)
	web.PushEvent(done)
	eventually(t, "the end", func() bool { j, _ := r.store.JobByID(ctx, id, "bad-output"); return j.State == hublink.JobDone })
	job, _ = r.store.JobByID(ctx, id, "bad-output")
	if job.Output != "" || job.Stdout != "" {
		t.Errorf("output that does not match the output hash was kept: %+v", job)
	}
	if job.OutputHash != strings.Repeat("1", 64) {
		t.Errorf("the output hash was not kept: %q", job.OutputHash)
	}
}

func TestAJobWhoseFilesTheHubCouldNotVerifyIsDeniedButNotApproved(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "operator"))

	for name, edit := range map[string]func(*hublink.JobEvent){
		"another-hash": func(j *hublink.JobEvent) { j.Request = strings.Repeat("0", 64) },
		"no-files":     func(j *hublink.JobEvent) { j.Bundle = nil },
	} {
		event := jobRequestWith(name, "coder-1", map[string]string{"deploy.sh": "#!/bin/sh\ntrue\n"}, "deploy the release")
		edit(event.Job)
		web.PushEvent(event)
		eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, name); return j.State == hublink.JobPending })

		var conflict ConflictError
		err := r.hub.ApproveJob(ctx, alice, id, name, event.Job.Request)
		if !errors.As(err, &conflict) || !strings.Contains(err.Error(), "could not verify this job's files") || !strings.Contains(err.Error(), "upgrade the hub") {
			t.Errorf("%s: approving = %v", name, err)
		}
		if calls := web.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "approve_job "+name) }) {
			t.Errorf("%s: the link was asked to approve: %q", name, calls)
		}
		if job, _ := r.store.JobByID(ctx, id, name); job.State != hublink.JobPending {
			t.Errorf("%s: after the refusal the job is %s", name, job.State)
		}
		entries, _ := r.store.AuditOf(ctx, id, 20)
		if len(entries) == 0 || entries[0].Action != "job.approve" || entries[0].Allowed || entries[0].Actor != "user:"+alice.ID ||
			entries[0].AgentID != fake.IDOf("coder-1") || entries[0].Detail != "refused: the job's files are not verified" {
			t.Errorf("%s: audit = %+v", name, entries)
		}
		if err := r.hub.DenyJob(ctx, alice, id, name, event.Job.Request, "cannot read it"); err != nil {
			t.Errorf("%s: denying = %v", name, err)
		}
	}
}

func TestALaterPendingEventDoesNotKeepTheFilesOrDescriptionOfTheEarlierRequest(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "operator"))
	request := func(name string) links.Event {
		return jobRequestWith(name, "coder-1", map[string]string{"deploy.sh": "#!/bin/sh\ntrue\n"}, "deploy the release")
	}
	// push sends an event and waits until the hub has kept it, told by the time it carries
	at := time.Now().Truncate(time.Millisecond)
	push := func(event links.Event) store.Job {
		t.Helper()
		at = at.Add(time.Second)
		event.Time = at
		web.PushEvent(event)
		var job store.Job
		eventually(t, "the event", func() bool { job, _ = r.store.JobByID(ctx, id, event.ID); return job.Updated.Equal(event.Time) })
		return job
	}

	for name, edit := range map[string]func(*hublink.JobEvent){
		"another-hash":    func(j *hublink.JobEvent) { j.Request = strings.Repeat("0", 64) },
		"another-command": func(j *hublink.JobEvent) { j.Command = []string{"./deploy.sh", "--force"} },
	} {
		if job := push(request(name)); len(job.Bundle) != 1 {
			t.Fatalf("%s: the valid request has no files: %+v", name, job)
		}
		later := request(name)
		edit(later.Job)
		later.Job.Bundle = nil
		push(later)
		var conflict ConflictError
		if err := r.hub.ApproveJob(ctx, alice, id, name, later.Job.Request); !errors.As(err, &conflict) || !strings.Contains(err.Error(), "could not verify this job's files") {
			t.Errorf("%s: approving = %v", name, err)
		}
		if calls := web.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "approve_job "+name) }) {
			t.Errorf("%s: the link was asked to approve: %q", name, calls)
		}
		if err := r.hub.DenyJob(ctx, alice, id, name, later.Job.Request, ""); err != nil {
			t.Errorf("%s: denying = %v", name, err)
		}
	}

	// the same request twice, as a link may send it again, is approved, and the approved job keeps its files
	twice := request("twice")
	push(twice)
	push(twice)
	if err := r.hub.ApproveJob(ctx, alice, id, "twice", twice.Job.Request); err != nil {
		t.Errorf("approving a request sent twice = %v", err)
	}
	approved := request("twice")
	approved.Type, approved.Job.State, approved.Job.Bundle = "job.approved", hublink.JobApproved, nil
	approved.Job.Description = ""
	if job := push(approved); job.State != hublink.JobApproved || len(job.Bundle) != 1 || job.Description != "deploy the release" {
		t.Errorf("the approved job = %+v", job)
	}

	// a later request with an empty description, which its hash covers, does not show the earlier one
	push(request("undescribed"))
	undescribed := jobRequestWith("undescribed", "coder-1", map[string]string{"deploy.sh": "#!/bin/sh\ntrue\n"}, "")
	if job := push(undescribed); len(job.Bundle) != 1 || job.Description != "" {
		t.Errorf("the request without a description = %+v", job)
	}
}

func TestAJobWithTwoSpacesInAnArgumentKeepsItsFilesAndIsApproved(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "operator"))
	event := jobRequestWith("spaces", "coder-1", map[string]string{"deploy.sh": "#!/bin/sh\ntrue\n"}, "deploy the release")
	event.Job.Command = []string{"./deploy.sh", "a  b", "c\td "}
	event.Job.Request = hublink.JobEventHash(*event.Job, event.Job.Bundle)
	web.PushEvent(event)
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "spaces"); return j.State == hublink.JobPending })
	if job, _ := r.store.JobByID(ctx, id, "spaces"); job.Bundle["deploy.sh"] == "" || !slices.Equal(job.Command, []string{"./deploy.sh", "a b", "c d"}) {
		t.Errorf("the job = %+v", job)
	}
	if err := r.hub.ApproveJob(ctx, alice, id, "spaces", event.Job.Request); err != nil {
		t.Errorf("approving = %v", err)
	}
}

func TestAJobRequestCutByCleaningKeepsNoFiles(t *testing.T) {
	long := strings.Repeat("x", hublink.MaxJobArgBytes+1)
	many := func(n int) []string { return slices.Repeat([]string{"x"}, n) }
	files := map[string]string{"deploy.sh": "#!/bin/sh\ntrue\n"}
	for name, edit := range map[string]func(*hublink.JobEvent){
		"template":    func(j *hublink.JobEvent) { j.Template = long },
		"reference":   func(j *hublink.JobEvent) { j.Reference = long },
		"egress":      func(j *hublink.JobEvent) { j.Egress = long },
		"timeout":     func(j *hublink.JobEvent) { j.Timeout = long },
		"runtime":     func(j *hublink.JobEvent) { j.Runtime = long },
		"memory":      func(j *hublink.JobEvent) { j.Resources.Memory = long },
		"cpus":        func(j *hublink.JobEvent) { j.Resources.CPUs = -1 },
		"pids":        func(j *hublink.JobEvent) { j.Resources.Pids = -1 },
		"description": func(j *hublink.JobEvent) { j.Description = long },
		"argument":    func(j *hublink.JobEvent) { j.Command = []string{"./deploy.sh", long} },
		"arguments":   func(j *hublink.JobEvent) { j.Command = many(hublink.MaxJobCommandArgs + 1) },
		"secret":      func(j *hublink.JobEvent) { j.Secrets = []string{long} },
		"secrets":     func(j *hublink.JobEvent) { j.Secrets = many(hublink.MaxJobAllowList + 1) },
		"services":    func(j *hublink.JobEvent) { j.Services = many(hublink.MaxJobAllowList + 1) },
		"files": func(j *hublink.JobEvent) {
			j.Bundle = map[string]string{}
			for i := range hublink.MaxJobFiles + 1 {
				j.Bundle[strings.Repeat("f", i+1)] = "x"
			}
		},
	} {
		job := *jobRequestWith("cut", "coder-1", files, "deploy the release").Job
		edit(&job)
		job.Request = hublink.JobEventHash(job, job.Bundle)
		if kept := cleanJobEvent(job); len(kept.Bundle) != 0 {
			t.Errorf("%s: a request that was cut kept its files", name)
		}
	}
	// the longest request control accepts is not cut
	job := *jobRequestWith("full", "coder-1", files, strings.Repeat("d", hublink.MaxJobReason)).Job
	job.Command = append(slices.Repeat([]string{strings.Repeat("x", hublink.MaxJobArgBytes)}, hublink.MaxJobCommandArgs-1), "x")
	job.Secrets, job.Services = many(hublink.MaxJobAllowList), many(hublink.MaxJobAllowList)
	job.Request = hublink.JobEventHash(job, job.Bundle)
	if kept := cleanJobEvent(job); len(kept.Bundle) != 1 {
		t.Error("a request at control's limits lost its files")
	}
}

func TestJobOutputIsVisibleToAdminsAndOwnersOnlyAndAbsentFromOtherViewsAndPushes(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice, bob, carol := r.login("alice"), r.login("bob"), r.login("carol")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	r.store.SetRole(ctx, id, bob.ID, rbac.Owner)
	r.store.SetRole(ctx, id, carol.ID, rbac.User)
	web.SetAgent(agent("coder-1", "operator"))
	sink := newPushSink(t)
	r.hub.pushClient = sink.server.Client()
	sink.subscribeOn(t, r.store, alice.ID, "alice")
	sink.subscribeOn(t, r.store, carol.ID, "carol")
	web.PushEvent(jobRequestWith("jo", "coder-1", map[string]string{"run.sh": "#!/bin/sh\necho SECRET-OUT\n"}, "explain the job"))
	sink.waitCount(t, "alice", 1)
	got := sink.last(t, "alice")
	if got.err != nil {
		t.Fatalf("decrypting the job push: %v", got.err)
	}
	if strings.Contains(string(got.payload), "SECRET-OUT") || strings.Contains(string(got.payload), "explain the job") {
		t.Errorf("a job push carried job details: %s", got.payload)
	}

	output := "SECRET-OUT\n"
	sum := sha256.Sum256([]byte(output))
	done := jobEvent("job.done", "jo", "coder-1", "egzo", hublink.JobDone, "")
	done.Job.Description, done.Job.Output, done.Job.Stdout, done.Job.OutputHash = "explain the job", output, output, hex.EncodeToString(sum[:])
	web.PushEvent(done)
	eventually(t, "the output", func() bool {
		j, _ := r.store.JobByID(ctx, id, "jo")
		return j.State == hublink.JobDone && j.Output == output
	})

	for _, user := range []store.User{alice, bob} {
		if detail, err := r.hub.Job(ctx, user, id, "jo"); err != nil || detail.Output != output || detail.Stdout != output {
			t.Errorf("an approver cannot see the output: %+v (%v)", detail, err)
		}
	}
	if _, err := r.hub.Job(ctx, carol, id, "jo"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user reading the job = %v", err)
	}
	if _, err := r.hub.Jobs(ctx, carol, id); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user listing the jobs = %v", err)
	}
	// Neither the admin's job list/inbox, nor any user inbox, carries the output.
	for _, user := range []store.User{alice, carol} {
		jobsList, _ := r.hub.Jobs(ctx, alice, id)
		data, _ := json.Marshal(jobsList)
		if strings.Contains(string(data), "SECRET-OUT") {
			t.Errorf("the jobs list carried the output: %s", data)
		}
		inbox, _ := r.hub.Inbox(ctx, user, false)
		data, _ = json.Marshal(inbox)
		if strings.Contains(string(data), "SECRET-OUT") {
			t.Errorf("inbox of %s carried the output: %s", user.Username, data)
		}
	}
	if sink.count("carol") != 0 {
		t.Errorf("a user without approval right was pushed %d times", sink.count("carol"))
	}
}

func TestJobEventsFromALinkWithoutJobsAreIgnored(t *testing.T) {
	r := newRig(t)
	f := fake.New("web", "laptop", "coder")
	f.SetFeatures(without(hublink.Features, hublink.FeatureJobs))
	web := r.adopt(f)
	id := r.id("web")
	web.SetAgent(agent("coder-1", "operator"))
	request := jobRequestWith("old-1", "coder-1", map[string]string{"run.sh": "#!/bin/sh\ntrue\n"}, "a request from jobs v1")
	if err := r.hub.handleEvent(ctx, id, request); err != nil {
		t.Fatal(err)
	}
	if job, err := r.store.JobByID(ctx, id, "old-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a job event from a link without jobs was kept: %+v (%v)", job, err)
	}
}
