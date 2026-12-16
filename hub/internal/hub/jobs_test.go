// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func jobEvent(kind, id, agent, actor, state, reason string) links.Event {
	return links.Event{Type: kind, ID: id, Agent: agent, Actor: actor, Time: time.Now(), Job: &hublink.JobEvent{
		Template: "prod-deploy", Image: "docker.io/library/alpine:3", Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Reference: "docker.io/library/alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Request:   "the-request-hash", Egress: "prod", Timeout: "10m", Runtime: "kata",
		Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}, Command: []string{"./deploy.sh", "--now"},
		Files: []string{"deploy.sh", "notes/plan.txt"}, Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"}, State: state, Reason: reason,
	}}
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
	web.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:coder-1", hublink.JobPending, ""))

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
	if it.Kind != "job" || it.ID != "j1" || it.Project != id || it.ProjectName != "web" || it.Agent != "coder-1" || it.Job == nil {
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
	web.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:coder-1", hublink.JobPending, ""))
	eventually(t, "the request", func() bool {
		j, _ := r.store.JobByID(ctx, id, "j1")
		return j.State == hublink.JobPending && j.Request != ""
	})

	if err := r.hub.ApproveJob(ctx, bob, id, "j1", "the-request-hash"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a user approving: %v", err)
	}
	if err := r.hub.ApproveJob(ctx, carol, id, "j1", "the-request-hash"); !errors.Is(err, ErrForbidden) {
		t.Errorf("an operator without a role approving: %v", err)
	}
	var conflict ConflictError
	if err := r.hub.ApproveJob(ctx, alice, id, "j1", "another-hash"); !errors.As(err, &conflict) || !strings.Contains(err.Error(), "hash") {
		t.Errorf("a wrong hash: %v", err)
	}
	if err := r.hub.ApproveJob(ctx, alice, id, "j1", "the-request-hash"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if calls := web.Calls(); !contains(calls, "approve_job j1 the-request-hash user:"+alice.ID) {
		t.Errorf("the link heard %q", calls)
	}
	job, _ := r.store.JobByID(ctx, id, "j1")
	if job.State != hublink.JobApproved || job.Actor != "user:"+alice.ID || job.DecidedAt.IsZero() || job.Request != "the-request-hash" {
		t.Errorf("the recorded decision = %+v", job)
	}
	entries, _ := r.store.AuditOf(ctx, id, 20)
	if len(entries) == 0 || entries[0].Action != "job.approve" || entries[0].Actor != "user:"+alice.ID || !entries[0].Allowed || !strings.Contains(entries[0].Detail, "the-request-hash") {
		t.Errorf("audit = %+v", entries[:1])
	}
	// A decided job cannot be approved again.
	if err := r.hub.ApproveJob(ctx, alice, id, "j1", "the-request-hash"); !errors.As(err, &conflict) {
		t.Errorf("a second approval: %v", err)
	}

	// Deny with a reason, bound to the same hash; the reason is kept and audited.
	web.PushEvent(jobEvent("job.request", "j2", "coder-1", "agent:coder-1", hublink.JobPending, ""))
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
	if job.State != hublink.JobDenied || job.Reason != "it deploys on a Sunday" || job.Actor != "user:"+alice.ID || job.DecidedAt.IsZero() {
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
	if err := r.hub.KillJob(ctx, alice, id, "j1", "the-request-hash"); !errors.As(err, &conflict) {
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
	job := jobEvent("job.request", "j1", "coder-1", "agent:coder-1", hublink.JobPending, "")
	web.SetJob("coder-1", "j1", *job.Job)
	web.SetJobBundle("j1", "the-request-hash", map[string]string{"deploy.sh": "#!/bin/sh\necho hi\n", "notes/plan.txt": "plan\n"})
	web.PushEvent(job)
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "j1"); return j.State == hublink.JobPending })
	// An older request of the same agent shows under recent job requests.
	web.PushEvent(jobEvent("job.request", "j0", "coder-1", "agent:coder-1", hublink.JobPending, ""))

	detail, err := r.hub.Job(ctx, alice, id, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Bundle["deploy.sh"] != "#!/bin/sh\necho hi\n" || detail.Bundle["notes/plan.txt"] != "plan\n" || detail.BundleError != "" {
		t.Errorf("bundle = %+v %q", detail.Bundle, detail.BundleError)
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
	if len(detail.RecentJobs) < 2 || detail.RecentJobs[0].Agent != "coder-1" || !detail.CanDecide {
		t.Errorf("recent jobs = %+v", detail.RecentJobs)
	}
	if calls := web.Calls(); !contains(calls, "job_bundle j1 the-request-hash") {
		t.Errorf("the link heard %q", calls)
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
	web.SetJobBundle("jt", "the-request-hash", map[string]string{"deploy.sh": "#!/bin/sh\n"})
	web.PushEvent(jobEvent("job.request", "jt", "coder-1", "agent:coder-1", hublink.JobPending, ""))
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
	web.PushEvent(jobEvent("job.request", "jk", "coder-1", "agent:coder-1", hublink.JobPending, ""))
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

func TestTheApprovalViewRefusesABundleForAnotherRequest(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	alice := r.login("alice")
	r.store.SetRole(ctx, id, alice.ID, rbac.Admin)
	web.SetAgent(agent("coder-1", "operator"))
	job := jobEvent("job.request", "j1", "coder-1", "agent:coder-1", hublink.JobPending, "")
	web.SetJob("coder-1", "j1", *job.Job)
	web.SetJobBundle("j1", "the-request-hash", map[string]string{"deploy.sh": "#!/bin/sh\necho hi\n"})
	web.PushEvent(job)
	eventually(t, "the request", func() bool { j, _ := r.store.JobByID(ctx, id, "j1"); return j.State == hublink.JobPending })

	web.SetJobBundleReply("another-job", "")
	detail, err := r.hub.Job(ctx, alice, id, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Bundle != nil || !strings.Contains(detail.BundleError, "another-job") {
		t.Errorf("a bundle for another job was shown: %v, error %q", detail.Bundle, detail.BundleError)
	}
	web.SetJobBundleReply("", "another-request")
	detail, err = r.hub.Job(ctx, alice, id, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Bundle != nil || !strings.Contains(detail.BundleError, "another-request") {
		t.Errorf("a bundle for another request was shown: %v, error %q", detail.Bundle, detail.BundleError)
	}
}

func TestAJobRequestSurvivesTheHubAndKeepsTheApproval(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	id := r.id("web")
	_ = web
	first := hublink.JobEvent{Template: "deploy", State: hublink.JobPending, Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}}
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "job.request", ID: "j1", Agent: "coder-1", Actor: "agent:coder-1", Time: time.Now(),
		Job: &first}); err != nil {
		t.Fatal(err)
	}
	approved := first
	approved.State = hublink.JobApproved
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "job.approved", ID: "j1", Agent: "coder-1", Actor: "user:u1", Time: time.Now(),
		Job: &approved}); err != nil {
		t.Fatal(err)
	}
	running := first
	running.State = hublink.JobRunning
	if err := r.hub.handleEvent(ctx, id, links.Event{Type: "job.running", ID: "j1", Agent: "coder-1", Actor: "egzo", Time: time.Now(),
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
