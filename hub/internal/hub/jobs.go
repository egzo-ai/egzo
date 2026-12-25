// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/egzo-ai/egzo/internal/access"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// A job is one bundle of files an agent asks a person to approve, once (#362, #367, #463). The hub hears of the requests and their
// state changes on the events feed as job.* events; it keeps the record: the description, any denial reason, the bundle (verified
// against the request hash before stored), the decision and the clipped output (checked against the output hash when not clipped).
// A job's output is shown
// only to the project's admins and owners, never in a notification, inbox preview or a feed other roles read. It puts a pending
// request in the inbox of the project's admins and owners, and carries their decisions back to the link as approve_job, deny_job
// and kill_job.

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

// handleJobEvent records one job.* event of the events feed. Every job.* event carries a full snapshot of the request, so the
// store keeps only the hub's own fields (created_at, decided_at, killed_at) across updates.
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
	description := j.Description
	deniedReason := j.DeniedReason
	reason := j.Reason
	if state == hublink.JobDenied {
		reason = ""
	}
	job := store.Job{ID: event.ID, Project: project, AgentID: event.AgentID, Template: j.Template, Image: j.Image, Digest: j.Digest,
		Reference: j.Reference, Request: j.Request, Egress: j.Egress, Timeout: j.Timeout, Runtime: j.Runtime, Resources: j.Resources,
		Command: j.Command, Files: j.Files, Secrets: j.Secrets, Services: j.Services, State: state, Reason: reason, DeniedReason: deniedReason,
		Description: description, Exit: j.Exit, OutputHash: j.OutputHash, HasExit: state == hublink.JobDone || state == hublink.JobKilled,
		Created: at, Updated: at}
	// A job.request carries the bundle, which cleanJobEvent keeps only when it matches the request hash.
	if state == hublink.JobPending {
		job.Bundle = maps.Clone(j.Bundle)
		if len(job.Bundle) == 0 {
			h.log.Warn("a job request's files could not be verified against its request hash; it cannot be approved", "project", project, "job", job.ID)
		}
	}
	if state == hublink.JobDone || state == hublink.JobKilled {
		if out, ok := verifiedJobOutput(*j); ok {
			job.Stdout, job.Stderr, job.Output = j.Stdout, j.Stderr, out
			job.OutputClipped = j.OutputClipped
		} else {
			h.log.Warn("a job's output does not match its output hash; not kept", "project", project, "job", job.ID)
		}
	}
	if state == hublink.JobApproved || state == hublink.JobDenied || state == hublink.JobCancelled {
		job.Actor, job.DecidedAt = event.Actor, at
	}
	if state == hublink.JobKilled {
		job.KilledBy, job.KilledAt = j.KilledBy, at
	}
	wasPending := false
	if previous, err := h.store.JobByID(ctx, project, job.ID); err == nil {
		wasPending = previous.State == hublink.JobPending || previous.State == hublink.JobApproving
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err := h.store.SaveJob(ctx, job); err != nil {
		return err
	}
	if state == hublink.JobPending && !wasPending {
		detail := fmt.Sprintf("%s (%s), request %s", job.Template, job.ID, job.Request)
		if description != "" {
			detail += ": " + description
		}
		h.record(ctx, store.AuditEntry{Actor: event.Actor, Action: "job.request", Project: project, AgentID: event.AgentID, Detail: detail, Allowed: true})
		h.notifyProjectApprovers(ctx, project)
	}
	return nil
}

// verifiedJobOutput checks the link's clipped job output against the output hash when it was not clipped. It returns the combined
// output in engine order and false when an unclipped output's hash differs.
func verifiedJobOutput(j hublink.JobEvent) (string, bool) {
	output := j.Output
	if j.OutputHash == "" || j.OutputClipped {
		return output, true
	}
	sum := sha256.Sum256([]byte(output))
	if hex.EncodeToString(sum[:]) != j.OutputHash {
		return "", false
	}
	return output, true
}

// jobView is a job as the inbox, the list and the approval view show it. Project and ProjectName are set in the inbox (which
// spans projects); Activity and Status are the requesting agent's now.
type JobView struct {
	ID           string           `json:"id"`
	Project      string           `json:"project,omitempty"`
	ProjectName  string           `json:"projectName,omitempty"`
	Agent        string           `json:"agent"`     // the id of the agent that asked
	AgentName    string           `json:"agentName"` // its name
	Template     string           `json:"template"`
	Image        string           `json:"image"`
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
	Reason       string           `json:"reason,omitempty"` // non-denial end reason: a killed run's timeout/killer, or why a done job did not run
	DeniedReason string           `json:"deniedReason,omitempty"`
	// Description is the agent's description of what the job does and why.
	Description  string     `json:"description,omitempty"`
	Actor        string     `json:"actor,omitempty"`
	ActorName    string     `json:"actorName,omitempty"`
	DecidedAt    *time.Time `json:"decidedAt,omitempty"`
	KilledBy     string     `json:"killedBy,omitempty"`
	KilledByName string     `json:"killedByName,omitempty"`
	KilledAt     *time.Time `json:"killedAt,omitempty"`
	Exit         *int       `json:"exit,omitempty"`
	OutputHash   string     `json:"outputHash,omitempty"`
	Created      time.Time  `json:"created"`
	Updated      time.Time  `json:"updated"`
	Activity     string     `json:"activity,omitempty"`
	Status       string     `json:"status,omitempty"`
	CanDecide    bool       `json:"canDecide,omitempty"`
	CanKill      bool       `json:"canKill,omitempty"`
}

// JobDetail is one job with what the approval view adds: the bundle's files, the descriptions of the secret references and
// services it asks for, the egress profile's allowed hosts, and the requesting agent's recent job requests.
type JobDetail struct {
	JobView
	Bundle              map[string]string   `json:"bundle,omitempty"`
	SpecError           string              `json:"specError,omitempty"`
	SecretDescriptions  map[string]string   `json:"secretDescriptions"`
	ServiceDescriptions map[string]string   `json:"serviceDescriptions"`
	AllowedHosts        []string            `json:"allowedHosts"`
	ServiceHosts        map[string][]string `json:"serviceHosts"`
	// SSHServers are the ssh servers of the job's egress profile: the name the job values as its Host (ssh <name>), and the
	// account@host and port the proxy reaches, so an approver sees them like the profile's hosts.
	SSHServers []SSHServerView `json:"sshServers"`
	// Stdout, Stderr and Output are the clipped output the link kept for the hub: the two streams separately, and both in the
	// engine's order. OutputClipped says a stream was cut past its limit; OutputHash covers all of the output. Only this
	// admin/owner view carries them, and a job can print a secret into them.
	Stdout        string    `json:"stdout,omitempty"`
	Stderr        string    `json:"stderr,omitempty"`
	Output        string    `json:"output,omitempty"`
	OutputClipped bool      `json:"outputClipped"`
	RecentJobs    []JobView `json:"recentJobs"`
}

// SSHServerView is one ssh server of a job's egress profile as the approval view shows it: no key, no pinned host key.
type SSHServerView struct {
	Name string `json:"name"`
	User string `json:"user"`
	Host string `json:"host"`
	Port int    `json:"port,omitempty"`
}

// jobViewOf builds one job's view for a user holding role on the project.
func (h *Hub) jobViewOf(ctx context.Context, shown links.Project, job store.Job, role rbac.Role) JobView {
	actorName := h.addressName(ctx, job.Project, job.Actor)
	killedByName := h.addressName(ctx, job.Project, job.KilledBy)
	v := JobView{ID: job.ID, Agent: job.AgentID, AgentName: h.agentName(ctx, job.Project, job.AgentID), Template: job.Template, Image: job.Image, Digest: job.Digest, Reference: job.Reference,
		Request: job.Request, Egress: job.Egress, Timeout: job.Timeout, Runtime: job.Runtime, Resources: effectiveJobResources(job.Resources),
		Command: job.Command, Files: job.Files, Secrets: job.Secrets, Services: job.Services, State: job.State, Reason: job.Reason,
		DeniedReason: job.DeniedReason, Description: job.Description, Actor: job.Actor, ActorName: actorName, OutputHash: job.OutputHash,
		Created: job.Created, Updated: job.Updated,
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
	if i := slices.IndexFunc(shown.Agents, func(a links.Agent) bool { return a.ID == job.AgentID }); i >= 0 {
		v.Activity, v.Status = shown.Agents[i].Activity, shown.Agents[i].Status
	}
	v.CanDecide = rbac.Can(rbac.Subject{}, role, rbac.ApproveJob, "") && job.State == hublink.JobPending
	v.CanKill = rbac.Can(rbac.Subject{}, role, rbac.ApproveJob, "") && job.State == hublink.JobRunning
	return v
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
			out = append(out, InboxItem{ID: job.ID, Project: reg.ID, ProjectName: reg.Name, Agent: job.AgentID, AgentName: view.AgentName, Activity: view.Activity,
				Status: view.Status, Kind: "job", Subject: subject, Text: strings.Join(view.Command, " "), Time: job.Created, Job: &view})
		}
	}
	return out, nil
}

// jobAction checks user's right and the job's state and hash, and runs do on the link; it audits the refusal or leaves the
// success entry for the caller to record once its own change is made.
func (h *Hub) jobAction(ctx context.Context, user store.User, project, id, request, action, want string,
	do func(context.Context, links.Engine) error) (store.Job, *store.AuditEntry, error) {
	role, err := h.access(ctx, user, project)
	if err != nil {
		return store.Job{}, nil, err
	}
	audit := &store.AuditEntry{Actor: rbac.Actor(user.ID), Action: action, Project: project}
	refuse := func(err error, why string) error {
		audit.Detail = "refused: " + why
		h.record(ctx, *audit)
		return err
	}
	job, err := h.store.JobByID(ctx, project, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Job{}, nil, ErrNotFound
	} else if err != nil {
		return store.Job{}, nil, err
	}
	audit.AgentID = job.AgentID
	if !canApprove(user, role) {
		return store.Job{}, nil, refuse(ErrForbidden, fmt.Sprintf("%s needs more than %s", rbac.ApproveJob, role))
	}
	if job.State != want {
		what := "only a pending request can be approved."
		if want == hublink.JobRunning {
			what = "only a running job can be killed."
		} else if action == "job.deny" {
			what = "only a pending request can be denied."
		}
		return store.Job{}, nil, refuse(ConflictError{Text: fmt.Sprintf("Job %s is %s: %s", id, job.State, what)}, "the job is "+job.State)
	}
	if request == "" || request != job.Request {
		return store.Job{}, nil, refuse(ConflictError{Text: "The job request is not the one you saw: its hash differs."}, "the request hash does not match")
	}
	if action == "job.approve" && len(job.Bundle) == 0 {
		return store.Job{}, nil, refuse(ConflictError{Text: "The hub could not verify this job's files, so it cannot be approved. Deny it and " +
			"have the agent ask again. If the project runs a newer egzo, upgrade the hub first."}, "the job's files are not verified")
	}
	err = h.call(ctx, project, func(ctx context.Context, e links.Engine) error {
		jobCtx, cancel := context.WithTimeout(ctx, jobDecisionLimit)
		defer cancel()
		return do(jobCtx, e)
	})
	if err != nil {
		return store.Job{}, nil, refuse(err, err.Error())
	}
	audit.Detail = fmt.Sprintf("%s (%s), request %s", job.Template, id, request)
	audit.Allowed = true
	return job, audit, nil
}

// ApproveJob carries one admin's or owner's approval of a pending job request to the project. The link mints the job's proxy
// credential and control records the decision; the hub records it with who, when and the request hash, and audits it.
func (h *Hub) ApproveJob(ctx context.Context, user store.User, project, id, request string) error {
	_, audit, err := h.jobAction(ctx, user, project, id, request, "job.approve", hublink.JobPending,
		func(ctx context.Context, e links.Engine) error {
			return e.ApproveJob(ctx, id, request, rbac.Actor(user.ID))
		})
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if _, err := h.store.DecideJob(ctx, project, id, hublink.JobApproved, rbac.Actor(user.ID), "", now); err != nil {
		return err
	}
	h.record(ctx, *audit)
	return nil
}

// DenyJob carries one admin's or owner's denial of a pending job request, with an optional reason that reaches the agent. The hub
// records the decision with who, when and the request hash, and audits it.
func (h *Hub) DenyJob(ctx context.Context, user store.User, project, id, request, reason string) error {
	reason = termsafe.Truncate(strings.TrimSpace(reason), hublink.MaxJobReason)
	_, audit, err := h.jobAction(ctx, user, project, id, request, "job.deny", hublink.JobPending,
		func(ctx context.Context, e links.Engine) error {
			return e.DenyJob(ctx, id, request, rbac.Actor(user.ID), reason)
		})
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if _, err := h.store.DecideJob(ctx, project, id, hublink.JobDenied, rbac.Actor(user.ID), reason, now); err != nil {
		return err
	}
	if reason != "" {
		audit.Detail += ": " + reason
	}
	h.record(ctx, *audit)
	return nil
}

// KillJob stops a running job for a project admin or owner: the link checks with control that it is running and the hash is the
// request's, then kills the container. Who asked and when is in the audit log, with the request hash.
func (h *Hub) KillJob(ctx context.Context, user store.User, project, id, request string) error {
	_, audit, err := h.jobAction(ctx, user, project, id, request, "job.kill", hublink.JobRunning,
		func(ctx context.Context, e links.Engine) error {
			return e.KillJob(ctx, id, request, rbac.Actor(user.ID))
		})
	if err != nil {
		return err
	}
	if err := h.store.RecordJobKill(ctx, project, id, rbac.Actor(user.ID), time.Now().UTC()); err != nil {
		h.log.Error("the job kill was not recorded", "project", project, "job", id, "actor", rbac.Actor(user.ID), "err", err)
	}
	h.record(ctx, *audit)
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

// Job reads one job with what its approval view and audit page show: the bundle's files kept with the record, the description,
// denial reason and clipped output for admins and owners, the secret and service descriptions and egress hosts from the project's
// spec snapshot, and the requesting agent's recent job requests.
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
		ServiceDescriptions: map[string]string{}, AllowedHosts: []string{}, ServiceHosts: map[string][]string{}, SSHServers: []SSHServerView{}, RecentJobs: []JobView{},
		Stdout: job.Stdout, Stderr: job.Stderr, Output: job.Output, OutputClipped: job.OutputClipped}
	if len(job.Bundle) > 0 {
		detail.Bundle = maps.Clone(job.Bundle)
	}

	recent, err := h.store.JobsOfAgent(ctx, project, job.AgentID, 10)
	if err != nil {
		return JobDetail{}, err
	}
	for _, r := range recent {
		detail.RecentJobs = append(detail.RecentJobs, h.jobViewOf(ctx, shown, r, role))
	}

	if err := h.readJobSpec(ctx, project, job, &detail); err != nil {
		detail.SpecError = err.Error()
	}

	return detail, nil
}

// jobSpecSnapshot is the part of the project's spec snapshot the approval view reads: each job template's allowlists with their
// descriptions, and each resolved egress profile, described by the same access functions as the job template view an agent
// sees so the approver and the agent cannot disagree on what the job may reach.
type jobSpecSnapshot struct {
	Config struct {
		Jobs map[string]struct {
			Secrets  map[string]string `yaml:"secrets"`
			Services map[string]string `yaml:"services"`
		} `yaml:"jobs"`
		Egress map[string]*config.ResolvedProfile `yaml:"egress"`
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
		view := access.Of(job.Egress, profile)
		detail.AllowedHosts, detail.ServiceHosts = access.ReachableHosts(view, profile)
		for _, server := range config.SSHSummaries(profile) {
			detail.SSHServers = append(detail.SSHServers, SSHServerView{Name: server.Name, User: server.User, Host: server.Host, Port: server.Port})
		}
	}
	return nil
}
