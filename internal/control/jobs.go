// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egzo-ai/egzo/internal/names"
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
	jobPending   = "pending"   // waiting for the image's digest and then for a person
	jobApproved  = "approved"  // a person approved it; #366 runs it
	jobRunning   = "running"   // #366
	jobDone      = "done"      // #366
	jobDenied    = "denied"    // a person refused it, or the image could not be resolved
	jobCancelled = "cancelled" // the agent withdrew it
	jobKilled    = "killed"    // #366: a person stopped it
)

// Limits of a request. They keep a bundle small enough for one review and for the agent port's 64 KB body, and keep a request
// from becoming a script smuggled through a command line.
const (
	maxJobFiles       = 16
	maxJobFileBytes   = 16 << 10 // one file
	maxJobBundleBytes = 32 << 10 // all files together
	maxJobPath        = 255
	maxJobCommandArgs = 32
	maxJobArgBytes    = 4 << 10
	maxJobAllowList   = 32
	maxJobReason      = 1024
	maxJobs           = 256 // records kept: the oldest finished ones go first
	noticeJob         = "job"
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

// jobRecord is one request, as control keeps it and as jobs.json holds it.
type jobRecord struct {
	ID       string            `json:"id"`
	Agent    string            `json:"agent"`
	Template string            `json:"template"`
	Image    string            `json:"image"`            // the job template's tag, as the file named it
	Digest   string            `json:"digest,omitempty"` // the image, resolved; sha256:...
	Request  string            `json:"request,omitempty"`
	Egress   string            `json:"egress"`
	Command  []string          `json:"command"`
	Files    map[string]string `json:"files"`
	Secrets  []string          `json:"secrets,omitempty"`
	Services []string          `json:"services,omitempty"`
	Timeout  string            `json:"timeout"`
	State    string            `json:"state"`
	Reason   string            `json:"reason,omitempty"`
	Actor    string            `json:"actor,omitempty"` // who approved or denied it
	Created  time.Time         `json:"created"`
	Updated  time.Time         `json:"updated"`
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
	ID       string    `json:"id"`
	Template string    `json:"template"`
	State    string    `json:"state"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Image    string    `json:"image"`
	Digest   string    `json:"digest,omitempty"`
	Request  string    `json:"request,omitempty"`
	Egress   string    `json:"egress"`
	Command  []string  `json:"command"`
	Files    []string  `json:"files"`
	Secrets  []string  `json:"secrets,omitempty"`
	Services []string  `json:"services,omitempty"`
	Timeout  string    `json:"timeout"`
	Reason   string    `json:"reason,omitempty"`
}

// jobFeed is what a job.* event carries to the hub (#367): the names and the hash a person decides on, never the bundle's
// contents or a secret value. The contents stay in jobs.json, for #366 to run and for a later verb to show.
type jobFeed struct {
	Template string   `json:"template"`
	Image    string   `json:"image"`
	Digest   string   `json:"digest,omitempty"`
	Request  string   `json:"request,omitempty"`
	Egress   string   `json:"egress"`
	Timeout  string   `json:"timeout"`
	Command  []string `json:"command"`
	Files    []string `json:"files"`
	Secrets  []string `json:"secrets,omitempty"`
	Services []string `json:"services,omitempty"`
	State    string   `json:"state"`
	Reason   string   `json:"reason,omitempty"`
}

// feedOf is a record as an event carries it.
func feedOf(record *jobRecord) jobFeed {
	files := make([]string, 0, len(record.Files))
	for path := range record.Files {
		files = append(files, path)
	}
	sort.Strings(files)
	return jobFeed{Template: record.Template, Image: record.Image, Digest: record.Digest, Request: record.Request, Egress: record.Egress,
		Timeout: record.Timeout, Command: record.Command, Files: files, Secrets: record.Secrets, Services: record.Services,
		State: record.State, Reason: record.Reason}
}

// jobMint is what the link sends the proxy's POST /jobs at approval (#422): never a secret value, only names.
type jobMint struct {
	Job      string   `json:"job"`
	Template string   `json:"template"`
	Request  string   `json:"request"`
	Secrets  []string `json:"secrets,omitempty"`
	Services []string `json:"services,omitempty"`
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
	for _, record := range saved.Jobs {
		if record == nil || record.ID == "" || s.jobs.records[record.ID] != nil {
			continue
		}
		s.jobs.records[record.ID] = record
		s.jobs.order = append(s.jobs.order, record.ID)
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

// publishedJob is a job template as `up` published it: what a request of it may name, and how it runs.
type publishedJob struct {
	Secrets  map[string]string `json:"secrets,omitempty"`
	Services map[string]string `json:"services,omitempty"`
	Image    string            `json:"image"`
	Timeout  string            `json:"timeout"`
	Egress   string            `json:"egress"`
}

// publishedJobs reads the job templates `up` published, and each template's jobs: list. A templates.json written before the jobs
// section existed has neither.
func (s *server) publishedJobs() (map[string]publishedJob, map[string][]string) {
	templates := map[string][]string{}
	jobs := map[string]publishedJob{}
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if err != nil {
		return jobs, templates
	}
	var published struct {
		Templates map[string]struct {
			Agent struct {
				Jobs []string
			}
		}
		Jobs map[string]publishedJob
	}
	if json.Unmarshal(data, &published) != nil {
		return jobs, templates
	}
	for name, template := range published.Templates {
		templates[name] = template.Agent.Jobs
	}
	return published.Jobs, templates
}

// canRunJobs is what an agent of template may request. Unlike spawns:, there is no self: a job template is not an agent template.
func canRunJobs(templates map[string][]string, template string) []string {
	out := []string{}
	for _, name := range templates[template] {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// jobsOfAgent is the job templates an agent may request: its template's jobs:, each once, as `up` published it. Empty when the
// agent or its template is not known.
func (s *server) jobsOfAgent(agent string) []string {
	id, _ := s.readIdentity(agent)
	_, templates := s.publishedJobs()
	return canRunJobs(templates, id.Template)
}

// resolveJobs is a template's jobs: list as `agents` shows it: each job template of the project once, and nothing that is not one.
func resolveJobs(jobs []string, templates map[string]publishedJob) []string {
	out := []string{}
	for _, name := range jobs {
		if _, ok := templates[name]; ok && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// runJob is the run_job tool: the deterministic check of #364, and a request held for a person's approval.
func (s *server) runJob(agent string, in jobInput) (jobResult, error) {
	identity, _ := s.readIdentity(agent)
	jobTemplates, templates := s.publishedJobs()
	allowed := canRunJobs(templates, identity.Template)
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
		if record.Agent == agent && record.State == jobPending {
			s.jobs.mu.Unlock()
			return jobResult{}, &apiError{http.StatusConflict, fmt.Sprintf("you already have a pending job request (%s, %s): wait for it to be "+
				"approved, denied or cancelled, or cancel it with cancel_job", record.ID, record.Template)}
		}
	}
	id := names.NewULID()
	now := time.Now().UTC()
	record := &jobRecord{ID: id, Agent: agent, Template: in.Template, Image: template.Image, Egress: template.Egress, Command: in.Command,
		Files: files, Secrets: secrets, Services: services, Timeout: template.Timeout, State: jobPending, Created: now, Updated: now}
	s.jobs.records[id] = record
	s.jobs.order = append(s.jobs.order, id)
	s.trimJobs()
	s.saveJobs()
	s.jobs.mu.Unlock()
	s.signalJobs()
	return jobResult{ID: id, State: jobPending, Note: "pending: egzo asks a person to approve it. It returns at once; egzo tells you " +
		"if it is denied, and its result comes back as a message. jobs lists it."}, nil
}

// checkJobBundle checks the bundle's paths and sizes, and returns it as it is kept.
func checkJobBundle(files map[string]string) (map[string]string, error) {
	if len(files) == 0 {
		return nil, badRequest("a job needs a bundle: at least one file, with its contents")
	}
	if len(files) > maxJobFiles {
		return nil, badRequest("a job bundle is at most %d files: this one has %d", maxJobFiles, len(files))
	}
	out := make(map[string]string, len(files))
	total := 0
	for path, content := range files {
		if why := validJobPath(path); why != "" {
			return nil, badRequest("the bundle's file %q is not a path: %s", path, why)
		}
		if len(content) > maxJobFileBytes {
			return nil, badRequest("the bundle's file %q is %d bytes, over the limit of %d KB per file", path, len(content), maxJobFileBytes>>10)
		}
		if !utf8.ValidString(content) {
			return nil, badRequest("the bundle's file %q is not text: a bundle's files are UTF-8 text", path)
		}
		total += len(content)
		out[path] = content
	}
	if total > maxJobBundleBytes {
		return nil, badRequest("the job bundle is %d bytes, over the limit of %d KB", total, maxJobBundleBytes>>10)
	}
	return out, nil
}

// validJobPath checks one bundle path: relative, and inside the bundle.
func validJobPath(path string) string {
	switch {
	case path == "":
		return "it is empty"
	case len(path) > maxJobPath:
		return fmt.Sprintf("it is longer than %d characters", maxJobPath)
	case strings.HasPrefix(path, "/"):
		return "it is absolute: a bundle's paths are relative to the bundle"
	case strings.ContainsAny(path, "\x00\\"):
		return `it must not hold a NUL or a backslash: use "/"`
	case strings.HasSuffix(path, "/"):
		return "it ends with a slash"
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return `it has an empty, "." or ".." part`
		}
	}
	return ""
}

// checkJobCommand checks the main command, which must run a file of the bundle. Every argument that is a relative path (it does
// not begin with '-' or '/') must name a file of the bundle, and at least one must: that is the main file. A shell string, such
// as `sh -c "..."`, is refused by that rule, which keeps what a person reviews in files and not in a command line.
func checkJobCommand(command []string, files map[string]string) error {
	if len(command) == 0 {
		return badRequest("a job needs a main command: the argv to run, such as [\"./deploy.sh\"]")
	}
	if len(command) > maxJobCommandArgs {
		return badRequest("the main command has %d arguments, over the limit of %d", len(command), maxJobCommandArgs)
	}
	main := ""
	for i, arg := range command {
		if arg == "" {
			return badRequest("argument %d of the main command is empty", i+1)
		}
		if len(arg) > maxJobArgBytes {
			return badRequest("argument %d of the main command is over %d KB", i+1, maxJobArgBytes>>10)
		}
		if strings.ContainsAny(arg, "\x00\n\r") {
			return badRequest("argument %d of the main command holds a NUL or a line break: put a script in the bundle, and run its file", i+1)
		}
		if strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "/") {
			continue // a flag, or an interpreter or program by its absolute path
		}
		path := strings.TrimPrefix(arg, "./")
		if _, ok := files[path]; !ok {
			return badRequest("the main command names %q, which is not a file of the bundle: every relative path in it must be one, "+
				"and a shell script belongs in a file rather than in an argument", arg)
		}
		if main == "" {
			main = path
		}
	}
	if main == "" {
		return badRequest("the main command names no file of the bundle: run a file, such as ./run.sh, and not a string of shell commands")
	}
	return nil
}

// checkJobAllowlist checks that every name a request asks for is one its job template allows, each once, and returns them sorted.
func checkJobAllowlist(requested []string, allowed map[string]string, what string) ([]string, error) {
	if len(requested) > maxJobAllowList {
		return nil, badRequest("a request names at most %d %ss", maxJobAllowList, what)
	}
	out := []string{}
	for _, name := range requested {
		if _, ok := allowed[name]; !ok {
			names := make([]string, 0, len(allowed))
			for allowed := range allowed {
				names = append(names, allowed)
			}
			sort.Strings(names)
			if len(names) == 0 {
				return nil, badRequest("the job template allows no %s, so a request cannot name %q", what, name)
			}
			return nil, badRequest("%q is not a %s the job template allows: it allows %s", name, what, strings.Join(names, ", "))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// jobHashInput is the canonical encoding one approval covers: sha256 over this as JSON, with the map's keys sorted by
// encoding/json, no whitespace, and the secret references and service names sorted. An edited or replayed request changes it.
type jobHashInput struct {
	Template string            `json:"template"`
	Image    string            `json:"image"` // the resolved digest
	Egress   string            `json:"egress"`
	Command  []string          `json:"command"`
	Files    map[string]string `json:"files"`
	Secrets  []string          `json:"secrets"`
	Services []string          `json:"services"`
}

func jobHash(record *jobRecord) string {
	secrets, services := append([]string{}, record.Secrets...), append([]string{}, record.Services...)
	sort.Strings(secrets)
	sort.Strings(services)
	data, err := json.Marshal(jobHashInput{Template: record.Template, Image: record.Digest, Egress: record.Egress, Command: record.Command,
		Files: record.Files, Secrets: secrets, Services: services})
	if err != nil { // only strings, slices and maps of strings: nothing here can fail
		panic("job hash: " + err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// trimJobs keeps at most maxJobs records, dropping the oldest finished ones first. It runs under jobs.mu.
func (s *server) trimJobs() {
	if len(s.jobs.order) <= maxJobs {
		return
	}
	excess := len(s.jobs.order) - maxJobs
	kept := make([]string, 0, maxJobs)
	for _, id := range s.jobs.order {
		record := s.jobs.records[id]
		if excess > 0 && record != nil && record.State != jobPending && record.State != jobApproved && record.State != jobRunning {
			delete(s.jobs.records, id)
			excess--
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
		files := make([]string, 0, len(record.Files))
		for path := range record.Files {
			files = append(files, path)
		}
		sort.Strings(files)
		out = append(out, jobSummary{ID: record.ID, Template: record.Template, State: record.State, Created: record.Created,
			Updated: record.Updated, Image: record.Image, Digest: record.Digest, Request: record.Request, Egress: record.Egress,
			Command: record.Command, Files: files, Secrets: record.Secrets, Services: record.Services, Timeout: record.Timeout,
			Reason: record.Reason})
	}
	return out
}

// cancelJob withdraws a pending request. One that was approved, denied or run cannot be cancelled: it is a record now.
func (s *server) cancelJob(agent, id string) (jobResult, error) {
	s.jobs.mu.Lock()
	record := s.jobs.records[id]
	if record == nil || record.Agent != agent {
		s.jobs.mu.Unlock()
		return jobResult{}, &apiError{http.StatusNotFound, fmt.Sprintf("no job %q of yours", id)}
	}
	if record.State != jobPending {
		s.jobs.mu.Unlock()
		return jobResult{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: only a pending request can be cancelled", id, record.State)}
	}
	record.State, record.Updated = jobCancelled, time.Now().UTC()
	s.saveJobs()
	_, _ = s.events.append(Event{Type: "job.cancelled", Agent: agent, Actor: "agent:" + agent, ID: id, Text: record.Template})
	s.jobs.mu.Unlock()
	s.signalJobs()
	return jobResult{ID: id, State: jobCancelled, Note: "cancelled: no person can approve it now"}, nil
}

// resolveJob takes the digest the link resolved for a request's image, and computes the hash the approval covers. A failure
// denies the request with the reason, so the agent is told and can fix what it asked.
func (s *server) resolveJob(id, digest, failure string) bool {
	s.jobs.mu.Lock()
	record := s.jobs.records[id]
	if record == nil || record.State != jobPending || record.Digest != "" {
		s.jobs.mu.Unlock()
		return false
	}
	if failure != "" || !names.Digest(digest) {
		reason := failure
		if reason == "" {
			reason = "the engine reported no sha256 digest for the image"
		}
		record.State, record.Reason, record.Updated = jobDenied, clip(reason, maxJobReason), time.Now().UTC()
		s.saveJobs()
		data, _ := json.Marshal(feedOf(record))
		_, _ = s.events.append(Event{Type: "job.denied", Agent: record.Agent, Actor: egzoSender, ID: id, Text: clip(reason, maxSubject), Data: data})
		copied := *record
		s.jobs.mu.Unlock()
		s.jobDenied(&copied)
		s.signalJobs()
		return true
	}
	record.Digest, record.Updated = digest, time.Now().UTC()
	record.Request = jobHash(record)
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.request", Agent: record.Agent, Actor: "agent:" + record.Agent, ID: id,
		Text: clip(record.Template+" "+record.Command[0], maxSubject), Data: data})
	s.jobs.mu.Unlock()
	s.signalJobs()
	return true
}

// jobDenied tells the agent that its request was denied, and why.
func (s *server) jobDenied(record *jobRecord) {
	reason := record.Reason
	if reason == "" {
		reason = "no reason was given"
	}
	subject := "Job denied: " + record.Template
	text := fmt.Sprintf("Your %s job %s was denied: %s. Nothing ran. run_job starts a new request.", record.Template, record.ID, reason)
	_, _, _ = s.send(sendRequest{From: egzoSender, To: "agent:" + record.Agent, Subject: clip(subject, maxSubject), Text: clip(text, maxTextSize),
		Key: "job:" + record.ID, Notice: noticeJob})
}

// decidingJobLocked checks that a decision names a request, the request's hash, and a person of the hub, and says whether the
// decision already stands (a retried verb is not an error). It runs under jobs.mu.
func (s *server) decidingJobLocked(id, request, actor, decided string) (*jobRecord, bool, error) {
	record := s.jobs.records[id]
	if record == nil {
		return nil, false, &apiError{http.StatusNotFound, fmt.Sprintf("no job %q", id)}
	}
	if !names.Actor(actor, "user") {
		return nil, false, badRequest("%q is not a user of the hub: only a person approves or denies a job", actor)
	}
	if record.State == jobPending && (record.Digest == "" || record.Request == "") {
		return nil, false, &apiError{http.StatusConflict, fmt.Sprintf("job %s is still being prepared: there is nothing to decide", id)}
	}
	if request != record.Request {
		return nil, false, &apiError{http.StatusConflict, fmt.Sprintf("job %s was requested with another hash: the decision covers exactly "+
			"the request the person saw, and this one is not it", id)}
	}
	if record.State == decided {
		return record, true, nil
	}
	if record.State != jobPending {
		return nil, false, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: there is nothing to decide", id, record.State)}
	}
	return record, false, nil
}

// approveJob is the hub's approve verb's first step: it checks the request and returns what the proxy needs to mint the job's
// credential. The link commits with commitJob once the proxy accepted it, so a mint that fails leaves the request pending.
func (s *server) approveJob(id, request, actor string) (jobMint, error) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	record, _, err := s.decidingJobLocked(id, request, actor, jobApproved)
	if err != nil {
		return jobMint{}, err
	}
	return jobMint{Job: record.ID, Template: record.Template, Request: record.Request, Secrets: record.Secrets, Services: record.Services}, nil
}

// commitJob records that a person approved a request, once the proxy minted the job's credential.
func (s *server) commitJob(id, request, actor string) error {
	s.jobs.mu.Lock()
	record, done, err := s.decidingJobLocked(id, request, actor, jobApproved)
	if err != nil {
		s.jobs.mu.Unlock()
		return err
	}
	if done {
		s.jobs.mu.Unlock()
		return nil
	}
	record.State, record.Actor, record.Updated = jobApproved, actor, time.Now().UTC()
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.approved", Agent: record.Agent, Actor: actor, ID: id, Text: record.Template, Data: data})
	s.jobs.mu.Unlock()
	s.signalJobs()
	return nil
}

// denyJob records a person's denial with its reason, which goes back to the agent.
func (s *server) denyJob(id, request, actor, reason string) error {
	s.jobs.mu.Lock()
	record, done, err := s.decidingJobLocked(id, request, actor, jobDenied)
	if err != nil {
		s.jobs.mu.Unlock()
		return err
	}
	if done {
		s.jobs.mu.Unlock()
		return nil
	}
	record.State, record.Actor, record.Reason, record.Updated = jobDenied, actor, clip(strings.TrimSpace(reason), maxJobReason), time.Now().UTC()
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.denied", Agent: record.Agent, Actor: actor, ID: id, Text: clip(reason, maxSubject), Data: data})
	copied := *record
	s.jobs.mu.Unlock()
	s.jobDenied(&copied)
	s.signalJobs()
	return nil
}

// failJob denies a pending request the link could not prepare (the proxy refused to mint it), saying why. It is egzo's own
// refusal, not a person's.
func (s *server) failJob(id, reason string) bool {
	s.jobs.mu.Lock()
	record := s.jobs.records[id]
	if record == nil || record.State != jobPending {
		s.jobs.mu.Unlock()
		return false
	}
	record.State, record.Actor, record.Reason, record.Updated = jobDenied, egzoSender, clip(reason, maxJobReason), time.Now().UTC()
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.denied", Agent: record.Agent, Actor: egzoSender, ID: id, Text: clip(reason, maxSubject), Data: data})
	copied := *record
	s.jobs.mu.Unlock()
	s.jobDenied(&copied)
	s.signalJobs()
	return true
}

// jobMintImage is one line of the jobs stream: the image whose digest the link resolves.
type jobMintImage struct {
	Job   string `json:"job"`
	Image string `json:"image"`
}

// unresolvedJobs is what the jobs stream sends the link: each pending request whose image is not resolved yet.
func (s *server) unresolvedJobs() []jobMintImage {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []jobMintImage{}
	for i := len(s.jobs.order) - 1; i >= 0; i-- {
		record := s.jobs.records[s.jobs.order[i]]
		if record != nil && record.State == jobPending && record.Digest == "" {
			out = append(out, jobMintImage{Job: record.ID, Image: record.Image})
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

// clip shortens a text to at most n characters.
func clip(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n-1]) + "…"
}

// jobResolved is the link saying which digest a request's image stands for, or why it could not: {"digest", "error"}.
func (s *server) jobResolved(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Digest string `json:"digest"`
		Error  string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"digest": "sha256:...", "error": why it could not be resolved}`, http.StatusBadRequest)
		return
	}
	if body.Digest == "" && body.Error == "" {
		http.Error(w, "expected a digest or why there is none", http.StatusBadRequest)
		return
	}
	if !s.resolveJob(r.PathValue("id"), body.Digest, body.Error) {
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
