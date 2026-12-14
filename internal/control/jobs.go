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
	"unicode"
	"unicode/utf8"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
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
	jobApproving = "approving" // a person approved; the link is minting the credential, before the decision stands
	jobApproved  = "approved"  // a person approved it and the mint succeeded; #366 runs it
	jobRunning   = "running"   // #366
	jobDone      = "done"      // #366
	jobDenied    = "denied"    // a person refused it, or the image could not be resolved
	jobCancelled = "cancelled" // the agent withdrew it
	jobKilled    = "killed"    // #366: a person stopped it
)

// Limits of a request. They keep a bundle small enough for one review, and keep a request from becoming a script smuggled through
// a command line. The agent port's 64 KB body is the hard limit: a bundle that escapes that far is refused where it is read.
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
	ID       string   `json:"id"`
	Agent    string   `json:"agent"`
	Template string   `json:"template"`
	Image    string   `json:"image"`            // the job template's tag, as the file named it
	Digest   string   `json:"digest,omitempty"` // the image, resolved; sha256:...
	Request  string   `json:"request,omitempty"`
	Egress   string   `json:"egress"`
	Command  []string `json:"command"`
	// Files is the bundle, kept until the job ends: #366 reads it at run time, and a finished job's bundle is dropped.
	Files map[string]string `json:"files,omitempty"`
	// FileNames is the bundle's paths, kept after Files is dropped: what a person and the `jobs` tool see.
	FileNames []string `json:"file_names,omitempty"`
	Secrets   []string `json:"secrets,omitempty"`
	Services  []string `json:"services,omitempty"`
	Timeout   string   `json:"timeout"`
	// Resources are the limits of the job's container, as the job template resolved them: part of the approval.
	Resources config.Resources `json:"resources,omitempty"`
	// Runtime is the job template's runtime, its name; empty is the engine's default.
	Runtime string `json:"runtime,omitempty"`
	// Reference is where the image resolved to: the repository at the digest the approval covers (repo@sha256:...).
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Actor     string `json:"actor,omitempty"` // who approved or denied it
	// KilledBy is who or what stopped a killed run: timeout, or user:<id>; Exit is the command's code once it ended.
	KilledBy string    `json:"killed_by,omitempty"`
	Exit     int       `json:"exit,omitempty"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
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
	ID        string           `json:"id"`
	Template  string           `json:"template"`
	State     string           `json:"state"`
	Created   time.Time        `json:"created"`
	Updated   time.Time        `json:"updated"`
	Image     string           `json:"image"`
	Digest    string           `json:"digest,omitempty"`
	Reference string           `json:"reference,omitempty"`
	Request   string           `json:"request,omitempty"`
	Egress    string           `json:"egress"`
	Command   []string         `json:"command"`
	Files     []string         `json:"files"`
	Secrets   []string         `json:"secrets,omitempty"`
	Services  []string         `json:"services,omitempty"`
	Timeout   string           `json:"timeout"`
	Resources config.Resources `json:"resources,omitempty"`
	Runtime   string           `json:"runtime,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	Exit      int              `json:"exit,omitempty"`
}

// jobFeed is what a job.* event carries to the hub (#367): the names and the hash a person decides on, never the bundle's
// contents or a secret value. The contents stay in jobs.json, for #366 to run and for a later verb to show.
type jobFeed struct {
	Template  string           `json:"template"`
	Image     string           `json:"image"`
	Digest    string           `json:"digest,omitempty"`
	Reference string           `json:"reference,omitempty"`
	Request   string           `json:"request,omitempty"`
	Egress    string           `json:"egress"`
	Timeout   string           `json:"timeout"`
	Resources config.Resources `json:"resources,omitempty"`
	Runtime   string           `json:"runtime,omitempty"`
	Command   []string         `json:"command"`
	Files     []string         `json:"files"`
	Secrets   []string         `json:"secrets,omitempty"`
	Services  []string         `json:"services,omitempty"`
	State     string           `json:"state"`
	Reason    string           `json:"reason,omitempty"`
	// KilledBy is who or what stopped a killed run: timeout, or user:<id> (#367).
	KilledBy string `json:"killed_by,omitempty"`
	// Exit and OutputHash are the end of a run: the command's code, and sha256 of what it wrote (#366).
	Exit       int    `json:"exit,omitempty"`
	OutputHash string `json:"output_hash,omitempty"`
}

// feedOf is a record as an event carries it.
func feedOf(record *jobRecord) jobFeed {
	return jobFeed{Template: record.Template, Image: record.Image, Digest: record.Digest, Reference: record.Reference,
		Request: record.Request, Egress: record.Egress, Timeout: record.Timeout, Resources: record.Resources, Runtime: record.Runtime,
		Command: record.Command, Files: fileNamesOf(record), Secrets: record.Secrets, Services: record.Services, State: record.State,
		Reason: record.Reason, KilledBy: record.KilledBy, Exit: record.Exit}
}

// fileNamesOf is a record's bundle paths, sorted: FileNames, or the keys of Files for a record written before FileNames existed.
func fileNamesOf(record *jobRecord) []string {
	names := record.FileNames
	if len(names) == 0 {
		names = make([]string, 0, len(record.Files))
		for path := range record.Files {
			names = append(names, path)
		}
	}
	out := append([]string{}, names...)
	sort.Strings(out)
	return out
}

// jobMint is what the link sends the proxy's POST /jobs at approval (#422): never a secret value, only names.
type jobMint struct {
	Job      string   `json:"job"`
	Template string   `json:"template"`
	Request  string   `json:"request"`
	Secrets  []string `json:"secrets,omitempty"`
	Services []string `json:"services,omitempty"`
	// Committed is true when a same-actor retry reached a job already approved or past approving: the decision stands, and
	// the link has nothing to mint or commit.
	Committed bool `json:"committed,omitempty"`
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
		if record.Files != nil && jobFinished(record.State) {
			if len(record.FileNames) == 0 {
				record.FileNames = fileNamesOf(record)
			}
			record.Files = nil // an old finished record keeps its file names, not its bundle
			changed = true
		}
		s.jobs.records[record.ID] = record
		s.jobs.order = append(s.jobs.order, record.ID)
	}
	if changed {
		s.saveJobs()
	}
}

// jobFinished reports whether a job will never run again: its bundle is no longer needed.
func jobFinished(state string) bool {
	switch state {
	case jobDenied, jobCancelled, jobDone, jobKilled:
		return true
	}
	return false
}

// jobPastApproving reports whether an approval stood and its record moved on: nothing may revoke its credential on a retry.
func jobPastApproving(state string) bool {
	switch state {
	case jobApproved, jobRunning, jobDone, jobKilled:
		return true
	}
	return false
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
	Secrets   map[string]string `json:"secrets,omitempty"`
	Services  map[string]string `json:"services,omitempty"`
	Image     string            `json:"image"`
	Timeout   string            `json:"timeout"`
	Egress    string            `json:"egress"`
	Resources config.Resources  `json:"resources,omitempty"`
	Runtime   *struct {
		Name string `json:"name"`
	} `json:"runtime,omitempty"`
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
		if record.Agent == agent && (record.State == jobPending || record.State == jobApproving) {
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
	record := &jobRecord{ID: id, Agent: agent, Template: in.Template, Image: template.Image, Egress: template.Egress, Command: in.Command,
		Files: files, FileNames: fileNames, Secrets: secrets, Services: services, Timeout: template.Timeout,
		Resources: effectiveJobResources(template.Resources), Runtime: runtime, State: jobPending, Created: now, Updated: now}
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
	case strings.ContainsFunc(path, unicode.IsControl):
		return "it holds a control character"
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

// checkJobCommand checks the main command. Its first argument is the bundle file that runs, named by a relative path, and egzo
// executes it directly: its shebang picks the interpreter. The other arguments are free-form, shown to the approver and covered by
// the hash. `sh -c "..."` is refused because its first argument is not a bundle file, which keeps what a person reviews in files.
func checkJobCommand(command []string, files map[string]string) error {
	if len(command) == 0 {
		return badRequest("a job needs a main command: the argv to run, such as [\"./deploy.sh\"]")
	}
	if len(command) > maxJobCommandArgs {
		return badRequest("the main command has %d arguments, over the limit of %d", len(command), maxJobCommandArgs)
	}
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
	}
	first := command[0]
	if strings.HasPrefix(first, "-") || strings.HasPrefix(first, "/") {
		return badRequest("the main command is the bundle's file to run, as a relative path such as ./run.sh, not %q: put the "+
			"interpreter in that file's shebang, as in #!/bin/sh", first)
	}
	main := strings.TrimPrefix(first, "./")
	if why := validJobPath(main); why != "" {
		return badRequest("the main command names %q, which is not a path inside the bundle: %s", first, why)
	}
	if _, ok := files[main]; !ok {
		return badRequest("the main command runs %q, which is not a file of the bundle: its first argument is the file egzo runs "+
			"directly, and the interpreter belongs in that file's shebang, as in #!/bin/sh", first)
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
			for name := range allowed {
				names = append(names, name)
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
	Template  string            `json:"template"`
	Image     string            `json:"image"` // the repository at the resolved digest
	Egress    string            `json:"egress"`
	Timeout   string            `json:"timeout"`
	Resources config.Resources  `json:"resources"`
	Runtime   string            `json:"runtime"`
	Command   []string          `json:"command"`
	Files     map[string]string `json:"files"`
	Secrets   []string          `json:"secrets"`
	Services  []string          `json:"services"`
}

func jobHash(record *jobRecord) string {
	secrets, services := append([]string{}, record.Secrets...), append([]string{}, record.Services...)
	sort.Strings(secrets)
	sort.Strings(services)
	image := record.Reference
	if image == "" {
		image = record.Digest // a record written before the reference was kept
	}
	data, err := json.Marshal(jobHashInput{Template: record.Template, Image: image, Egress: record.Egress, Timeout: record.Timeout,
		Resources: record.Resources, Runtime: record.Runtime, Command: record.Command, Files: record.Files, Secrets: secrets, Services: services})
	if err != nil { // only strings, slices and maps of strings: nothing here can fail
		panic("job hash: " + err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// trimJobs keeps at most maxJobs records: the oldest finished ones go first, then the oldest approved ones, which nobody will
// review once 256 newer decisions came. Pending, approving and running records are never dropped. It runs under jobs.mu.
func (s *server) trimJobs() {
	if len(s.jobs.order) <= maxJobs {
		return
	}
	drop := make(map[string]bool, len(s.jobs.order)-maxJobs)
	excess := len(s.jobs.order) - maxJobs
	finished := func(state string) bool {
		return state != jobPending && state != jobApproving && state != jobRunning && state != jobApproved
	}
	for _, want := range []func(string) bool{finished, func(state string) bool { return state == jobApproved }} {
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
		out = append(out, jobSummary{ID: record.ID, Template: record.Template, State: record.State, Created: record.Created,
			Updated: record.Updated, Image: record.Image, Digest: record.Digest, Reference: record.Reference, Request: record.Request,
			Egress: record.Egress, Command: record.Command, Files: fileNamesOf(record), Secrets: record.Secrets, Services: record.Services,
			Timeout: record.Timeout, Resources: record.Resources, Runtime: record.Runtime, Reason: record.Reason, Exit: record.Exit})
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
	record.Files = nil // a cancelled record keeps its file names, not its bundle
	s.saveJobs()
	_, _ = s.events.append(Event{Type: "job.cancelled", Agent: agent, Actor: "agent:" + agent, ID: id, Text: record.Template})
	s.jobs.mu.Unlock()
	s.signalJobs()
	return jobResult{ID: id, State: jobCancelled, Note: "cancelled: no person can approve it now"}, nil
}

// resolveJob takes the digest the link resolved for a request's image, and the repository at it, and computes the hash the approval
// covers. A failure denies the request with the reason, so the agent is told and can fix what it asked.
func (s *server) resolveJob(id, digest, reference, failure string) bool {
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
		record.Files = nil // a finished record keeps its file names, not its bundle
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
	record.Reference = reference
	if record.Reference == "" {
		record.Reference = digest
	}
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
func (s *server) approveJob(id, request, actor string) (jobMint, error) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	record, err := s.decidingJobLocked(id, request, actor)
	if err != nil {
		return jobMint{}, err
	}
	committed := false
	switch record.State {
	case jobApproving:
		if record.Actor != actor {
			return jobMint{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s by %s: a decision is already being carried out",
				id, record.State, record.Actor)}
		}
		// The same person retrying gets the same mint: the link mints again, and the proxy returns the same credential.
	case jobPending:
		record.State, record.Actor, record.Updated = jobApproving, actor, time.Now().UTC()
		s.saveJobs()
	default:
		if jobPastApproving(record.State) {
			if record.Actor != actor {
				return jobMint{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s was approved by another person", id)}
			}
			committed = true // a retry after the decision stood: nothing left to mint or commit
			break
		}
		return jobMint{}, &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: there is nothing to decide", id, record.State)}
	}
	return jobMint{Job: record.ID, Template: record.Template, Request: record.Request, Secrets: record.Secrets, Services: record.Services,
		Committed: committed}, nil
}

// commitJob records that a person approved a request, once the proxy minted the job's credential.
func (s *server) commitJob(id, request, actor string) error {
	s.jobs.mu.Lock()
	record, err := s.decidingJobLocked(id, request, actor)
	if err != nil {
		s.jobs.mu.Unlock()
		return err
	}
	switch {
	case jobPastApproving(record.State):
		if record.Actor == actor {
			s.jobs.mu.Unlock()
			return nil // a retried commit, including one that arrives once the job is already running or finished
		}
		s.jobs.mu.Unlock()
		return &apiError{http.StatusConflict, fmt.Sprintf("job %s was approved by another person", id)}
	case record.State == jobApproving:
		if record.Actor != actor {
			s.jobs.mu.Unlock()
			return &apiError{http.StatusConflict, fmt.Sprintf("job %s is being approved by another person", id)}
		}
	default:
		state := record.State
		s.jobs.mu.Unlock()
		return &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: there is nothing to commit", id, state)}
	}
	record.State, record.Updated = jobApproved, time.Now().UTC()
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.approved", Agent: record.Agent, Actor: actor, ID: id, Text: record.Template, Data: data})
	s.jobs.mu.Unlock()
	s.signalJobs()
	return nil
}

// denyJob records a person's denial with its reason, which goes back to the agent. A decision being carried out cannot be denied.
func (s *server) denyJob(id, request, actor, reason string) error {
	s.jobs.mu.Lock()
	record, err := s.decidingJobLocked(id, request, actor)
	if err != nil {
		s.jobs.mu.Unlock()
		return err
	}
	if record.State == jobDenied {
		s.jobs.mu.Unlock()
		return nil // a retried deny
	}
	if record.State != jobPending {
		state := record.State
		s.jobs.mu.Unlock()
		return &apiError{http.StatusConflict, fmt.Sprintf("job %s is %s: it cannot be denied now", id, state)}
	}
	record.State, record.Actor, record.Reason, record.Updated = jobDenied, actor, clip(strings.TrimSpace(reason), maxJobReason), time.Now().UTC()
	record.Files = nil // a finished record keeps its file names, not its bundle
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.denied", Agent: record.Agent, Actor: actor, ID: id, Text: clip(reason, maxSubject), Data: data})
	copied := *record
	s.jobs.mu.Unlock()
	s.jobDenied(&copied)
	s.signalJobs()
	return nil
}

// failJob denies a request the link could not prepare (the proxy refused to mint it), saying why. It is egzo's own refusal, not a
// person's; it may arrive while the approval is in flight.
func (s *server) failJob(id, reason string) bool {
	s.jobs.mu.Lock()
	record := s.jobs.records[id]
	if record == nil || (record.State != jobPending && record.State != jobApproving) {
		s.jobs.mu.Unlock()
		return false
	}
	record.State, record.Actor, record.Reason, record.Updated = jobDenied, egzoSender, clip(reason, maxJobReason), time.Now().UTC()
	record.Files = nil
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

// approvingJob is one record whose approval is in flight: what the link needs to re-drive its mint and commit on startup.
type approvingJob struct {
	Job     string `json:"job"`
	Request string `json:"request"`
	Actor   string `json:"actor"`
}

// approvingJobs lists the records whose decision is in flight, oldest first. It runs under jobs.mu.
func (s *server) approvingJobs() []approvingJob {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := []approvingJob{}
	for _, id := range s.jobs.order {
		record := s.jobs.records[id]
		if record != nil && record.State == jobApproving {
			out = append(out, approvingJob{Job: record.ID, Request: record.Request, Actor: record.Actor})
		}
	}
	return out
}

// listApprovingJobs answers the link on startup: the jobs whose approval was in flight when the previous link ended, so it can
// re-drive the mint and commit or deny them with a reason.
func (s *server) listApprovingJobs(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.approvingJobs())
}

// jobState is one record's state and actor, as a link checks whether its approval already stood before revoking a credential.
type jobStateReply struct {
	State string `json:"state"`
	Actor string `json:"actor,omitempty"`
}

func (s *server) getJobState(w http.ResponseWriter, r *http.Request) {
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	var answer jobStateReply
	ok := record != nil
	if ok {
		answer = jobStateReply{State: record.State, Actor: record.Actor}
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
		if record != nil && record.State == jobApproved {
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
		if record != nil && record.State == jobRunning {
			out = append(out, record.ID)
		}
	}
	return out
}

// jobRunningList answers the link on startup with the jobs control last knew to be running.
func (s *server) jobRunningList(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.runningJobIDs())
}

// jobRun is the approved request the link runs, with the bundle it read before the job ended (#366). It carries what the proxy
// credential was minted for, so the link can re-mint it after a proxy restart, and the bundle's contents, which control drops once
// the job ends.
type jobRun struct {
	ID        string            `json:"id"`
	Agent     string            `json:"agent"`
	Template  string            `json:"template"`
	Image     string            `json:"image"`
	Digest    string            `json:"digest"`
	Request   string            `json:"request"`
	Egress    string            `json:"egress"`
	Command   []string          `json:"command"`
	Files     map[string]string `json:"files"`
	Secrets   []string          `json:"secrets,omitempty"`
	Services  []string          `json:"services,omitempty"`
	Timeout   string            `json:"timeout"`
	Resources config.Resources  `json:"resources,omitempty"`
	Runtime   string            `json:"runtime,omitempty"`
	Reference string            `json:"reference,omitempty"`
	State     string            `json:"state"`
}

func jobRunOf(record *jobRecord) jobRun {
	files := make(map[string]string, len(record.Files))
	for path, content := range record.Files {
		files[path] = content
	}
	return jobRun{ID: record.ID, Agent: record.Agent, Template: record.Template, Image: record.Image, Digest: record.Digest, Request: record.Request,
		Egress: record.Egress, Command: record.Command, Files: files, Secrets: record.Secrets, Services: record.Services,
		Timeout: record.Timeout, Resources: record.Resources, Runtime: record.Runtime, Reference: record.Reference, State: record.State}
}

// jobRunRecord is the approved job the link runs: its bundle and what the approval covers. Only an approved (or a running) job is
// readable here: a pending one has no decision, and a finished one has no bundle.
func (s *server) jobRunRecord(w http.ResponseWriter, r *http.Request) {
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	var run jobRun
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
	case state != jobApproved && state != jobRunning:
		http.Error(w, fmt.Sprintf("job %s is %s: only an approved job can run", record.ID, state), http.StatusConflict)
	default:
		reply(w, http.StatusOK, run)
	}
}

// jobBundle is what the hub reads for the approval view (#367): the bundle's files, covered by the request hash the person saw.
// Only a pending request with its hash has a bundle to read; a decided or finished one does not.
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
	if record.State != jobPending {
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
	record := s.jobs.records[r.PathValue("id")]
	if record == nil {
		s.jobs.mu.Unlock()
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	if record.State != jobApproved {
		state := record.State
		s.jobs.mu.Unlock()
		http.Error(w, fmt.Sprintf("job %s is %s: it cannot start", record.ID, state), http.StatusConflict)
		return
	}
	record.State, record.Updated = jobRunning, time.Now().UTC()
	s.saveJobs()
	data, _ := json.Marshal(feedOf(record))
	_, _ = s.events.append(Event{Type: "job.running", Agent: record.Agent, Actor: egzoSender, ID: record.ID, Text: record.Template, Data: data})
	s.jobs.mu.Unlock()
	s.signalJobs()
	w.WriteHeader(http.StatusNoContent)
}

// jobEnd is how the link says a job ended: done or killed, the command's exit code, and what it wrote. The output is truncated to
// what a message carries; Hash covers all of it, and the event keeps the hash, never the output.
type jobEnd struct {
	State     string `json:"state"` // done or killed
	Exit      int    `json:"exit"`
	Stdout    string `json:"stdout,omitempty"`
	Stderr    string `json:"stderr,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Error is why the job did not run at all, when it could not (the image, the container, the proxy).
	Error  string `json:"error,omitempty"`
	Reason string `json:"reason,omitempty"` // the timeout, or who killed it
	// KilledBy is timeout or user:<id>; Actor is the older name of the person who killed it.
	KilledBy string `json:"killed_by,omitempty"`
	Actor    string `json:"actor,omitempty"`
}

// jobEnded records the end of a run, tells the agent, and drops the bundle: a finished job keeps its names and its output's hash,
// not the files. A retried end is the same end.
func (s *server) jobEnded(w http.ResponseWriter, r *http.Request) {
	var body jobEnd
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"state": "done"|"killed", "exit": 7, "stdout": ..., "stderr": ..., "hash": ...}`, http.StatusBadRequest)
		return
	}
	if body.State != jobDone && body.State != jobKilled {
		http.Error(w, `state is "done" or "killed"`, http.StatusBadRequest)
		return
	}
	s.jobs.mu.Lock()
	record := s.jobs.records[r.PathValue("id")]
	if record == nil {
		s.jobs.mu.Unlock()
		http.Error(w, "no such job", http.StatusNotFound)
		return
	}
	if record.State != jobRunning && record.State != jobApproved {
		state := record.State
		s.jobs.mu.Unlock()
		http.Error(w, fmt.Sprintf("job %s is %s: it has ended", record.ID, state), http.StatusConflict)
		return
	}
	record.State, record.Exit, record.Updated = body.State, body.Exit, time.Now().UTC()
	record.Reason = clip(strings.TrimSpace(body.Error+" "+body.Reason), maxJobReason)
	record.KilledBy = ""
	if body.State == jobKilled {
		switch {
		case body.KilledBy == "timeout":
			record.KilledBy = "timeout"
		case isUser(body.KilledBy):
			record.KilledBy = body.KilledBy
		case isUser(body.Actor):
			record.KilledBy = body.Actor
		case strings.Contains(strings.ToLower(body.Reason), "timeout"):
			record.KilledBy = "timeout"
		default:
			record.KilledBy = "egzo"
		}
	}
	record.Files = nil
	s.saveJobs()
	feed := feedOf(record)
	feed.OutputHash = body.Hash
	data, _ := json.Marshal(feed)
	_, _ = s.events.append(Event{Type: "job." + body.State, Agent: record.Agent, Actor: egzoSender, ID: record.ID, Text: record.Template, Data: data})
	copied := *record
	s.jobs.mu.Unlock()
	s.jobResult(&copied, body)
	s.signalJobs()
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
	if state != jobRunning {
		http.Error(w, fmt.Sprintf("job %s is %s: only a running job can be killed", r.PathValue("id"), state), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// jobResult tells the agent how its job ended: the exit code, both streams and the hash of the first 8 MB of output. The streams
// are budgeted to fit maxTextSize with the headers and the truncation note, so both reach the agent even when each is at the
// link's per-stream cap.
func (s *server) jobResult(record *jobRecord, end jobEnd) {
	var head strings.Builder
	if end.State == jobKilled {
		switch {
		case record.KilledBy == "timeout":
			if record.Reason != "" {
				fmt.Fprintf(&head, "Your %s job %s was killed: %s. Nothing else runs.\n", record.Template, record.ID, record.Reason)
			} else {
				fmt.Fprintf(&head, "Your %s job %s was killed: timeout. Nothing else runs.\n", record.Template, record.ID)
			}
		case record.KilledBy == "egzo" && record.Reason != "":
			fmt.Fprintf(&head, "Your %s job %s was killed: %s. Nothing else runs.\n", record.Template, record.ID, record.Reason)
		case record.KilledBy != "":
			fmt.Fprintf(&head, "Your %s job %s was killed by %s. Nothing else runs.\n", record.Template, record.ID, record.KilledBy)
		case record.Reason != "":
			fmt.Fprintf(&head, "Your %s job %s was killed: %s.\n", record.Template, record.ID, record.Reason)
		default:
			fmt.Fprintf(&head, "Your %s job %s was killed.\n", record.Template, record.ID)
		}
	} else {
		fmt.Fprintf(&head, "Your %s job %s ended.\n", record.Template, record.ID)
	}
	if end.Error != "" {
		fmt.Fprintf(&head, "It did not run: %s\n", end.Error)
	}
	fmt.Fprintf(&head, "Exit code: %d.\n", end.Exit)
	if end.Hash != "" {
		fmt.Fprintf(&head, "Output sha256: %s.\n", end.Hash)
	}
	const (
		stdoutHead = "\n--- stdout ---\n"
		stderrHead = "\n--- stderr ---\n"
		streamEnd  = "\n"
		outputNote = "\n(The output was too long: each stream is cut to what a message carries; the hash covers the first 8 MB streamed.)\n"
	)
	stdout, stderr := end.Stdout, end.Stderr
	overhead := head.Len() + len(outputNote) // the note may be needed after clipping, so always keep room for it
	if stdout != "" {
		overhead += len(stdoutHead) + len(streamEnd)
	}
	if stderr != "" {
		overhead += len(stderrHead) + len(streamEnd)
	}
	budget := max(0, maxTextSize-overhead)
	clipped := false
	switch {
	case stdout != "" && stderr != "":
		half := budget / 2
		switch {
		case len(stdout) <= half:
			cut := clipText(stderr, budget-len(stdout))
			clipped = cut != stderr
			stderr = cut
		case len(stderr) <= half:
			cut := clipText(stdout, budget-len(stderr))
			clipped = cut != stdout
			stdout = cut
		default:
			out, errOut := clipText(stdout, half), clipText(stderr, budget-half)
			clipped = out != stdout || errOut != stderr
			stdout, stderr = out, errOut
		}
	case stdout != "":
		cut := clipText(stdout, budget)
		clipped = cut != stdout
		stdout = cut
	case stderr != "":
		cut := clipText(stderr, budget)
		clipped = cut != stderr
		stderr = cut
	}
	var text strings.Builder
	text.WriteString(head.String())
	if stdout != "" {
		text.WriteString(stdoutHead)
		text.WriteString(stdout)
		text.WriteString(streamEnd)
	}
	if stderr != "" {
		text.WriteString(stderrHead)
		text.WriteString(stderr)
		text.WriteString(streamEnd)
	}
	if end.Truncated || clipped {
		text.WriteString(outputNote)
	}
	subject := "Job done: " + record.Template
	if end.State == jobKilled {
		subject = "Job killed: " + record.Template
	}
	if end.Error != "" {
		subject = "Job failed: " + record.Template
	}
	final := clipText(text.String(), maxTextSize)
	if _, _, err := s.send(sendRequest{From: egzoSender, To: "agent:" + record.Agent, Subject: clip(subject, maxSubject), Text: final,
		Key: "job:" + record.ID, Notice: noticeJob}); err != nil {
		logger.Error("tell the agent how its job ended", "job", record.ID, "err", err)
	}
}

// clipText shortens a text to at most n bytes, at a rune boundary, counting the ellipsis in n.
func clipText(text string, n int) string {
	if len(text) <= n {
		return text
	}
	if n <= 0 {
		return ""
	}
	const ellipsis = "…"
	if n < len(ellipsis) {
		cut := n
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		return text[:cut]
	}
	cut := n - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + ellipsis
}

// featuresFile is where the features the link has in use are kept, so a control restart keeps refusing a tool the hub cannot approve.
func (s *server) featuresFile() string { return filepath.Join(s.dir, "features.json") }

func (s *server) loadFeatures() {
	data, err := os.ReadFile(s.featuresFile())
	if err != nil {
		return
	}
	var saved struct {
		Features []string `json:"features"`
	}
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	if saved.Features == nil {
		saved.Features = []string{}
	}
	s.featuresMu.Lock()
	s.features, s.featuresKnown = saved.Features, true
	s.featuresMu.Unlock()
}

// putFeatures records the features the link has in use with the hub: { "features": [...] }, empty when no hub has approved the
// project. The link calls it whenever the set changes.
func (s *server) putFeatures(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Features []string `json:"features"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body); err != nil {
		http.Error(w, `expected {"features": [...]}`, http.StatusBadRequest)
		return
	}
	if body.Features == nil {
		body.Features = []string{}
	}
	s.featuresMu.Lock()
	s.features, s.featuresKnown = body.Features, true
	data, _ := json.Marshal(struct {
		Features []string `json:"features"`
	}{body.Features})
	err := writeAtomic(s.featuresFile(), data)
	s.featuresMu.Unlock()
	if err != nil {
		http.Error(w, "write the features: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// linkFeatures is the set of features in use, and whether the link has said anything yet.
func (s *server) linkFeatures() ([]string, bool) {
	s.featuresMu.Lock()
	defer s.featuresMu.Unlock()
	return append([]string{}, s.features...), s.featuresKnown
}

// publishedFeaturesOff is what the project turned off, from the templates `up` published.
func (s *server) publishedFeaturesOff() []string {
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if err != nil {
		return nil
	}
	var published struct {
		FeaturesOff []string `json:"FeaturesOff"`
	}
	if json.Unmarshal(data, &published) != nil {
		return nil
	}
	return published.FeaturesOff
}
