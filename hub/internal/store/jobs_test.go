package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func TestJobsKeepWhatEventsCarryAndLetOnlyAPendingJobBeDecided(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	now := time.Now().UTC().Truncate(time.Millisecond)
	created := now.Add(-time.Minute)
	base := Job{ID: "j1", Project: web, Agent: "coder-1", Template: "deploy", Image: "alpine:3",
		Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64},
		Command:   []string{"./run.sh"}, Files: []string{"run.sh"}, Bundle: map[string]string{"run.sh": "#!/bin/sh\ntrue\n"},
		Description: "deploy the release", State: "pending", Created: created, Updated: created}
	if err := s.SaveJob(ctx, base); err != nil {
		t.Fatal(err)
	}
	// A later event carries the full request too, with the digest and hash it resolved to.
	next := base
	next.Request, next.Digest, next.Updated = "hash", "sha256:abc", now
	if err := s.SaveJob(ctx, next); err != nil {
		t.Fatal(err)
	}
	job, err := s.JobByID(ctx, web, "j1")
	if err != nil || job.Template != "deploy" || job.Request != "hash" || job.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) ||
		len(job.Command) != 1 || len(job.Files) != 1 || !job.Created.Equal(created) || job.Bundle["run.sh"] != "#!/bin/sh\ntrue\n" ||
		job.Description != "deploy the release" {
		t.Fatalf("job = %+v %v", job, err)
	}
	if pending, _ := s.PendingJobsOf(ctx, web); len(pending) != 1 || pending[0].ID != "j1" {
		t.Errorf("pending = %+v", pending)
	}
	if changed, err := s.DecideJob(ctx, web, "j1", "denied", "user:u1", "no", now); err != nil || !changed {
		t.Fatalf("decide = %v %v", changed, err)
	}
	job, _ = s.JobByID(ctx, web, "j1")
	if job.State != "denied" || job.Actor != "user:u1" || job.DeniedReason != "no" || job.DecidedAt.IsZero() || job.Request != "hash" {
		t.Errorf("decided = %+v", job)
	}
	// A kill records who asked and when in its own fields; it never overwrites the approval's actor or time.
	base2 := Job{ID: "j2", Project: web, Agent: "coder-2", Template: "deploy", State: "pending", Created: now, Updated: now}
	if err := s.SaveJob(ctx, base2); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.DecideJob(ctx, web, "j2", "approved", "user:approver", "", now); err != nil || !changed {
		t.Fatalf("approve = %v %v", changed, err)
	}
	approved, _ := s.JobByID(ctx, web, "j2")
	running := base2
	running.State, running.Updated = "running", now
	if err := s.SaveJob(ctx, running); err != nil {
		t.Fatal(err)
	}
	killedAt := now.Add(5 * time.Second)
	if err := s.RecordJobKill(ctx, web, "j2", "user:killer", killedAt); err != nil {
		t.Fatal(err)
	}
	job, _ = s.JobByID(ctx, web, "j2")
	if job.Actor != "user:approver" || !job.DecidedAt.Equal(approved.DecidedAt) || job.DecidedAt.Equal(killedAt) {
		t.Errorf("the kill overwrote the approval: %+v", job)
	}
	if job.KilledBy != "user:killer" || !job.KilledAt.Equal(killedAt) {
		t.Errorf("the kill = %q %v, want user:killer %v", job.KilledBy, job.KilledAt, killedAt)
	}
	// A killed event with the full request keeps the approval and stores the timeout in its own fields; output travels with it.
	killed := running
	killed.State, killed.Reason, killed.KilledBy, killed.KilledAt, killed.Updated = "killed", "timeout", "timeout", killedAt, killedAt
	killed.Output, killed.Stdout, killed.OutputHash, killed.OutputClipped = "cut", "cut", "hash", true
	if err := s.SaveJob(ctx, killed); err != nil {
		t.Fatal(err)
	}
	job, _ = s.JobByID(ctx, web, "j2")
	if job.Actor != "user:approver" || !job.DecidedAt.Equal(approved.DecidedAt) || job.KilledBy != "timeout" || !job.KilledAt.Equal(killedAt) ||
		job.Output != "cut" || job.Stdout != "cut" || job.OutputHash != "hash" || !job.OutputClipped {
		t.Errorf("the timeout kill = %+v", job)
	}
	// A later snapshot that does not repeat the bundle keeps what was stored.
	if err := s.SaveJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	again, _ := s.JobByID(ctx, web, "j1")
	if again.Bundle["run.sh"] != "#!/bin/sh\ntrue\n" || again.Description != "deploy the release" {
		t.Errorf("a later snapshot lost the request's audit record: %+v", again)
	}
	// A decision never moves a job out of a later state.
	if changed, _ := s.DecideJob(ctx, web, "j1", "approved", "user:u2", "", now.Add(time.Second)); changed {
		t.Error("a decided job changed")
	}
	if _, err := s.JobByID(ctx, web, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing job = %v", err)
	}
	if list, _ := s.JobsOfAgent(ctx, web, "coder-1", 5); len(list) != 1 || list[0].ID != "j1" {
		t.Errorf("agent jobs = %+v", list)
	}
	// Forgetting the project drops its jobs.
	if err := s.ForgetProject(ctx, web, "approved"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JobByID(ctx, web, "j1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a forgotten project kept its job: %v", err)
	}
}

func TestAReplayedSnapshotCannotMoveAJobBackwards(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	now := time.Now().UTC().Truncate(time.Millisecond)
	base := Job{ID: "j1", Project: web, Agent: "coder-1", Template: "deploy", Image: "alpine:3",
		Resources: config.Resources{Pids: 64}, Command: []string{"./run.sh"}, Files: []string{"run.sh"},
		State: "pending", Created: now, Updated: now}
	if err := s.SaveJob(ctx, base); err != nil {
		t.Fatal(err)
	}
	running := base
	running.State, running.Updated = "running", now.Add(time.Minute)
	if err := s.SaveJob(ctx, running); err != nil {
		t.Fatal(err)
	}
	// An older approved snapshot arrives late: it must not regress the state or replace newer fields.
	approved := base
	approved.State, approved.Updated, approved.Template = "approved", now.Add(-time.Minute), "stale"
	if err := s.SaveJob(ctx, approved); err != nil {
		t.Fatal(err)
	}
	job, err := s.JobByID(ctx, web, "j1")
	if err != nil || job.State != "running" || job.Template != "deploy" || !job.Updated.Equal(now.Add(time.Minute)) {
		t.Errorf("after the late approval = %+v %v", job, err)
	}
	// A snapshot of the same state with a newer time still updates it.
	second := base
	second.ID = "j2"
	if err := s.SaveJob(ctx, second); err != nil {
		t.Fatal(err)
	}
	prepared := second
	prepared.Request, prepared.Digest, prepared.Updated = "hash", "sha256:abc", now.Add(2*time.Minute)
	if err := s.SaveJob(ctx, prepared); err != nil {
		t.Fatal(err)
	}
	job, _ = s.JobByID(ctx, web, "j2")
	if job.State != "pending" || job.Request != "hash" || job.Digest != "sha256:abc" {
		t.Fatalf("preparing a pending job = %+v", job)
	}
}

// The hub keeps everything a job's container gets, as the person approved it: every field of hublink.JobContainer survives the
// store. A field added to it fails here until the store keeps it.
func TestAJobKeepsEveryFieldOfWhatItsContainerGets(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	var container hublink.JobContainer
	v := reflect.ValueOf(&container).Elem()
	for i := 0; i < v.NumField(); i++ {
		switch field := v.Field(i); field.Kind() {
		case reflect.String:
			field.SetString(v.Type().Field(i).Name + "-value")
		case reflect.Struct: // the limits
			field.Set(reflect.ValueOf(config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}))
		default:
			t.Fatalf("%s is a %s: teach this test to fill it", v.Type().Field(i).Name, field.Kind())
		}
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.SaveJob(ctx, Job{ID: "j1", Project: web, Agent: "coder-1", Template: "deploy", JobContainer: container, State: "pending",
		Created: at, Updated: at}); err != nil {
		t.Fatal(err)
	}
	job, err := s.JobByID(ctx, web, "j1")
	if err != nil || job.JobContainer != container {
		t.Errorf("stored %+v (%v), want %+v", job.JobContainer, err, container)
	}
}
