// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// A job is an agent asking a person to run one bundle of files, once, in a throwaway container (#362, #364). Control checks the
// request against the job template the agent's template allows, and, when the link has resolved the image's digest, hands the
// request to the hub as a job.request event: the hub decides who approves it (#367). The link mints the proxy credential at
// approval (#365/#422), and #366 runs it. Nothing here reaches the engine: control has no engine, so the link resolves the
// digests it is asked for.
//
// The records live in jobs.json on the control volume, so a pending request survives a restart of the sidecar and waits, with no
// expiry, until it is approved, denied or cancelled. Events (job.request, job.approved, job.denied, job.cancelled) are what the
// hub reads through the events feed; #366 adds job.running, job.done and job.killed.

const (
	maxJobs   = 256 // records kept: the oldest finished ones go first
	noticeJob = "job"
)

// jobInput is the run_job tool's arguments: the job template, the bundle, its main command, and the secrets and services the
// request names, each of which the template must allow.
type jobInput struct {
	Template string            `json:"template"`
	Files    map[string]string `json:"files"`
	Command  []string          `json:"command"`
	Secrets  []string          `json:"secrets,omitempty"`
	Services []string          `json:"services,omitempty"`
}

// jobRecord is one request, as control keeps it and as jobs.json holds it. The job's wire fields (the job.* event) are embedded
// so there is one definition of them; Files is the bundle's contents (shadowing the event's file names), kept until the job ends.
type jobRecord struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	hublink.JobEvent
	// Files is the bundle, kept until the job ends: #366 reads it at run time, and a finished job's bundle is dropped.
	Files map[string]string `json:"files,omitempty"`
	// FileNames is the bundle's paths, kept after Files is dropped: what a person and the `jobs` tool see.
	FileNames []string  `json:"file_names,omitempty"`
	Actor     string    `json:"actor,omitempty"` // who approved or denied it
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
}

// jobResult is what run_job and cancel_job answer.
type jobResult struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Note  string `json:"note"`
}

// jobSummary is one of the agent's jobs, as the `jobs` tool lists them: what a person is asked to approve, without the files'
// contents.
type jobSummary struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	hublink.JobEvent
}

// feedOf is a record as an event carries it: the event's fields, with the bundle's file names.
func feedOf(record *jobRecord) hublink.JobEvent {
	feed := record.JobEvent
	feed.Files = fileNamesOf(record)
	return feed
}

// fileNamesOf is a record's bundle paths, sorted: FileNames is kept from the request on.
func fileNamesOf(record *jobRecord) []string {
	out := append([]string{}, record.FileNames...)
	sort.Strings(out)
	return out
}

// jobs is the sidecar's job store, and the stream that tells the link which images to resolve.
type jobs struct {
	mu       sync.Mutex
	records  map[string]*jobRecord
	order    []string // oldest first
	wake     chan struct{}
	follower int
	stop     func()
}

func newJobs() jobs { return jobs{records: map[string]*jobRecord{}, wake: make(chan struct{})} }

func (s *server) jobsFile() string { return filepath.Join(s.dir, "jobs.json") }

// loadJobs reads jobs.json once, at startup.
func (s *server) loadJobs() {
	data, err := os.ReadFile(s.jobsFile())
	if err != nil {
		return
	}
	var saved struct {
		Jobs []*jobRecord `json:"jobs"`
	}
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	changed := false
	for _, record := range saved.Jobs {
		if record == nil || record.ID == "" || s.jobs.records[record.ID] != nil {
			continue
		}
		if record.Files != nil && hublink.JobFinished(record.State) {
			record.Files = nil // a finished record keeps its file names, not its bundle
			changed = true
		}
		s.jobs.records[record.ID] = record
		s.jobs.order = append(s.jobs.order, record.ID)
	}
	if changed {
		s.saveJobs()
	}
}

// saveJobs writes the records, oldest first. It runs under jobs.mu.
func (s *server) saveJobs() {
	list := make([]*jobRecord, 0, len(s.jobs.order))
	for _, id := range s.jobs.order {
		if record := s.jobs.records[id]; record != nil {
			list = append(list, record)
		}
	}
	data, err := json.Marshal(struct {
		Jobs []*jobRecord `json:"jobs"`
	}{list})
	if err != nil {
		logger.Error("write the jobs", "err", err)
		return
	}
	if err := writeAtomic(s.jobsFile(), data); err != nil {
		logger.Error("write the jobs", "err", err)
	}
}

// signalJobs wakes the jobs stream: a new request, one that was resolved, or one that is gone.
func (s *server) signalJobs() {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	close(s.jobs.wake)
	s.jobs.wake = make(chan struct{})
}

// canRunJobs is what an agent of template may request. Unlike spawns:, there is no self: a job template is not an agent template.
func canRunJobs(templates map[string]publishedTemplate, template string) []string {
	return uniqueKnown(templates[template].Agent.Jobs, nil)
}

// jobsOfAgent is the job templates an agent may request: its template's jobs:, each once, as `up` published it. Empty when the
// agent or its template is not known.
func (s *server) jobsOfAgent(agent string) []string {
	id, _ := s.readIdentity(agent)
	published, _ := s.readPublished()
	return canRunJobs(published.Templates, id.Template)
}

// effectiveJobResources resolves the job template's limits into what the approval covers and the container will apply: a
// template without pids gets the same default an agent gets (config.DefaultPids). Nothing outside this value is ever applied.
func effectiveJobResources(r config.Resources) config.Resources {
	if r.Pids == 0 {
		r.Pids = config.DefaultPids
	}
	return r
}

// runJob is the run_job tool: the deterministic check of #364, and a request held for a person's approval.
func (s *server) runJob(agent string, in jobInput) (jobResult, error) {
	if hublink.TurnedOff(s.publishedFeaturesOff(), hublink.FeatureJobs) {
		return jobResult{}, &apiError{http.StatusForbidden, "the project turned the jobs feature off (features.off): this template cannot request a job"}
	}
	features, known := s.linkFeatures()
	if !known {
		return jobResult{}, &apiError{http.StatusForbidden, "the hub link has not reported its features yet; try again shortly"}
	}
	if !hublink.HasFeature(features, hublink.FeatureJobs) {
		return jobResult{}, &apiError{http.StatusForbidden, "the hub does not have the jobs feature: upgrade the hub to one that can approve a job"}
	}
	identity, _ := s.readIdentity(agent)
	published, _ := s.readPublished()
	jobTemplates := published.Jobs
	allowed := canRunJobs(published.Templates, identity.Template)
	if len(allowed) == 0 {
		return jobResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may not request jobs: it has no jobs:", identity.Template)}
	}
	if !slices.Contains(allowed, in.Template) {
		return jobResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("your template %q may request only %s, not %q (its jobs:)",
			identity.Template, strings.Join(allowed, ", "), in.Template)}
	}
	template, ok := jobTemplates[in.Template]
	if !ok {
		return jobResult{}, &apiError{http.StatusForbidden, fmt.Sprintf("no job template %q is published: run `egzo project up`", in.Template)}
	}
	files, err := checkJobBundle(in.Files)
	if err != nil {
		return jobResult{}, err
	}
	if err := checkJobCommand(in.Command, files); err != nil {
		return jobResult{}, err
	}
	secrets, err := checkJobAllowlist(in.Secrets, template.Secrets, "secret")
	if err != nil {
		return jobResult{}, err
	}
	services, err := checkJobAllowlist(in.Services, template.Services, "service")
	if err != nil {
		return jobResult{}, err
	}
	if !s.hasLink() {
		return jobResult{}, errNoLink
	}
	s.jobs.mu.Lock()
	for _, record := range s.jobs.records {
		if record.Agent == agent && (record.State == hublink.JobPending || record.State == hublink.JobApproving) {
			s.jobs.mu.Unlock()
			return jobResult{}, &apiError{http.StatusConflict, fmt.Sprintf("you already have a pending job request (%s, %s): wait for it to be "+
				"approved, denied or cancelled, or cancel it with cancel_job", record.ID, record.Template)}
		}
	}
	id := names.NewULID()
	now := time.Now().UTC()
	fileNames := make([]string, 0, len(files))
	for path := range files {
		fileNames = append(fileNames, path)
	}
	sort.Strings(fileNames)
	runtime := ""
	if template.Runtime != nil {
		runtime = template.Runtime.Name
	}
	record := &jobRecord{ID: id, Agent: agent, Files: files, FileNames: fileNames, Created: now, Updated: now}
	record.JobEvent = hublink.JobEvent{Template: in.Template, Image: template.Image, Egress: template.Egress, Command: in.Command,
		Secrets: secrets, Services: services, Timeout: template.Timeout, Resources: effectiveJobResources(template.Resources),
		Runtime: runtime, State: hublink.JobPending}
	s.jobs.records[id] = record
	s.jobs.order = append(s.jobs.order, id)
	s.trimJobs()
	s.saveJobs()
	s.jobs.mu.Unlock()
	s.signalJobs()
	return jobResult{ID: id, State: hublink.JobPending, Note: "pending: egzo asks a person to approve it. It returns at once; egzo tells you " +
		"if it is denied, and its result comes back as a message. jobs lists it."}, nil
}

// trimJobs keeps at most maxJobs records: the oldest finished ones go first, then the oldest approved ones, which nobody will
// review once 256 newer decisions came. Pending, approving and running records are never dropped. It runs under jobs.mu.
func (s *server) trimJobs() {
	if len(s.jobs.order) <= maxJobs {
		return
	}
	drop := make(map[string]bool, len(s.jobs.order)-maxJobs)
	excess := len(s.jobs.order) - maxJobs
	for _, want := range []func(string) bool{hublink.JobFinished, func(state string) bool { return state == hublink.JobApproved }} {
		for _, id := range s.jobs.order {
			if excess == 0 {
				break
			}
			record := s.jobs.records[id]
			if record != nil && !drop[id] && want(record.State) {
				drop[id], excess = true, excess-1
			}
		}
	}
	kept := make([]string, 0, len(s.jobs.order)-len(drop))
	for _, id := range s.jobs.order {
		if drop[id] {
			delete(s.jobs.records, id)
			continue
		}
		kept = append(kept, id)
	}
	s.jobs.order = kept
}

// listJobs is the `jobs` tool: the agent's requests, newest first, with their state.
func (s *server) listJobs(agent string) []jobSummary {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []jobSummary{}
	for i := len(s.jobs.order) - 1; i >= 0; i-- {
		record := s.jobs.records[s.jobs.order[i]]
		if record == nil || record.Agent != agent {
			continue
		}
		out = append(out, jobSummary{ID: record.ID, Created: record.Created, Updated: record.Updated, JobEvent: feedOf(record)})
	}
	return out
}

// cancelJob withdraws a pending request. One that was approved, denied or run cannot be cancelled: it is a record now.
func (s *server) cancelJob(agent, id string) (jobResult, error) {
	s.jobs.mu.Lock()
	changed := false
	defer func() {
		s.jobs.mu.Unlock()
		if changed {
			s.signalJobs()
		}
	}()
	record := s.jobs.records[id]
	if record == nil || record.Agent != agent {
		return jobResult{}, &apiError{http.StatusNotFound, fmt.Sprintf("no job %q of yours", id)}
	}
	if record.State != hublink.JobPending {
		return jobResult{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: only a pending request can be cancelled", id, record.State)}
	}
	if _, err := s.transitionLocked(record, hublink.JobCancelled, "agent:"+agent, "", nil); err != nil {
		return jobResult{}, &apiError{http.StatusConflict, err.Error()}
	}
	changed = true
	return jobResult{ID: id, State: hublink.JobCancelled, Note: "cancelled: no person can approve it now"}, nil
}

// resolveJob takes the digest the link resolved for a request's image, and the repository at it, and computes the hash the approval
// covers. A failure denies the request with the reason, so the agent is told and can fix what it asked.
func (s *server) resolveJob(id, digest, reference, failure string) bool {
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
	record := s.jobs.records[id]
	if record == nil || record.State != hublink.JobPending || record.Digest != "" {
		return false
	}
	if failure != "" || !names.Digest(digest) {
		reason := failure
		if reason == "" {
			reason = "the engine reported no sha256 digest for the image"
		}
		reason = termsafe.ClipRunes(reason, hublink.MaxJobReason)
		copied, err := s.transitionLocked(record, hublink.JobDenied, egzoSender, reason, func(r *jobRecord) { r.Actor = egzoSender })
		if err != nil {
			logger.Error("deny a job whose image did not resolve", "job", id, "err", err)
			return false
		}
		after = func() { s.jobDenied(&copied) }
		changed = true
		return true
	}
	if _, err := s.transitionLocked(record, hublink.JobPending, "agent:"+record.Agent, "", func(r *jobRecord) {
		r.Digest = digest
		r.Reference = reference
		if r.Reference == "" {
			r.Reference = digest
		}
		r.Request = jobHash(r)
	}); err != nil {
		logger.Error("resolve a job's image", "job", id, "err", err)
		return false
	}
	changed = true
	return true
}

// isUser reports whether an actor is a person of the hub: never "operator", which is this machine, and never an agent.
func isUser(actor string) bool {
	return strings.HasPrefix(actor, "user:") && names.Actor(actor, "user")
}

// decidingJobLocked checks that a decision names a request, the request's hash, and a person of the hub. It runs under jobs.mu.
func (s *server) decidingJobLocked(id, request, actor string) (*jobRecord, error) {
	record := s.jobs.records[id]
	if record == nil {
		return nil, &apiError{http.StatusNotFound, fmt.Sprintf("no job %q", id)}
	}
	if !isUser(actor) {
		return nil, badRequest("%q is not a user of the hub: only a person approves or denies a job", actor)
	}
	if request == "" {
		return nil, badRequest("a decision needs the request's hash: the one the person saw")
	}
	if record.Request == "" {
		return nil, &apiError{http.StatusConflict, fmt.Sprintf("job %s is still being prepared: there is nothing to decide", id)}
	}
	if request != record.Request {
		return nil, &apiError{http.StatusConflict, fmt.Sprintf("job %s was requested with another hash: the decision covers exactly "+
			"the request the person saw, and this one is not it", id)}
	}
	return record, nil
}

// approveJob is the hub's approve verb's first step: it checks the request, marks the decision in flight, and returns what the proxy
// needs to mint the job's credential. The link commits with commitJob once the proxy accepted it; while approving, the agent cannot
// cancel and nobody else can decide.
func (s *server) approveJob(id, request, actor string) (hublink.JobMint, error) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	record, err := s.decidingJobLocked(id, request, actor)
	if err != nil {
		return hublink.JobMint{}, err
	}
	committed := false
	switch record.State {
	case hublink.JobApproving:
		if record.Actor != actor {
			return hublink.JobMint{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s by %s: a decision is already being carried out",
				id, record.State, record.Actor)}
		}
		// The same person retrying gets the same mint: the link mints again, and the proxy returns the same credential.
	case hublink.JobPending:
		if err := s.setJobStateLocked(record, hublink.JobApproving); err != nil {
			return hublink.JobMint{}, &apiError{http.StatusConflict, err.Error()}
		}
		record.Actor, record.Updated = actor, time.Now().UTC()
		s.saveJobs()
	default:
		if hublink.JobPastApproving(record.State) {
			if record.Actor != actor {
				return hublink.JobMint{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s was approved by another person", id)}
			}
			committed = true // a retry after the decision stood: nothing left to mint or commit
			break
		}
		return hublink.JobMint{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: there is nothing to decide", id, record.State)}
	}
	return hublink.JobMint{Job: record.ID, Template: record.Template, Request: record.Request, Secrets: record.Secrets, Services: record.Services,
		Committed: committed}, nil
}

// commitJob records that a person approved a request, once the proxy minted the job's credential.
func (s *server) commitJob(id, request, actor string) error {
	s.jobs.mu.Lock()
	changed := false
	defer func() {
		s.jobs.mu.Unlock()
		if changed {
			s.signalJobs()
		}
	}()
	record, err := s.decidingJobLocked(id, request, actor)
	if err != nil {
		return err
	}
	switch {
	case hublink.JobPastApproving(record.State):
		if record.Actor == actor {
			return nil // a retried commit, including one that arrives once the job is already running or finished
		}
		return &apiError{http.StatusConflict, fmt.Sprintf("job %s was approved by another person", id)}
	case record.State == hublink.JobApproving:
		if record.Actor != actor {
			return &apiError{http.StatusConflict, fmt.Sprintf("job %s is being approved by another person", id)}
		}
	default:
		state := record.State
		return &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: there is nothing to commit", id, state)}
	}
	if _, err := s.transitionLocked(record, hublink.JobApproved, actor, "", nil); err != nil {
		return &apiError{http.StatusConflict, err.Error()}
	}
	changed = true
	return nil
}

// denyJob records a person's denial with its reason, which goes back to the agent. A decision being carried out cannot be denied.
func (s *server) denyJob(id, request, actor, reason string) error {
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
	record, err := s.decidingJobLocked(id, request, actor)
	if err != nil {
		return err
	}
	if record.State == hublink.JobDenied {
		return nil // a retried deny
	}
	if record.State != hublink.JobPending {
		state := record.State
		return &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: it cannot be denied now", id, state)}
	}
	reason = termsafe.ClipRunes(strings.TrimSpace(reason), hublink.MaxJobReason)
	copied, err := s.transitionLocked(record, hublink.JobDenied, actor, reason, func(r *jobRecord) { r.Actor = actor })
	if err != nil {
		return &apiError{http.StatusConflict, err.Error()}
	}
	after = func() { s.jobDenied(&copied) }
	changed = true
	return nil
}

// failJob denies a request the link could not prepare (the proxy refused to mint it), saying why. It is egzo's own refusal, not a
// person's; it may arrive while the approval is in flight.
func (s *server) failJob(id, reason string) bool {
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
	record := s.jobs.records[id]
	if record == nil || (record.State != hublink.JobPending && record.State != hublink.JobApproving) {
		return false
	}
	reason = termsafe.ClipRunes(reason, hublink.MaxJobReason)
	copied, err := s.transitionLocked(record, hublink.JobDenied, egzoSender, reason, func(r *jobRecord) { r.Actor = egzoSender })
	if err != nil {
		logger.Error("deny a job that could not be prepared", "job", id, "err", err)
		return false
	}
	after = func() { s.jobDenied(&copied) }
	changed = true
	return true
}

// jobTransitions are the states each job state may move to.
var jobTransitions = map[string][]string{
	hublink.JobPending:   {hublink.JobApproving, hublink.JobDenied, hublink.JobCancelled},
	hublink.JobApproving: {hublink.JobApproved, hublink.JobDenied},
	hublink.JobApproved:  {hublink.JobRunning, hublink.JobDone, hublink.JobKilled},
	hublink.JobRunning:   {hublink.JobDone, hublink.JobKilled},
}

// jobTransitionAllowed reports whether the state machine allows one job state to move to another.
func jobTransitionAllowed(from, to string) bool {
	return from == to || slices.Contains(jobTransitions[from], to)
}

// setJobStateLocked moves record to state, refusing a transition the state machine does not allow. It runs under jobs.mu.
func (s *server) setJobStateLocked(r *jobRecord, state string) error {
	if !jobTransitionAllowed(r.State, state) {
		return fmt.Errorf("job %s: transition %s -> %s is not allowed", r.ID, r.State, state)
	}
	r.State = state
	return nil
}

// transitionLocked moves record to state, persists it, appends the job.<state> event with the full feed, and returns a copy of
// the record. A pending request's event is job.request instead. It checks the transition before edit runs, so an invalid one
// leaves the record untouched. It runs under jobs.mu.
func (s *server) transitionLocked(r *jobRecord, state, actor, reason string, edit func(*jobRecord)) (jobRecord, error) {
	if !jobTransitionAllowed(r.State, state) {
		return jobRecord{}, fmt.Errorf("job %s: transition %s -> %s is not allowed", r.ID, r.State, state)
	}
	if edit != nil {
		edit(r)
	}
	r.State = state
	r.Reason = reason
	if hublink.JobFinished(state) {
		r.Files = nil // a finished record keeps its file names, not its bundle
	}
	r.Updated = time.Now().UTC()
	s.saveJobs()
	feed := feedOf(r)
	data, _ := json.Marshal(feed)
	eventType := "job." + state
	text := r.Template
	switch state {
	case hublink.JobPending:
		eventType = "job.request"
		text = termsafe.ClipRunes(r.Template+" "+r.Command[0], maxSubject)
	case hublink.JobDenied:
		text = termsafe.ClipRunes(reason, maxSubject)
	}
	_, _ = s.events.append(Event{Type: eventType, Agent: r.Agent, Actor: actor, ID: r.ID, Text: text, Data: data})
	return *r, nil
}
