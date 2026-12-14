package store

import (
	"errors"
	"testing"
	"time"
)

func TestJobsKeepWhatEventsCarryAndLetOnlyAPendingJobBeDecided(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	now := time.Now().UTC().Truncate(time.Millisecond)
	created := now.Add(-time.Minute)
	if err := s.SaveJob(ctx, Job{ID: "j1", Project: web, Agent: "coder-1", Template: "deploy", Image: "alpine:3",
		Command: []string{"./run.sh"}, Files: []string{"run.sh"}, State: "pending", Created: created, Updated: created}); err != nil {
		t.Fatal(err)
	}
	// A later event with only a few fields keeps the rest.
	if err := s.SaveJob(ctx, Job{ID: "j1", Project: web, Request: "hash", Digest: "sha256:abc", State: "pending", Updated: now}); err != nil {
		t.Fatal(err)
	}
	job, err := s.JobByID(ctx, web, "j1")
	if err != nil || job.Template != "deploy" || job.Request != "hash" || len(job.Command) != 1 || len(job.Files) != 1 || !job.Created.Equal(created) {
		t.Fatalf("job = %+v %v", job, err)
	}
	if pending, _ := s.PendingJobsOf(ctx, web); len(pending) != 1 || pending[0].ID != "j1" {
		t.Errorf("pending = %+v", pending)
	}
	if changed, err := s.DecideJob(ctx, web, "j1", "denied", "user:u1", "no", now); err != nil || !changed {
		t.Fatalf("decide = %v %v", changed, err)
	}
	job, _ = s.JobByID(ctx, web, "j1")
	if job.State != "denied" || job.Actor != "user:u1" || job.Reason != "no" || job.DecidedAt.IsZero() || job.Request != "hash" {
		t.Errorf("decided = %+v", job)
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
