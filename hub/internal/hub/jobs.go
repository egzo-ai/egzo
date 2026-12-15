// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// A job is one bundle of files an agent asks a person to approve, once (#362, #367). The hub hears of the requests and their state
// changes on the events feed as job.* events; it keeps the record (names, command and hash, never the bundle's contents or a secret's
// value), puts a pending request in the inbox of the project's admins and owners, and carries their decisions back to the link as
// approve_job, deny_job and kill_job. The approval view reads the bundle on demand, bound to the request hash the person saw.

// The states of a job.
const (
	JobPending   = "pending"
	JobApproving = "approving" // a decision is being carried out (the link mints the job's proxy credential)
	JobApproved  = "approved"
	JobRunning   = "running"
	JobDone      = "done"
	JobDenied    = "denied"
	JobCancelled = "cancelled"
	JobKilled    = "killed"
)

// ConflictError is returned when a job cannot take a decision now: it is not pending or running, or the hash is not the request's.
// The web answers it with 409 conflict and its message, which is written for the person.
type ConflictError struct{ Text string }

func (e ConflictError) Error() string { return e.Text }

// jobDecisionLimit is how long a decision on a link may take: the link mints a proxy credential for an approval.
const jobDecisionLimit = 60 * time.Second

// canApprove reports whether user may approve, deny or kill a job with role: an enabled person holding admin or owner on the
// project. Agents are never users of the hub, and nobody in an agent's chain can hold a role for it.
func canApprove(user store.User, role rbac.Role) bool {
	return !user.Disabled() && rbac.Can(user.Subject(), role, rbac.ApproveJob, "")
}

// handleJobEvent records one job.* event of the events feed. A field an event does not carry keeps what the hub already knew, so
// a newer link that adds fields to the request stays readable here.
func (h *Hub) handleJobEvent(ctx context.Context, project string, event links.Event) error {
	if event.ID == "" {
		return nil
	}
	at := event.Time
	if at.IsZero() {
		at = time.Now().UTC()
	}
	j := event.Job
	if j == nil {
		j = new(hublink.JobEvent) // keep the state from the event type below
	}
	state := strings.TrimSpace(j.State)
	if state == "" {
		state = strings.TrimPrefix(event.Type, "job.")
	}
	if state == "" {
		return nil
	}
	job := store.Job{ID: event.ID, Project: project, Agent: event.Agent, Template: j.Template, Image: j.Image, Digest: j.Digest,
		Reference: j.Reference, Request: j.Request, Egress: j.Egress, Timeout: j.Timeout, Runtime: j.Runtime, Resources: j.Resources,
		Command: j.Command, Files: j.Files, Secrets: j.Secrets, Services: j.Services, State: state, Reason: j.Reason, Exit: j.Exit,
		OutputHash: j.OutputHash, HasExit: state == JobDone || state == JobKilled, Created: at, Updated: at}
	if state == JobApproved || state == JobDenied || state == JobCancelled {
		job.Actor, job.DecidedAt = event.Actor, at
	}
	if state == JobKilled {
		job.KilledBy, job.KilledAt = j.KilledBy, at
	}
	return h.store.SaveJob(ctx, job)
}

// jobView is a job as the inbox, the list and the approval view show it. Project and ProjectName are set in the inbox (which
// spans projects); Activity and Status are the requesting agent's now.
type JobView struct {
	ID           string           `json:"id"`
	Project      string           `json:"project,omitempty"`
	ProjectName  string           `json:"projectName,omitempty"`
	Agent        string           `json:"agent"`
	Template     string           `json:"template"`
	Image        string           `json:"image"`
	ImageDigest  string           `json:"imageDigest,omitempty"`
	Digest       string           `json:"digest,omitempty"`
	Reference    string           `json:"reference,omitempty"` // the repository at the digest: repo@sha256:...
	Request      string           `json:"request,omitempty"`
	Egress       string           `json:"egress"`
	Timeout      string           `json:"timeout,omitempty"`
	Runtime      string           `json:"runtime,omitempty"`
	Resources    config.Resources `json:"resources,omitempty"`
	Command      []string         `json:"command"`
	Files        []string         `json:"files"`
	Secrets      []string         `json:"secrets,omitempty"`
	Services     []string         `json:"services,omitempty"`
	State        string           `json:"state"`
	Reason       string           `json:"reason,omitempty"`
	Actor        string           `json:"actor,omitempty"`
	ActorName    string           `json:"actorName,omitempty"`
	DecidedAt    *time.Time       `json:"decidedAt,omitempty"`
	KilledBy     string           `json:"killedBy,omitempty"`
	KilledByName string           `json:"killedByName,omitempty"`
	KilledAt     *time.Time       `json:"killedAt,omitempty"`
	Exit         *int             `json:"exit,omitempty"`
	OutputHash   string           `json:"outputHash,omitempty"`
	Created      time.Time        `json:"created"`
	Updated      time.Time        `json:"updated"`
	Activity     string           `json:"activity,omitempty"`
	Status       string           `json:"status,omitempty"`
	CanDecide    bool             `json:"canDecide,omitempty"`
	CanKill      bool             `json:"canKill,omitempty"`
}

// JobDetail is one job with what the approval view adds: the bundle's files (read on demand for a pending job, bound to its hash),
// the descriptions of the secret references and services it asks for, the egress profile's allowed hosts, and the requesting
// agent's recent job requests.
type JobDetail struct {
	JobView
	Bundle              map[string]string   `json:"bundle,omitempty"`
	BundleError         string              `json:"bundleError,omitempty"`
	SpecError           string              `json:"specError,omitempty"`
	SecretDescriptions  map[string]string   `json:"secretDescriptions"`
	ServiceDescriptions map[string]string   `json:"serviceDescriptions"`
	AllowedHosts        []string            `json:"allowedHosts"`
	ServiceHosts        map[string][]string `json:"serviceHosts"`
	RecentJobs          []JobView           `json:"recentJobs"`
}

// jobViewOf builds one job's view for a user holding role on the project.
func (h *Hub) jobViewOf(ctx context.Context, shown links.Project, job store.Job, role rbac.Role) JobView {
	actorName, _ := h.addressName(ctx, job.Actor)
	killedByName, _ := h.addressName(ctx, job.KilledBy)
	imageDigest := job.Reference
	if imageDigest == "" {
		imageDigest = imageRepoDigest(job.Image, job.Digest)
	}
	v := JobView{ID: job.ID, Agent: job.Agent, Template: job.Template, Image: job.Image, Digest: job.Digest, Reference: job.Reference,
		Request: job.Request, ImageDigest: imageDigest, Egress: job.Egress, Timeout: job.Timeout, Runtime: job.Runtime, Resources: effectiveJobResources(job.Resources),
		Command: job.Command, Files: job.Files, Secrets: job.Secrets, Services: job.Services, State: job.State, Reason: job.Reason,
		Actor: job.Actor, ActorName: actorName, OutputHash: job.OutputHash, Created: job.Created, Updated: job.Updated,
		KilledBy: job.KilledBy, KilledByName: killedByName}
	if v.Command == nil {
		v.Command = []string{}
	}
	if v.Files == nil {
		v.Files = []string{}
	}
	if !job.DecidedAt.IsZero() {
		at := job.DecidedAt
		v.DecidedAt = &at
	}
	if !job.KilledAt.IsZero() {
		at := job.KilledAt
		v.KilledAt = &at
	}
	if job.HasExit {
		exit := job.Exit
		v.Exit = &exit
	}
	if i := slices.IndexFunc(shown.Agents, func(a links.Agent) bool { return a.Name == job.Agent }); i >= 0 {
		v.Activity, v.Status = shown.Agents[i].Activity, shown.Agents[i].Status
	}
	v.CanDecide = rbac.Can(rbac.Subject{}, role, rbac.ApproveJob, "") && job.State == JobPending
	v.CanKill = rbac.Can(rbac.Subject{}, role, rbac.ApproveJob, "") && job.State == JobRunning
	return v
}

// imageRepoDigest is the image as an approver reads it: its repository at the digest the role request resolved to.
func imageRepoDigest(image, digest string) string {
	if digest == "" {
		return image
	}
	repo := image
	if i := strings.Index(repo, "@"); i >= 0 {
		repo = repo[:i]
	}
	if slash := strings.LastIndex(repo, "/"); true {
		if colon := strings.LastIndex(repo, ":"); colon > slash {
			repo = repo[:colon]
		}
	}
	if repo == "" {
		return digest
	}
	return repo + "@" + digest
}

// jobWaits lists the pending job approvals for the projects on which user is an admin or an owner: what waits in their inbox.
func (h *Hub) jobWaits(ctx context.Context, user store.User) ([]InboxItem, error) {
	if user.Disabled() {
		return nil, nil
	}
	grants, err := h.store.GrantsOf(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	roles := map[string]rbac.Role{}
	for _, g := range grants {
		roles[g.Project] = g.Role
	}
	regs, err := h.store.ApprovedProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := []InboxItem{}
	for _, reg := range regs {
		role, ok := roles[reg.ID]
		if !ok || !canApprove(user, role) {
			continue
		}
		if h.seenProject(ctx, user, reg.ID) == nil {
			continue
		}
		jobs, err := h.store.PendingJobsOf(ctx, reg.ID)
		if err != nil {
			return nil, err
		}
		if len(jobs) == 0 {
			continue
		}
		shown, _ := h.overlay(reg, h.heldOf(reg))
		for _, job := range jobs {
			view := h.jobViewOf(ctx, shown, job, role)
			view.Project, view.ProjectName = reg.ID, reg.Name
			subject := "Job approval: " + job.Template
			out = append(out, InboxItem{ID: job.ID, Project: reg.ID, ProjectName: reg.Name, Agent: job.Agent, Activity: view.Activity,
				Status: view.Status, Kind: "job", Subject: subject, Text: strings.Join(view.Command, " "), Time: job.Created, Job: &view})
		}
	}
	return out, nil
}

// ApproveJob carries one admin's or owner's approval of a pending job request to the project. The link mints the job's proxy
// credential and control records the decision; the hub records it with who, when and the request hash, and audits it.
func (h *Hub) ApproveJob(ctx context.Context, user store.User, project, id, request string) error {
	role, err := h.access(ctx, user, project)
	if err != nil {
		return err
	}
	audit := store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "job.approve", Project: project}
	refuse := func(err error, why string) error {
		audit.Detail = "refused: " + why
		h.record(ctx, audit)
		return err
	}
	job, err := h.store.JobByID(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	audit.Agent = job.Agent
	if !canApprove(user, role) {
		return refuse(ErrForbidden, fmt.Sprintf("%s needs more than %s", rbac.ApproveJob, role))
	}
	if job.State != JobPending {
		return refuse(ConflictError{Text: fmt.Sprintf("Job %s is %s: only a pending request can be approved.", id, job.State)}, "the job is "+job.State)
	}
	if request == "" || request != job.Request {
		return refuse(ConflictError{Text: "The job request is not the one you saw: its hash differs."}, "the request hash does not match")
	}
	err = h.call(ctx, project, func(ctx context.Context, e links.Engine) error {
		jobCtx, cancel := context.WithTimeout(ctx, jobDecisionLimit)
		defer cancel()
		return e.ApproveJob(jobCtx, id, request, rbac.Actor(user.ID))
	})
	if err != nil {
		return refuse(err, err.Error())
	}
	now := time.Now().UTC()
	if _, err := h.store.DecideJob(ctx, project, id, JobApproved, rbac.Actor(user.ID), "", now); err != nil {
		return err
	}
	audit.Detail = fmt.Sprintf("%s (%s), request %s", job.Template, id, request)
	audit.Allowed = true
	h.record(ctx, audit)
	return nil
}

// DenyJob carries one admin's or owner's denial of a pending job request, with an optional reason that reaches the agent. The hub
// records the decision with who, when and the request hash, and audits it.
func (h *Hub) DenyJob(ctx context.Context, user store.User, project, id, request, reason string) error {
	role, err := h.access(ctx, user, project)
	if err != nil {
		return err
	}
	audit := store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "job.deny", Project: project}
	refuse := func(err error, why string) error {
		audit.Detail = "refused: " + why
		h.record(ctx, audit)
		return err
	}
	job, err := h.store.JobByID(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	audit.Agent = job.Agent
	if !canApprove(user, role) {
		return refuse(ErrForbidden, fmt.Sprintf("%s needs more than %s", rbac.ApproveJob, role))
	}
	if job.State != JobPending {
		return refuse(ConflictError{Text: fmt.Sprintf("Job %s is %s: only a pending request can be denied.", id, job.State)}, "the job is "+job.State)
	}
	if request == "" || request != job.Request {
		return refuse(ConflictError{Text: "The job request is not the one you saw: its hash differs."}, "the request hash does not match")
	}
	reason = termsafe.Truncate(strings.TrimSpace(reason), 1024)
	err = h.call(ctx, project, func(ctx context.Context, e links.Engine) error {
		jobCtx, cancel := context.WithTimeout(ctx, jobDecisionLimit)
		defer cancel()
		return e.DenyJob(jobCtx, id, request, rbac.Actor(user.ID), reason)
	})
	if err != nil {
		return refuse(err, err.Error())
	}
	now := time.Now().UTC()
	if _, err := h.store.DecideJob(ctx, project, id, JobDenied, rbac.Actor(user.ID), reason, now); err != nil {
		return err
	}
	audit.Detail = fmt.Sprintf("%s (%s), request %s", job.Template, id, request)
	if reason != "" {
		audit.Detail += ": " + reason
	}
	audit.Allowed = true
	h.record(ctx, audit)
	return nil
}

// KillJob stops a running job for a project admin or owner: the link checks with control that it is running and the hash is the
// request's, then kills the container. Who asked and when is in the audit log, with the request hash.
func (h *Hub) KillJob(ctx context.Context, user store.User, project, id, request string) error {
	role, err := h.access(ctx, user, project)
	if err != nil {
		return err
	}
	audit := store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "job.kill", Project: project}
	refuse := func(err error, why string) error {
		audit.Detail = "refused: " + why
		h.record(ctx, audit)
		return err
	}
	job, err := h.store.JobByID(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	audit.Agent = job.Agent
	if !canApprove(user, role) {
		return refuse(ErrForbidden, fmt.Sprintf("%s needs more than %s", rbac.ApproveJob, role))
	}
	if job.State != JobRunning {
		return refuse(ConflictError{Text: fmt.Sprintf("Job %s is %s: only a running job can be killed.", id, job.State)}, "the job is "+job.State)
	}
	if request == "" || request != job.Request {
		return refuse(ConflictError{Text: "The job request is not the one you saw: its hash differs."}, "the request hash does not match")
	}
	err = h.call(ctx, project, func(ctx context.Context, e links.Engine) error {
		jobCtx, cancel := context.WithTimeout(ctx, jobDecisionLimit)
		defer cancel()
		return e.KillJob(jobCtx, id, request, rbac.Actor(user.ID))
	})
	if err != nil {
		return refuse(err, err.Error())
	}
	if err := h.store.RecordJobKill(ctx, project, id, rbac.Actor(user.ID), time.Now().UTC()); err != nil {
		h.log.Error("the job kill was not recorded", "project", project, "job", id, "actor", rbac.Actor(user.ID), "err", err)
	}
	audit.Detail = fmt.Sprintf("%s (%s), request %s", job.Template, id, request)
	audit.Allowed = true
	h.record(ctx, audit)
	return nil
}

// Jobs lists a project's job requests, newest first, for its admins and owners.
func (h *Hub) Jobs(ctx context.Context, user store.User, project string) ([]JobView, error) {
	role, err := h.access(ctx, user, project)
	if err != nil {
		return nil, err
	}
	if !canApprove(user, role) {
		h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "job.list", Project: project,
			Detail: fmt.Sprintf("refused: %s needs more than %s", rbac.ApproveJob, role)})
		return nil, ErrForbidden
	}
	reg, err := h.store.Registration(ctx, project)
	if err != nil {
		return nil, err
	}
	shown, _ := h.overlay(reg, h.heldOf(reg))
	jobs, err := h.store.JobsOf(ctx, project, 100)
	if err != nil {
		return nil, err
	}
	out := make([]JobView, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, h.jobViewOf(ctx, shown, job, role))
	}
	return out, nil
}

// Job reads one job with what its approval view shows: the bundle's files for a pending job, read over the link and covered by
// the request hash, the secret and service descriptions and egress hosts from the project's spec snapshot, and the requesting
// agent's recent job requests.
func (h *Hub) Job(ctx context.Context, user store.User, project, id string) (JobDetail, error) {
	role, err := h.access(ctx, user, project)
	if err != nil {
		return JobDetail{}, err
	}
	if !canApprove(user, role) {
		h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "job.view", Project: project,
			Detail: fmt.Sprintf("refused: %s needs more than %s", rbac.ApproveJob, role)})
		return JobDetail{}, ErrForbidden
	}
	reg, err := h.store.Registration(ctx, project)
	if err != nil {
		return JobDetail{}, err
	}
	job, err := h.store.JobByID(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return JobDetail{}, ErrNotFound
	} else if err != nil {
		return JobDetail{}, err
	}
	shown, _ := h.overlay(reg, h.heldOf(reg))
	detail := JobDetail{JobView: h.jobViewOf(ctx, shown, job, role), SecretDescriptions: map[string]string{},
		ServiceDescriptions: map[string]string{}, AllowedHosts: []string{}, ServiceHosts: map[string][]string{}, RecentJobs: []JobView{}}

	recent, err := h.store.JobsOfAgent(ctx, project, job.Agent, 10)
	if err != nil {
		return JobDetail{}, err
	}
	for _, r := range recent {
		detail.RecentJobs = append(detail.RecentJobs, h.jobViewOf(ctx, shown, r, role))
	}

	if err := h.readJobSpec(ctx, project, job, &detail); err != nil {
		detail.SpecError = err.Error()
	}

	if job.State == JobPending && job.Request != "" {
		readCtx, cancel := context.WithTimeout(ctx, readLimit)
		defer cancel()
		var bundle links.JobBundle
		err := h.call(readCtx, project, func(ctx context.Context, e links.Engine) error {
			var err error
			bundle, err = e.JobBundle(ctx, job.ID, job.Request)
			return err
		})
		if err != nil {
			detail.BundleError = err.Error()
		} else if bundle.ID != job.ID || bundle.Request != job.Request {
			detail.BundleError = fmt.Sprintf("the link returned a bundle for job %q and request %q, not this request", bundle.ID, bundle.Request)
		} else {
			detail.Bundle = bundle.Files
		}
	}
	return detail, nil
}

// jobSpecSnapshot is the part of the project's spec snapshot the approval view reads: each job template's allowlists with their
// descriptions, and each egress profile's hosts: its allow list, its SSH servers and its services' hosts.
type jobSpecSnapshot struct {
	Config struct {
		Jobs map[string]struct {
			Secrets  map[string]string `yaml:"secrets"`
			Services map[string]string `yaml:"services"`
		} `yaml:"jobs"`
		Egress map[string]struct {
			Allow []string `yaml:"allow"`
			SSH   map[string]struct {
				Host string `yaml:"host"`
			} `yaml:"ssh"`
			Services map[string]struct {
				Hosts []string `yaml:"hosts"`
			} `yaml:"services"`
		} `yaml:"egress"`
	} `yaml:"config"`
}

// readJobSpec fills the descriptions and hosts of a job from the project's spec snapshot. A snapshot older than the jobs feature, or
// one the link did not answer, leaves them empty; the view says why when the link failed.
func (h *Hub) readJobSpec(ctx context.Context, project string, job store.Job, detail *JobDetail) error {
	readCtx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	var spec []byte
	err := h.call(readCtx, project, func(ctx context.Context, e links.Engine) error {
		var err error
		spec, err = e.Spec(ctx)
		return err
	})
	if err != nil {
		return err
	}
	var snap jobSpecSnapshot
	if err := yaml.Unmarshal(spec, &snap); err != nil {
		return fmt.Errorf("the project's spec cannot be read: %w", err)
	}
	if t, ok := snap.Config.Jobs[job.Template]; ok {
		for _, ref := range job.Secrets {
			if d, ok := t.Secrets[ref]; ok {
				detail.SecretDescriptions[ref] = d
			}
		}
		for _, name := range job.Services {
			if d, ok := t.Services[name]; ok {
				detail.ServiceDescriptions[name] = d
			}
		}
	}
	if profile, ok := snap.Config.Egress[job.Egress]; ok {
		addHost := func(host string) {
			if host != "" && !slices.Contains(detail.AllowedHosts, host) {
				detail.AllowedHosts = append(detail.AllowedHosts, host)
			}
		}
		for _, host := range profile.Allow {
			addHost(host)
		}
		for _, name := range slices.Sorted(maps.Keys(profile.SSH)) {
			addHost(profile.SSH[name].Host)
		}
		for _, name := range slices.Sorted(maps.Keys(profile.Services)) {
			for _, host := range profile.Services[name].Hosts {
				if host == "" {
					continue
				}
				addHost(host)
				if !slices.Contains(detail.ServiceHosts[name], host) {
					detail.ServiceHosts[name] = append(detail.ServiceHosts[name], host)
				}
			}
		}
	}
	return nil
}
