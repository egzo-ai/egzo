// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

const (
	jobTestID      = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	jobTestRequest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func sidecarAnswer(status int, message string) error {
	return &stack.SidecarError{Sidecar: "control sidecar", Status: status, Message: message}
}

// fakeSidecars plays control and proxy for ApproveJob's requests, recording each call.
type fakeSidecars struct {
	mu             sync.Mutex
	control, proxy func(method, path string, body []byte) ([]byte, error)
	calls          []string
}

func (f *fakeSidecars) note(who, method, path string) {
	f.mu.Lock()
	f.calls = append(f.calls, who+" "+method+" "+path)
	f.mu.Unlock()
}

func (f *fakeSidecars) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, got := range f.calls {
		if got == call {
			n++
		}
	}
	return n
}

func (f *fakeSidecars) engine() *Engine {
	return &Engine{
		controlCall: func(_ context.Context, _, method, path string, body []byte) ([]byte, error) {
			f.note("control", method, path)
			return f.control(method, path, body)
		},
		proxyCall: func(_ context.Context, _, method, path string, body []byte) ([]byte, error) {
			f.note("proxy", method, path)
			return f.proxy(method, path, body)
		},
	}
}

func jobMintJSON() []byte {
	data, _ := json.Marshal(hublink.JobMint{Job: jobTestID, Template: "prod-deploy", Request: jobTestRequest,
		Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"}})
	return data
}

func approvePath() string { return "/v1/jobs/" + url.PathEscape(jobTestID) }

func TestApproveJobRetriesALostCommitAndNeverRevokesWhatStood(t *testing.T) {
	f := &fakeSidecars{}
	commits := 0
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == approvePath()+"/approve":
			return jobMintJSON(), nil
		case method == "POST" && path == approvePath()+"/approved":
			commits++
			if commits == 1 {
				return nil, errors.New("control sidecar: the answer was lost")
			}
			return nil, nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		if method == "POST" && path == "/jobs" {
			return []byte(`{"id":"` + jobTestID + `","token":"t"}`), nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	if err := f.engine().ApproveJob(context.Background(), "web", jobTestID, jobTestRequest, "user:7"); err != nil {
		t.Fatal(err)
	}
	if commits != 2 {
		t.Errorf("commit attempts = %d, want 2", commits)
	}
	if n := f.count("proxy POST /jobs"); n != 1 {
		t.Errorf("proxy mints = %d, want 1", n)
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 0 {
		t.Errorf("DELETE calls = %d, want 0", n)
	}
	if n := f.count("control POST " + approvePath() + "/failed"); n != 0 {
		t.Errorf("/failed calls = %d, want 0", n)
	}
}

func TestApproveJobNeitherRevokesNorDeniesWhenControlNeverAnswersTheCommit(t *testing.T) {
	f := &fakeSidecars{}
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == approvePath()+"/approve":
			return jobMintJSON(), nil
		case method == "POST" && path == approvePath()+"/approved":
			return nil, errors.New("control sidecar: connection reset")
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		if method == "POST" && path == "/jobs" {
			return []byte(`{"id":"` + jobTestID + `"}`), nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := f.engine().ApproveJob(ctx, "web", jobTestID, jobTestRequest, "user:7"); err == nil {
		t.Fatal("a commit that never got an answer returned nil")
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 0 {
		t.Errorf("DELETE calls = %d, want 0: a lost answer must not revoke a decision that may have stood", n)
	}
	if n := f.count("control POST " + approvePath() + "/failed"); n != 0 {
		t.Errorf("/failed calls = %d, want 0", n)
	}
}

func TestApproveJobRevokesOnADefiniteRefusalOfTheCommit(t *testing.T) {
	f := &fakeSidecars{}
	var failedReason string
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == approvePath()+"/approve":
			return jobMintJSON(), nil
		case method == "POST" && path == approvePath()+"/approved":
			return nil, sidecarAnswer(409, "job was denied: nothing to commit")
		case method == "GET" && path == approvePath()+"/state":
			return []byte(`{"state":"approving","actor":"user:7"}`), nil
		case method == "POST" && path == approvePath()+"/failed":
			var got struct{ Reason string }
			_ = json.Unmarshal(body, &got)
			failedReason = got.Reason
			return nil, nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == "/jobs":
			return []byte(`{"id":"` + jobTestID + `"}`), nil
		case method == "DELETE" && path == "/jobs/"+url.PathEscape(jobTestID):
			return nil, nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	if err := f.engine().ApproveJob(context.Background(), "web", jobTestID, jobTestRequest, "user:7"); err == nil {
		t.Fatal("a definite commit refusal returned nil")
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 1 {
		t.Errorf("DELETE calls = %d, want 1", n)
	}
	if !strings.Contains(failedReason, "could not be recorded") {
		t.Errorf("the denial reason = %q", failedReason)
	}
}

func TestApproveJobDoesNotRevokeOnceTheJobIsPastApproving(t *testing.T) {
	f := &fakeSidecars{}
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == approvePath()+"/approve":
			return jobMintJSON(), nil
		case method == "POST" && path == approvePath()+"/approved":
			return nil, sidecarAnswer(409, "job is running")
		case method == "GET" && path == approvePath()+"/state":
			return []byte(`{"state":"running","actor":"user:7"}`), nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		if method == "POST" && path == "/jobs" {
			return []byte(`{"id":"` + jobTestID + `"}`), nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	if err := f.engine().ApproveJob(context.Background(), "web", jobTestID, jobTestRequest, "user:7"); err != nil {
		t.Fatalf("a job already past approving was not accepted as committed: %v", err)
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 0 {
		t.Errorf("DELETE calls = %d, want 0", n)
	}
	if n := f.count("control POST " + approvePath() + "/failed"); n != 0 {
		t.Errorf("/failed calls = %d, want 0", n)
	}
}

func TestASameActorRetryWhileApprovingReDrivesMintAndCommit(t *testing.T) {
	f := &fakeSidecars{}
	var mu sync.Mutex
	commitOpen := false
	commits := 0
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == approvePath()+"/approve":
			return jobMintJSON(), nil
		case method == "POST" && path == approvePath()+"/approved":
			mu.Lock()
			defer mu.Unlock()
			commits++
			if !commitOpen {
				return nil, errors.New("control sidecar: connection reset")
			}
			return nil, nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		if method == "POST" && path == "/jobs" {
			return []byte(`{"id":"` + jobTestID + `","token":"same"}`), nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	// The first attempt's commit answer never arrives: the record stays approving and the mint stays in place.
	first, cancel := context.WithTimeout(context.Background(), 130*time.Millisecond)
	defer cancel()
	if err := f.engine().ApproveJob(first, "web", jobTestID, jobTestRequest, "user:7"); err == nil {
		t.Fatal("first attempt should not have finished its commit")
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 0 {
		t.Fatalf("first attempt revoked: %d", n)
	}
	// The same person retries approve_job: control hands back the same mint, the proxy returns the same token, and the
	// commit finally stands.
	mu.Lock()
	commitOpen = true
	mu.Unlock()
	if err := f.engine().ApproveJob(context.Background(), "web", jobTestID, jobTestRequest, "user:7"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := f.count("control POST " + approvePath() + "/approve"); n != 2 {
		t.Errorf("/approve calls = %d, want 2", n)
	}
	if n := f.count("proxy POST /jobs"); n != 2 {
		t.Errorf("proxy mints = %d, want 2 (idempotent re-mint)", n)
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 0 {
		t.Errorf("DELETE calls = %d, want 0", n)
	}
}

func TestRecoverApprovingJobsReDrivesOrDeniesEachStuckRecord(t *testing.T) {
	second := "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	f := &fakeSidecars{}
	var denied map[string]string
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "GET" && path == "/v1/jobs/approving":
			data, _ := json.Marshal([]hublink.ApprovingJob{
				{Job: jobTestID, Request: jobTestRequest, Actor: "user:7"},
				{Job: second, Request: strings.Repeat("b", 64), Actor: "user:8"},
			})
			return data, nil
		case method == "POST" && path == "/v1/jobs/"+jobTestID+"/approve":
			return jobMintJSON(), nil
		case method == "POST" && path == "/v1/jobs/"+jobTestID+"/approved":
			return nil, nil
		case method == "POST" && path == "/v1/jobs/"+second+"/approve":
			data, _ := json.Marshal(hublink.JobMint{Job: second, Template: "prod-deploy", Request: strings.Repeat("b", 64)})
			return data, nil
		case method == "POST" && path == "/v1/jobs/"+second+"/failed":
			var got struct{ Reason string }
			_ = json.Unmarshal(body, &got)
			if denied == nil {
				denied = map[string]string{}
			}
			if denied[second] == "" {
				denied[second] = got.Reason // a retried /failed leaves the first reason, as control does
			}
			return nil, nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "POST" && path == "/jobs":
			var mint struct{ Job string }
			_ = json.Unmarshal(body, &mint)
			if mint.Job == second {
				return nil, sidecarAnswer(409, "job was already approved for another request: its credential was revoked or expired")
			}
			return []byte(`{"id":"` + jobTestID + `"}`), nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	err := f.engine().RecoverApprovingJobs(context.Background(), "web")
	if err == nil || !strings.Contains(err.Error(), "recover approving job "+second) {
		t.Fatalf("recover error = %v", err)
	}
	if n := f.count("control POST /v1/jobs/" + jobTestID + "/approved"); n != 1 {
		t.Errorf("recovered job's commits = %d, want 1", n)
	}
	if !strings.Contains(denied[second], "proxy refused to mint") {
		t.Errorf("the unrecoverable record was not denied with a reason: %v", denied)
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 0 {
		t.Errorf("DELETE calls = %d, want 0", n)
	}
}

func jobRunFixture(request string) hublink.JobRun {
	return hublink.JobRun{
		ID: jobTestID, AgentID: "01JAB3C4D5E6F7G8H9JKMNPQRS", AgentName: "coder",
		Files: map[string]string{"run.sh": "#!/bin/sh\ntrue\n"},
		JobEvent: hublink.JobEvent{
			Template: "prod-deploy", Image: "alpine:3", Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Reference: "docker.io/library/alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Request:   request, Egress: "prod", Timeout: "10m",
			Resources: config.Resources{CPUs: 1, Memory: "512m", Pids: 64}, Runtime: "runc",
			Command: []string{"./run.sh"}, Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"},
			Description: "deploy the release", State: hublink.JobApproved,
		},
	}
}

func jobRunHashForTest(run hublink.JobRun) string {
	return hublink.JobHash(hublink.JobHashInput{Template: run.Template, Image: run.Reference, Egress: run.Egress,
		Timeout: run.Timeout, Resources: run.Resources, Runtime: run.Runtime, Command: run.Command, Files: run.Files,
		Secrets: run.Secrets, Services: run.Services, Description: run.Description})
}

// startJobRig fakes control and proxy for one job start, and records what the link would run and report.
func startJobRig(t *testing.T, run hublink.JobRun, approved string) (*fakeSidecars, *Link, *hublink.JobEnd, *int, *stack.JobRun) {
	t.Helper()
	f := &fakeSidecars{}
	ended := &hublink.JobEnd{}
	started := 0
	var ran stack.JobRun
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "GET" && path == "/v1/jobs/"+url.PathEscape(jobTestID):
			data, _ := json.Marshal(run)
			return data, nil
		case method == "POST" && path == "/v1/jobs/"+url.PathEscape(jobTestID)+"/running":
			return nil, nil
		case method == "POST" && path == "/v1/jobs/"+url.PathEscape(jobTestID)+"/done":
			if err := json.Unmarshal(body, ended); err != nil {
				t.Fatalf("the end control got: %v", err)
			}
			return nil, nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "GET" && path == "/jobs":
			return []byte(`["` + jobTestID + `"]`), nil
		case method == "GET" && path == "/jobs/"+url.PathEscape(jobTestID):
			data, _ := json.Marshal(map[string]any{"id": jobTestID, "request": approved, "token": "tok", "template": "prod-deploy"})
			return data, nil
		case method == "GET" && path == "/jobs/"+url.PathEscape(jobTestID)+"/stand-ins":
			return []byte(`{}`), nil
		case method == "DELETE" && path == "/jobs/"+url.PathEscape(jobTestID):
			return nil, nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	engine := f.engine()
	engine.jobPublishedCall = func(context.Context, string) (stack.Published, error) {
		return stack.Published{User: "1000:1000", Dir: "/proj", JobProfiles: map[string]*config.ResolvedProfile{
			"prod": {SSH: map[string]*config.ResolvedSSH{"prod": {Host: "prod.example.com", Port: 22, User: "deploy"}}},
		}}, nil
	}
	engine.runJobCall = func(_ context.Context, got stack.JobRun, _ io.Writer) (stack.JobOutcome, error) {
		started++
		ran = got
		return stack.JobOutcome{Exit: 0, Stdout: "ok", Output: "ok", OutputHash: strings.Repeat("c", 64)}, nil
	}
	l := New(Options{Project: "web", Hub: "https://hub", Dir: t.TempDir(), Engine: engine})
	return f, l, ended, &started, &ran
}

func TestTheLinkStartsARunThatMatchesTheApprovedHash(t *testing.T) {
	run := jobRunFixture("")
	approved := jobRunHashForTest(run)
	run.Request = approved
	f, l, ended, started, ran := startJobRig(t, run, approved)
	l.startJob(context.Background(), "web", jobTestID)
	if *started != 1 {
		t.Fatalf("the matching run started %d times, want 1 (end %+v)", *started, ended)
	}
	if ran.Request != approved || !strings.HasSuffix(ran.Image, run.Digest) {
		t.Errorf("ran %+v, want the approved request and image", ran)
	}
	if len(ran.SSH) != 1 || ran.SSH[0] != "prod" {
		t.Errorf("ran with ssh servers %v, want the profile's prod", ran.SSH)
	}
	if ended.State != hublink.JobDone || ended.Exit != 0 || ended.Error != "" || ended.Hash != strings.Repeat("c", 64) ||
		ended.Stdout != "ok" || ended.Output != "ok" {
		t.Errorf("ended %+v", ended)
	}
	if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 1 {
		t.Errorf("proxy revokes = %d, want 1", n)
	}
}

func TestTheLinkRefusesARunThatDoesNotMatchTheApprovedHash(t *testing.T) {
	cases := map[string]func(*hublink.JobRun){
		"a swapped file": func(run *hublink.JobRun) { run.Files = map[string]string{"run.sh": "#!/bin/sh\nrm -rf /\n"} },
		"a changed command": func(run *hublink.JobRun) {
			run.Command = []string{"./run.sh", "--force"}
		},
		"an extra secret": func(run *hublink.JobRun) {
			run.Secrets = []string{"env/DEPLOY_KEY", "env/OTHER_SECRET"}
		},
		"a changed description": func(run *hublink.JobRun) { run.Description = "deploy something else" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			base := jobRunFixture("")
			approved := jobRunHashForTest(base)
			run := jobRunFixture(approved)
			change(&run)
			// Control also returns a matching-looking Request field next to the changed fields: the link must not believe it.
			run.Request = strings.Repeat("b", 64)
			f, l, ended, started, _ := startJobRig(t, run, approved)
			l.startJob(context.Background(), "web", jobTestID)
			if *started != 0 {
				t.Fatalf("a mismatched run started a container %d times", *started)
			}
			if ended.State != hublink.JobDone || ended.Exit != -1 || !strings.Contains(ended.Error, "does not match the approved hash") {
				t.Errorf("ended %+v, want done exit -1 with the hash mismatch reason", ended)
			}
			if n := f.count("proxy DELETE /jobs/" + url.PathEscape(jobTestID)); n != 1 {
				t.Errorf("proxy revokes = %d, want 1", n)
			}
		})
	}
}

func TestARestartedLinkRevokesAndRemovesAJobThatWasRunning(t *testing.T) {
	f := &fakeSidecars{}
	var ended hublink.JobEnd
	f.control = func(method, path string, body []byte) ([]byte, error) {
		switch {
		case method == "GET" && path == "/v1/jobs/running":
			data, _ := json.Marshal([]string{jobTestID})
			return data, nil
		case method == "POST" && path == "/v1/jobs/"+jobTestID+"/done":
			if err := json.Unmarshal(body, &ended); err != nil {
				t.Fatalf("the end control got: %v", err)
			}
			return nil, nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		if method == "DELETE" && path == "/jobs/"+jobTestID {
			return nil, nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	engine := f.engine()
	cleaned := 0
	engine.cleanupJobCall = func(_ context.Context, project, job string) error {
		if project != "web" || job != jobTestID {
			t.Errorf("cleanup asked for %s %s", project, job)
		}
		cleaned++
		return nil
	}
	l := New(Options{Project: "web", Hub: "https://hub", Dir: t.TempDir(), Engine: engine})
	l.recoverRunningJobs(context.Background())
	if cleaned != 1 {
		t.Errorf("container cleanups = %d, want 1", cleaned)
	}
	if n := f.count("proxy DELETE /jobs/" + jobTestID); n != 1 {
		t.Errorf("proxy revokes = %d, want 1", n)
	}
	if ended.State != "killed" || ended.Exit != -1 || ended.Reason != "link restarted" || ended.KilledBy != "egzo" {
		t.Errorf("the job ended as %+v, want killed by egzo for link restarted", ended)
	}
}

func TestARestartedLinkDoesNotEndAJobWhoseContainerItCouldNotRemove(t *testing.T) {
	f := &fakeSidecars{}
	f.control = func(method, path string, body []byte) ([]byte, error) {
		if method == "GET" && path == "/v1/jobs/running" {
			return []byte(`["` + jobTestID + `"]`), nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		if method == "DELETE" && path == "/jobs/"+jobTestID {
			return nil, nil
		}
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	engine := f.engine()
	engine.cleanupJobCall = func(context.Context, string, string) error {
		return errors.New("the engine is unreachable")
	}
	l := New(Options{Project: "web", Hub: "https://hub", Dir: t.TempDir(), Engine: engine})
	l.recoverRunningJobs(context.Background())
	if n := f.count("proxy DELETE /jobs/" + jobTestID); n != 1 {
		t.Errorf("the credential of a job that could not be removed was not revoked: %d", n)
	}
	if n := f.count("control POST /v1/jobs/" + jobTestID + "/done"); n != 0 {
		t.Errorf("a job whose container is still there was marked ended: %d", n)
	}
}

func TestRecoveryLeavesAJobThisLinkIsRunningAlone(t *testing.T) {
	f := &fakeSidecars{}
	f.control = func(method, path string, body []byte) ([]byte, error) {
		if method == "GET" && path == "/v1/jobs/running" {
			return []byte(`["` + jobTestID + `"]`), nil
		}
		return nil, errors.New("unexpected control " + method + " " + path)
	}
	f.proxy = func(method, path string, body []byte) ([]byte, error) {
		return nil, errors.New("unexpected proxy " + method + " " + path)
	}
	engine := f.engine()
	engine.cleanupJobCall = func(context.Context, string, string) error {
		t.Error("recovery removed a job this link is still running")
		return nil
	}
	l := New(Options{Project: "web", Hub: "https://hub", Dir: t.TempDir(), Engine: engine})
	l.jobsMu.Lock()
	l.jobs[jobTestID] = &runningJob{cancel: func() {}}
	l.jobsMu.Unlock()
	l.recoverRunningJobs(context.Background())
}
