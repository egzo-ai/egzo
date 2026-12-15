// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// unresolvedJobs is what the jobs stream sends the link: each pending request whose image is not resolved yet.
func (s *server) unresolvedJobs() []hublink.JobImage {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []hublink.JobImage{}
	for i := len(s.jobs.order) - 1; i >= 0; i-- {
		record := s.jobs.records[s.jobs.order[i]]
		if record != nil && record.State == hublink.JobPending && record.Digest == "" {
			out = append(out, hublink.JobImage{Job: record.ID, Image: record.Image})
		}
	}
	return out
}

// streamUnresolvedJobs is the link following the jobs to resolve, a JSON line each. Like the operations, the newest follower is
// the current one, and a follower that opens again is sent every request still unresolved.
func (s *server) streamUnresolvedJobs(w http.ResponseWriter, r *http.Request) {
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	s.jobs.mu.Lock()
	if s.jobs.stop != nil {
		s.jobs.stop()
	}
	s.jobs.follower++
	me := s.jobs.follower
	s.jobs.stop = stop
	s.jobs.mu.Unlock()
	defer func() {
		s.jobs.mu.Lock()
		if s.jobs.follower == me {
			s.jobs.follower, s.jobs.stop = 0, nil
		}
		s.jobs.mu.Unlock()
	}()
	flusher, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	encoder := json.NewEncoder(w)
	for {
		for _, job := range s.unresolvedJobs() {
			if encoder.Encode(job) != nil {
				return
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		s.jobs.mu.Lock()
		wake, current := s.jobs.wake, s.jobs.follower == me
		s.jobs.mu.Unlock()
		if !current {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

// approvingJobs lists the records whose decision is in flight, oldest first. It runs under jobs.mu.
func (s *server) approvingJobs() []hublink.ApprovingJob {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []hublink.ApprovingJob{}
	for _, id := range s.jobs.order {
		record := s.jobs.records[id]
		if record != nil && record.State == hublink.JobApproving {
			out = append(out, hublink.ApprovingJob{Job: record.ID, Request: record.Request, Actor: record.Actor})
		}
	}
	return out
}

// listApprovingJobs answers the link on startup: the jobs whose approval was in flight when the previous link ended, so it can
// re-drive the mint and commit or deny them with a reason.
func (s *server) listApprovingJobs(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.approvingJobs())
}

func (s *server) getJobState(w http.ResponseWriter, r *http.Request) {
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	var answer hublink.JobState
	ok := record != nil
	if ok {
		answer = hublink.JobState{State: record.State, Actor: record.Actor}
	}
	s.jobs.mu.Unlock()
	if !ok {
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	reply(w, http.StatusOK, answer)
}

// jobResolved is the link saying which digest a request's image stands for, or why it could not: {"digest", "error"}.
func (s *server) jobResolved(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Digest    string `json:"digest"`
		Reference string `json:"reference"`
		Error     string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"digest": "sha256:...", "error": why it could not be resolved}`, http.StatusBadRequest)
		return
	}
	if body.Digest == "" && body.Error == "" {
		http.Error(w, "expected a digest or why there is none", http.StatusBadRequest)
		return
	}
	if !s.resolveJob(r.PathValue("id"), body.Digest, body.Reference, body.Error) {
		http.Error(w, "not a job waiting for its image", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// jobApprove is the hub's approve verb: it checks the request and returns what the proxy mints the job's credential from.
func (s *server) jobApprove(w http.ResponseWriter, r *http.Request) {
	var body struct{ Request, Actor string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"request": the approved request's hash, "actor": user:<id>}`, http.StatusBadRequest)
		return
	}
	mint, err := s.approveJob(r.PathValue("id"), body.Request, body.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, mint)
}

// jobApproved is the link saying the proxy minted the job's credential: the decision stands.
func (s *server) jobApproved(w http.ResponseWriter, r *http.Request) {
	var body struct{ Request, Actor string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"request": the approved request's hash, "actor": user:<id>}`, http.StatusBadRequest)
		return
	}
	if err := s.commitJob(r.PathValue("id"), body.Request, body.Actor); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// jobDeny is the hub's deny verb: a person's reason reaches the agent.
func (s *server) jobDeny(w http.ResponseWriter, r *http.Request) {
	var body struct{ Request, Actor, Reason string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"request": the request's hash, "actor": user:<id>, "reason": why}`, http.StatusBadRequest)
		return
	}
	if err := s.denyJob(r.PathValue("id"), body.Request, body.Actor, body.Reason); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// jobFailed is the link saying it could not prepare an approved request (the proxy refused to mint it), and why.
func (s *server) jobFailed(w http.ResponseWriter, r *http.Request) {
	var body struct{ Reason string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"reason": why the job could not be prepared}`, http.StatusBadRequest)
		return
	}
	if !s.failJob(r.PathValue("id"), body.Reason) {
		http.Error(w, "not a pending job", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// approvedJobIDs is what a link that starts (or comes back) runs: every job a person approved and no link has claimed yet.
func (s *server) approvedJobIDs() []string {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []string{}
	for i := len(s.jobs.order) - 1; i >= 0; i-- {
		record := s.jobs.records[s.jobs.order[i]]
		if record != nil && record.State == hublink.JobApproved {
			out = append(out, record.ID)
		}
	}
	return out
}

// runningJobIDs is what a link that starts finds still running in control: a previous link died mid-run, so the new one kills
// and removes what it left, revokes its credential and records the end as killed.
func (s *server) runningJobIDs() []string {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []string{}
	for _, id := range s.jobs.order {
		record := s.jobs.records[id]
		if record != nil && record.State == hublink.JobRunning {
			out = append(out, record.ID)
		}
	}
	return out
}

// jobRunningList answers the link on startup with the jobs control last knew to be running.
func (s *server) jobRunningList(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.runningJobIDs())
}

func jobRunOf(record *jobRecord) hublink.JobRun {
	files := make(map[string]string, len(record.Files))
	for path, content := range record.Files {
		files[path] = content
	}
	return hublink.JobRun{ID: record.ID, Agent: record.Agent, JobEvent: feedOf(record), Files: files}
}

// jobRunRecord is the approved job the link runs: its bundle and what the approval covers. Only an approved (or a running) job is
// readable here: a pending one has no decision, and a finished one has no bundle.
func (s *server) jobRunRecord(w http.ResponseWriter, r *http.Request) {
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	var run hublink.JobRun
	if record != nil {
		run = jobRunOf(record)
	}
	state := ""
	if record != nil {
		state = record.State
	}
	s.jobs.mu.Unlock()
	switch {
	case record == nil:
		http.Error(w, "no such job", http.StatusNotFound)
	case state != hublink.JobApproved && state != hublink.JobRunning:
		http.Error(w, fmt.Sprintf("job %s is %s: only an approved job can run", record.ID, state), http.StatusConflict)
	default:
		reply(w, http.StatusOK, run)
	}
}

// jobBundle is what the hub reads for the approval view (#367), in the control sidecar's JSON: the bundle's files, covered by
// the request hash the person saw.
type jobBundle struct {
	ID      string            `json:"id"`
	Request string            `json:"request"`
	Files   map[string]string `json:"files"`
}

// jobBundle returns the files of a pending job request whose hash is the one the hub asks for. The contents stay on the project's
// control volume and only cross the link for an approver's view; a wrong hash, a job still being prepared or one already decided is
// refused.
func (s *server) jobBundle(w http.ResponseWriter, r *http.Request) {
	request := r.URL.Query().Get("request")
	if request == "" {
		http.Error(w, `expected ?request=the request hash the person saw`, http.StatusBadRequest)
		return
	}
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	if record == nil {
		s.jobs.mu.Unlock()
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	if record.State != hublink.JobPending {
		state := record.State
		s.jobs.mu.Unlock()
		http.Error(w, fmt.Sprintf("job %s is %s: only a pending job's bundle can be read", record.ID, state), http.StatusConflict)
		return
	}
	if record.Digest == "" || record.Request == "" {
		s.jobs.mu.Unlock()
		http.Error(w, fmt.Sprintf("job %s is still being prepared: there is no request hash yet", record.ID), http.StatusConflict)
		return
	}
	if request != record.Request {
		s.jobs.mu.Unlock()
		http.Error(w, fmt.Sprintf("job %s was requested with another hash: the bundle covers exactly the request the person saw", record.ID), http.StatusConflict)
		return
	}
	files := make(map[string]string, len(record.Files))
	for path, content := range record.Files {
		files[path] = content
	}
	id := record.ID
	s.jobs.mu.Unlock()
	reply(w, http.StatusOK, jobBundle{ID: id, Request: request, Files: files})
}

// jobApprovedList is the approved jobs control holds, for the link to run: those approved while no link ran them, and those whose
// link died before it started.
func (s *server) jobApprovedList(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.approvedJobIDs())
}

// jobRunning is the link claiming an approved job to run it: one runner wins, and a retried claim loses. It records the state the
// hub shows and wakes the jobs stream.
func (s *server) jobRunning(w http.ResponseWriter, r *http.Request) {
	s.jobs.mu.Lock()
	changed := false
	defer func() {
		s.jobs.mu.Unlock()
		if changed {
			s.signalJobs()
		}
	}()
	record := s.jobs.records[r.PathValue("id")]
	if record == nil {
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	if record.State != hublink.JobApproved {
		state := record.State
		http.Error(w, fmt.Sprintf("job %s is %s: it cannot start", record.ID, state), http.StatusConflict)
		return
	}
	if _, err := s.transitionLocked(record, hublink.JobRunning, egzoSender, "", nil); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	changed = true
	w.WriteHeader(http.StatusNoContent)
}

// jobEnded records the end of a run, tells the agent, and drops the bundle: a finished job keeps its names and its output's hash,
// not the files. A retried end is the same end.
func (s *server) jobEnded(w http.ResponseWriter, r *http.Request) {
	var body hublink.JobEnd
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"state": "done"|"killed", "exit": 7, "stdout": ..., "stderr": ..., "hash": ...}`, http.StatusBadRequest)
		return
	}
	if body.State != hublink.JobDone && body.State != hublink.JobKilled {
		http.Error(w, `state is "done" or "killed"`, http.StatusBadRequest)
		return
	}
	s.jobs.mu.Lock()
	changed := false
	var after func()
	defer func() {
		s.jobs.mu.Unlock()
		if after != nil {
			after()
		}
		if changed {
			s.signalJobs()
		}
	}()
	record := s.jobs.records[r.PathValue("id")]
	if record == nil {
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	if record.State != hublink.JobRunning && record.State != hublink.JobApproved {
		state := record.State
		http.Error(w, fmt.Sprintf("job %s is %s: it has ended", record.ID, state), http.StatusConflict)
		return
	}
	reason := termsafe.ClipRunes(strings.TrimSpace(body.Error+" "+body.Reason), hublink.MaxJobReason)
	copied, err := s.transitionLocked(record, body.State, egzoSender, reason, func(r *jobRecord) {
		r.Exit = body.Exit
		r.OutputHash = body.Hash
		r.KilledBy = ""
		if body.State == hublink.JobKilled {
			switch {
			case body.KilledBy == "timeout":
				r.KilledBy = "timeout"
			case isUser(body.KilledBy):
				r.KilledBy = body.KilledBy
			default:
				r.KilledBy = "egzo"
			}
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	after = func() { s.jobResult(&copied, body) }
	changed = true
	w.WriteHeader(http.StatusNoContent)
}

// jobKill checks that a person may stop a running job: the request hash must be the one they saw, and the state running. The link
// cancels the run and reports it killed; an approver cannot stop a job that has not started.
func (s *server) jobKill(w http.ResponseWriter, r *http.Request) {
	var body struct{ Request, Actor string }
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"request": the request's hash, "actor": user:<id>}`, http.StatusBadRequest)
		return
	}
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	if record == nil {
		s.jobs.mu.Unlock()
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	if !isUser(body.Actor) {
		s.jobs.mu.Unlock()
		http.Error(w, fmt.Sprintf("%q is not a user of the hub: only a person kills a job", body.Actor), http.StatusBadRequest)
		return
	}
	if body.Request != record.Request {
		s.jobs.mu.Unlock()
		http.Error(w, "the request hash is not the one this job was approved with", http.StatusConflict)
		return
	}
	state := record.State
	s.jobs.mu.Unlock()
	if state != hublink.JobRunning {
		http.Error(w, fmt.Sprintf("job %s is %s: only a running job can be killed", r.PathValue("id"), state), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
