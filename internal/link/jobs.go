// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/proxy"
	"github.com/egzo-ai/egzo/internal/stack"
)

// A job request (#362, #364) is made by an agent to the control sidecar, which checks it. The link does the two things control
// cannot: it resolves the job template's image tag to a digest with the engine, and it mints the job's proxy credential when a
// person approves the request (#365/#422). The approval itself is the hub's: the decision verbs approve_job and deny_job come
// down the link's control stream, and the job's request and state changes reach the hub as job.* events on the events feed.

// followJobs resolves the images of the job requests control holds, until ctx ends. It needs no hub connection: control's
// records are on its own volume, and the events feed carries the result to the hub.
func (l *Link) followJobs(ctx context.Context) {
	engine, project := l.options.Engine, l.options.Project
	_ = retry(ctx, func() error { return nil }, func() error {
		l.pushFeatures(ctx) // the control sidecar may be new: it must know what the hub can decide before it takes a request
		// A link that starts (or a control sidecar that came back) finds any approval that was in flight when the previous
		// link ended, and re-drives it or denies it with a reason.
		recover, stopRecover := context.WithTimeout(ctx, 30*time.Second)
		if err := engine.RecoverApprovingJobs(recover, project); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "recover jobs whose approval was in flight: %v\n", err)
		}
		stopRecover()
		// A job control still calls running belonged to a link that died mid-run: kill what it left and end it as killed.
		l.recoverRunningJobs(ctx)
		l.startApprovedJobs(ctx)
		err := engine.FollowUnresolvedJobs(ctx, project, func(job hublink.JobImage) {
			digest, resolveErr := stack.ResolveImageDigest(ctx, engine.Client(), job.Image)
			reference := ""
			if resolveErr == nil {
				reference, resolveErr = stack.ImageAtDigest(job.Image, digest)
			}
			failure := ""
			if resolveErr != nil {
				failure = resolveErr.Error()
			}
			if err := engine.JobResolved(ctx, project, job.Job, digest, reference, failure); err != nil && ctx.Err() == nil &&
				!strings.Contains(err.Error(), "not a job waiting for its image") {
				fmt.Fprintf(os.Stderr, "resolve job %s's image: %v\n", job.Job, err)
			}
		})
		if err != nil && ctx.Err() == nil && !errors.Is(err, hublink.ErrStreamEnded) {
			fmt.Fprintf(os.Stderr, "follow the jobs to prepare: %v\n", err)
		}
		return nil
	})
}

// FollowUnresolvedJobs follows the jobs awaiting their image's digest, one JSON line each: {"job", "image"}.
func (d *Engine) FollowUnresolvedJobs(ctx context.Context, project string, on func(hublink.JobImage)) error {
	return d.followControl(ctx, project, "/v1/jobs/unresolved", func(line []byte) {
		var job hublink.JobImage
		if json.Unmarshal(line, &job) == nil && job.Job != "" && job.Image != "" {
			on(job)
		}
	})
}

// JobResolved tells the control sidecar which digest a request's image stands for, and the repository at it, or why there is none.
func (d *Engine) JobResolved(ctx context.Context, project, job, digest, reference, failure string) error {
	body, _ := json.Marshal(map[string]string{"digest": digest, "reference": reference, "error": failure})
	_, err := d.control(ctx, project, "PUT", "/v1/jobs/"+url.PathEscape(job)+"/resolved", body)
	return err
}

// ApproveJob carries one of the hub's users approving a job: control checks the hash and marks the decision in flight, the link
// mints the job's proxy credential (#422), and control records the decision only once the mint succeeded. Every step is
// idempotent and retried until a definite answer: a transport error never revokes a credential that may stand, and a definite
// refusal of the commit revokes it and denies the record, so a person's retry (or the link's recovery on startup) can decide
// it cleanly.
func (d *Engine) ApproveJob(ctx context.Context, project, job, request, actor string) error {
	decision, _ := json.Marshal(map[string]string{"request": request, "actor": actor})
	path := "/v1/jobs/" + url.PathEscape(job)

	// Step one: control marks the decision in flight (or returns the same mint to a same-actor retry).
	var mint hublink.JobMint
	err := retryJobSidecar(ctx, func() error {
		body, err := d.control(ctx, project, "POST", path+"/approve", decision)
		if err != nil {
			return err
		}
		mint = hublink.JobMint{}
		if err := json.Unmarshal(body, &mint); err != nil {
			return fmt.Errorf("control sidecar: the approval answer: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if mint.Request != "" && mint.Request != request {
		return fmt.Errorf("control sidecar: the approval answer names request %q, not the approved %s", mint.Request, request)
	}
	// The proxy credential is minted under the request hash the hub's decision named, never one control substituted.
	mint.Request = request
	if mint.Committed {
		d.rememberApprovedJob(project, job, request)
		return nil // the decision already stood: nothing left to mint or commit
	}

	// Step two: mint the job's proxy credential. Minting the same approval again returns the same token.
	mintBody, _ := json.Marshal(mint)
	err = retryJobSidecar(ctx, func() error {
		_, err := d.proxy(ctx, project, "POST", "/jobs", mintBody)
		return err
	})
	if err != nil {
		if stack.IsSidecarRefusal(err) {
			// The proxy definitely refused the mint: this approval cannot stand, so deny the record with the reason.
			d.failJob(ctx, project, job, "the proxy refused to mint the job's credential: "+err.Error())
		}
		return err
	}

	// Step three: commit the decision. Retried until control gives a definite answer.
	committed, _ := json.Marshal(map[string]string{"request": request, "actor": actor})
	err = retryJobSidecar(ctx, func() error {
		_, err := d.control(ctx, project, "POST", path+"/approved", committed)
		return err
	})
	if err == nil {
		d.rememberApprovedJob(project, job, request)
		return nil
	}
	if !stack.IsSidecarRefusal(err) {
		// A transport error, a temporary failure or cancellation: control may have committed and only the answer was lost.
		// Never revoke a credential that may belong to a decision that stood; recovery or a retry settles the record.
		return err
	}
	// Control definitely refused the commit. Unless its record says the job is already past approving (in which case the
	// decision stands and its credential must stay), revoke the mint and deny the record so the agent is not stuck approving.
	state, stateErr := d.jobState(ctx, project, job)
	if stateErr == nil && hublink.JobPastApproving(state) {
		d.rememberApprovedJob(project, job, request)
		return nil
	}
	if stateErr != nil && stack.SidecarStatus(stateErr) != 404 {
		return err // cannot confirm the refusal: do not revoke on an unanswered state query
	}
	d.revokeJob(ctx, project, job)
	d.failJob(ctx, project, job, "the approval could not be recorded: "+err.Error())
	return err
}

// jobState asks control what a job record's state is. It returns a *stack.SidecarError with status 404 when there is no record.
func (d *Engine) jobState(ctx context.Context, project, job string) (string, error) {
	body, err := d.control(ctx, project, "GET", "/v1/jobs/"+url.PathEscape(job)+"/state", nil)
	if err != nil {
		return "", err
	}
	var reply hublink.JobState
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", fmt.Errorf("control sidecar: the job state answer: %w", err)
	}
	return reply.State, nil
}

// RecoverApprovingJobs re-drives every job whose approval was in flight when a link ended: it mints and commits again, or
// denies it with a reason when the proxy or control definitely refuses. A job whose decision already stood is left alone.
func (d *Engine) RecoverApprovingJobs(ctx context.Context, project string) error {
	var list []hublink.ApprovingJob
	err := retryJobSidecar(ctx, func() error {
		body, err := d.control(ctx, project, "GET", "/v1/jobs/approving", nil)
		if err != nil {
			return err
		}
		var got []hublink.ApprovingJob
		if err := json.Unmarshal(body, &got); err != nil {
			return fmt.Errorf("control sidecar: the approving jobs answer: %w", err)
		}
		list = got
		return nil
	})
	if err != nil {
		return err
	}
	var firstErr error
	for _, job := range list {
		jobCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := d.ApproveJob(jobCtx, project, job.Job, job.Request, job.Actor)
		cancel()
		if err == nil {
			continue
		}
		if stack.IsSidecarRefusal(err) {
			// Control refused to carry it out; leave no record stuck in approving.
			d.failJob(ctx, project, job.Job, "the approval in flight could not be recovered: "+err.Error())
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("recover approving job %s: %w", job.Job, err)
		}
	}
	return firstErr
}

// failJob denies a request control still holds as pending or approving, saying why.
func (d *Engine) failJob(ctx context.Context, project, job, reason string) {
	body, _ := json.Marshal(map[string]string{"reason": reason})
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	_, _ = d.control(cctx, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/failed", body)
}

// revokeJob removes the job's proxy credential. DELETE is idempotent; it is retried for a short while on a transport error.
func (d *Engine) revokeJob(ctx context.Context, project, job string) {
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	_ = retryJobSidecar(cctx, func() error {
		_, err := d.proxy(cctx, project, "DELETE", "/jobs/"+url.PathEscape(job), nil)
		return err
	})
}

func (d *Engine) control(ctx context.Context, project, method, path string, body []byte) ([]byte, error) {
	if d.controlCall != nil {
		return d.controlCall(ctx, project, method, path, body)
	}
	return stack.ControlRequest(ctx, d.client, project, method, path, body)
}

func (d *Engine) proxy(ctx context.Context, project, method, path string, body []byte) ([]byte, error) {
	if d.proxyCall != nil {
		return d.proxyCall(ctx, project, method, path, body)
	}
	return stack.ProxyRequest(ctx, d.client, project, method, path, body)
}

// retryJobSidecar repeats a call while it fails transiently, until it succeeds, a sidecar definitely refuses it (HTTP 4xx),
// or ctx ends. Sleeps start short because the sidecars are next to the link.
func retryJobSidecar(ctx context.Context, f func() error) error {
	return stack.RetryUntil(ctx, 0, 0, func() (bool, error) {
		err := f()
		if err == nil || stack.IsSidecarRefusal(err) {
			return true, err
		}
		return false, err
	})
}

// PushFeatures tells the control sidecar which features are in use with the hub: run_job refuses a request whose feature no hub
// can decide. An empty list says no hub has approved the project.
func (d *Engine) PushFeatures(ctx context.Context, project string, features []string) error {
	body, _ := json.Marshal(map[string][]string{"features": features})
	_, err := d.control(ctx, project, "PUT", "/v1/features", body)
	return err
}

// rememberFeatures keeps the features in use, for the pushes after a control restart. A verdict without jobs keeps them without
// jobs: the hub that comes back is the one control will be told about.
func (l *Link) rememberFeatures(features []string) {
	l.featuresMu.Lock()
	l.features, l.featuresKnown = append([]string{}, features...), true
	l.featuresMu.Unlock()
}

// pushFeatures sends control the features in use. Before a hub has approved the project, there is nothing to say: control fails
// closed (run_job says the link has not reported its features yet), and the link follows the jobs until a verdict arrives.
func (l *Link) pushFeatures(ctx context.Context) {
	l.featuresMu.Lock()
	features, known := append([]string{}, l.features...), l.featuresKnown
	l.featuresMu.Unlock()
	if !known {
		return
	}
	push, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if err := l.options.Engine.PushFeatures(push, l.options.Project, features); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "tell control what the hub can decide: %v\n", err)
	}
}

// DenyJob carries one of the hub's users denying a job request, with an optional reason that reaches the agent.
func (d *Engine) DenyJob(ctx context.Context, project, job, request, actor, reason string) error {
	body, _ := json.Marshal(map[string]string{"request": request, "actor": actor, "reason": reason})
	_, err := d.control(ctx, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/deny", body)
	return err
}

// JobBundle reads the files of a pending job request for the hub's approval view (#367), bound to the hash the person saw.
func (d *Engine) JobBundle(ctx context.Context, project, job, request string) (hublink.JobBundle, error) {
	data, err := stack.ControlRequest(ctx, d.client, project, "GET", "/v1/jobs/"+url.PathEscape(job)+"/bundle?request="+url.QueryEscape(request), nil)
	if err != nil {
		return hublink.JobBundle{}, err
	}
	var bundle hublink.JobBundle
	if err := json.Unmarshal(data, &bundle); err != nil {
		return hublink.JobBundle{}, fmt.Errorf("read job %s's bundle: %w", job, err)
	}
	return bundle, nil
}

// ReadJobRun reads the approved job the link is about to run, with its bundle. Control drops the bundle once the job ends, so the
// run reads it first.
func (d *Engine) ReadJobRun(ctx context.Context, project, job string) (hublink.JobRun, error) {
	data, err := d.control(ctx, project, "GET", "/v1/jobs/"+url.PathEscape(job), nil)
	if err != nil {
		return hublink.JobRun{}, err
	}
	var run hublink.JobRun
	if err := json.Unmarshal(data, &run); err != nil {
		return hublink.JobRun{}, fmt.Errorf("read job %s: %w", job, err)
	}
	return run, nil
}

// ClaimJob tells control that the link is running the job: one runner wins, and a job already claimed is refused.
func (d *Engine) ClaimJob(ctx context.Context, project, job string) error {
	_, err := d.control(ctx, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/running", nil)
	return err
}

// JobEnded tells control how a job ended: its state, exit code and output. Control tells the agent, records the event and drops
// the bundle.
func (d *Engine) JobEnded(ctx context.Context, project, job string, end hublink.JobEnd) error {
	body, _ := json.Marshal(end)
	_, err := d.control(context.WithoutCancel(ctx), project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/done", body)
	if err == nil {
		d.forgetApprovedJob(project, job)
	}
	return err
}

// approvedJobKey names one job's approved hash in the engine's memory.
func approvedJobKey(project, job string) string { return project + "\x00" + job }

// rememberApprovedJob keeps the request hash the hub's decision named, for the run that follows the approval and for a
// re-mint after a proxy restart.
func (d *Engine) rememberApprovedJob(project, job, request string) {
	d.approvedMu.Lock()
	if d.approved == nil {
		d.approved = map[string]string{}
	}
	d.approved[approvedJobKey(project, job)] = request
	d.approvedMu.Unlock()
}

func (d *Engine) approvedJobHash(project, job string) string {
	d.approvedMu.Lock()
	defer d.approvedMu.Unlock()
	return d.approved[approvedJobKey(project, job)]
}

func (d *Engine) forgetApprovedJob(project, job string) {
	d.approvedMu.Lock()
	delete(d.approved, approvedJobKey(project, job))
	d.approvedMu.Unlock()
}

// KillJobRequested has control check that a person may stop this job now: a user of the hub, the request's own hash, and a job
// that is running.
func (d *Engine) KillJobRequested(ctx context.Context, project, job, request, actor string) error {
	body, _ := json.Marshal(map[string]string{"request": request, "actor": actor})
	_, err := d.control(ctx, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/kill", body)
	return err
}

// ApprovedJobs lists the jobs control has approved and no link has claimed: what a link that starts (or comes back) runs.
func (d *Engine) ApprovedJobs(ctx context.Context, project string) ([]string, error) {
	data, err := d.control(ctx, project, "GET", "/v1/jobs/approved", nil)
	if err != nil {
		return nil, err
	}
	var jobs []string
	if err := json.Unmarshal(data, &jobs); err != nil {
		return nil, err
	}
	return jobs, nil
}

// RunningJobs lists the jobs control still calls running: what a link that starts finds left by a previous link that died.
func (d *Engine) RunningJobs(ctx context.Context, project string) ([]string, error) {
	data, err := d.control(ctx, project, "GET", "/v1/jobs/running", nil)
	if err != nil {
		return nil, err
	}
	var jobs []string
	if err := json.Unmarshal(data, &jobs); err != nil {
		return nil, err
	}
	return jobs, nil
}

// CleanupJob removes a job's container and network wherever they are on the engine.
func (d *Engine) CleanupJob(ctx context.Context, project, job string) error {
	if d.cleanupJobCall != nil {
		return d.cleanupJobCall(ctx, project, job)
	}
	return stack.CleanupJob(ctx, d.client, project, job)
}

// JobBound says whether the proxy still holds the job's credential, which a restart of the proxy drops.
func (d *Engine) JobBound(ctx context.Context, project, job string) (bool, error) {
	data, err := d.proxy(ctx, project, "GET", "/jobs", nil)
	if err != nil {
		return false, err
	}
	var ids []string
	if err := json.Unmarshal(data, &ids); err != nil {
		return false, err
	}
	return slices.Contains(ids, job), nil
}

// JobBinding reads the binding the proxy holds for a job: its token and the request hash the credential was minted under.
func (d *Engine) JobBinding(ctx context.Context, project, job string) (proxy.JobBinding, error) {
	data, err := d.proxy(ctx, project, "GET", "/jobs/"+url.PathEscape(job), nil)
	if err != nil {
		return proxy.JobBinding{}, err
	}
	var binding proxy.JobBinding
	if err := json.Unmarshal(data, &binding); err != nil {
		return proxy.JobBinding{}, err
	}
	if binding.Token == "" {
		return proxy.JobBinding{}, fmt.Errorf("the proxy's binding of job %s has no token", job)
	}
	return binding, nil
}

// MintJob re-mints the job's proxy credential after a proxy restart, from the approved request hash, secrets and services. An
// id the proxy already used (spent) is refused, and the job cannot run.
func (d *Engine) MintJob(ctx context.Context, project string, run hublink.JobRun, request string) error {
	mint, _ := json.Marshal(proxy.JobRequest{Job: run.ID, Template: run.Template, Request: request, Secrets: run.Secrets, Services: run.Services})
	_, err := d.proxy(ctx, project, "POST", "/jobs", mint)
	return err
}

// JobStandIns reads the job's stand-ins from the proxy: one per approved service, by service name.
func (d *Engine) JobStandIns(ctx context.Context, project, job string) (map[string]string, error) {
	data, err := d.proxy(ctx, project, "GET", "/jobs/"+url.PathEscape(job)+"/stand-ins", nil)
	if err != nil {
		return nil, err
	}
	standIns := map[string]string{}
	if err := json.Unmarshal(data, &standIns); err != nil {
		return nil, err
	}
	return standIns, nil
}

// RevokeJob ends the job's proxy credential, at every end of the run.
func (d *Engine) RevokeJob(ctx context.Context, project, job string) error {
	_, err := d.proxy(context.WithoutCancel(ctx), project, "DELETE", "/jobs/"+url.PathEscape(job), nil)
	return err
}

// recoverRunningJobs finds the jobs control still calls running, left by a link that died mid-run: it revokes each credential,
// removes its container and network, and records its end as killed ("link restarted"), so the agent and the hub hear it.
func (l *Link) recoverRunningJobs(ctx context.Context) {
	engine, project := l.options.Engine, l.options.Project
	jobs, err := engine.RunningJobs(ctx, project)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "read the running jobs: %v\n", err)
		}
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		l.jobsMu.Lock()
		_, mine := l.jobs[job]
		l.jobsMu.Unlock()
		if mine {
			continue // this link is running it: only a previous link's run is an orphan
		}
		// Revoke first: a container that is still alive reaches nothing through the proxy while it is being removed.
		if err := engine.RevokeJob(ctx, project, job); err != nil && ctx.Err() == nil {
			l.warnJob(job, "revoke after link restart", err)
		}
		cleanup, stop := context.WithTimeout(ctx, 60*time.Second)
		err := engine.CleanupJob(cleanup, project, job)
		stop()
		if err != nil {
			l.warnJob(job, "remove after link restart", err)
			continue // left running in control so the next link start tries again; the credential is revoked
		}
		end := hublink.JobEnd{State: hublink.JobKilled, Exit: -1, KilledBy: "egzo", Reason: "link restarted"}
		if err := engine.JobEnded(ctx, project, job, end); err != nil && ctx.Err() == nil {
			l.warnJob(job, "report after link restart", err)
		}
	}
}

// startApprovedJobs runs the jobs control approved that no link is running: one approved while the link was down, or one whose
// link died before it started. Claiming one in control is what makes a second link (or a retried run) lose, so this is safe to ask
// on every reconnect.
func (l *Link) startApprovedJobs(ctx context.Context) {
	jobs, err := l.options.Engine.ApprovedJobs(ctx, l.options.Project)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "read the approved jobs: %v\n", err)
		}
		return
	}
	for _, job := range jobs {
		go l.startJob(ctx, l.options.Project, job)
	}
}

// killedEnd is a job ended by a person who killed it, or by egzo when no killer is recorded.
func (l *Link) killedEnd(job, reason string) hublink.JobEnd {
	actor := l.killer(job)
	if actor == "" {
		actor = "egzo"
	}
	return hublink.JobEnd{State: hublink.JobKilled, Exit: -1, KilledBy: actor, Reason: reason}
}

// startJob runs one approved job: it reads the bundle and the approval from control, claims the run, makes sure the proxy still
// holds the job's credential (a proxy restart drops it, and it is minted again from the same approval), then makes the container
// and reports how it ended. Every end revokes the credential.
func (l *Link) startJob(ctx context.Context, project, job string) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	engine := l.options.Engine
	run, err := engine.ReadJobRun(ctx, project, job)
	if err != nil {
		l.warnJob(job, "read", err)
		return
	}
	if run.State != hublink.JobApproved {
		return // another link claimed it, or it ended
	}
	// Register the run before the claim: control only accepts a kill once the claim says running, and a kill in the tiny window
	// between the claim and this map must still find the run and record its actor. A failed claim removes it again.
	runCtx, cancel := context.WithCancel(ctx)
	l.jobsMu.Lock()
	l.jobs[job] = &runningJob{cancel: cancel}
	l.jobsMu.Unlock()
	defer func() {
		cancel()
		l.jobsMu.Lock()
		delete(l.jobs, job)
		l.jobsMu.Unlock()
	}()
	if err := engine.ClaimJob(ctx, project, job); err != nil {
		return // another link won, or the job is no longer approved
	}
	// From the claim on, a kill can reach this run, even while it is still preparing: the cancel stops it, and the end says so.
	fail := func(why string) {
		_ = engine.RevokeJob(ctx, project, job)
		end := hublink.JobEnd{State: hublink.JobDone, Exit: -1, Error: why}
		if runCtx.Err() != nil {
			end = l.killedEnd(job, "killed while the job was starting")
		}
		if err := engine.JobEnded(context.WithoutCancel(ctx), project, job, end); err != nil {
			l.warnJob(job, "report", err)
		}
	}
	bound, err := engine.JobBound(runCtx, project, job)
	if err != nil {
		fail("the proxy could not say whether it holds the job's credential: " + err.Error())
		return
	}
	// The approved hash comes from the approval (the hub's decision and the credential the proxy minted), never from the
	// request record control hands us next to the files.
	approved := engine.approvedJobHash(project, job)
	var binding proxy.JobBinding
	if bound {
		binding, err = engine.JobBinding(runCtx, project, job)
		if err != nil {
			fail("read the job's proxy credential: " + err.Error())
			return
		}
		if approved != "" && binding.Request != approved {
			fail("the request to run does not match the approved hash")
			return
		}
		approved = binding.Request
	}
	if approved == "" {
		fail("the approved request hash is not available from the approval or the proxy")
		return
	}
	if jobRunHash(run) != approved {
		fail("the request to run does not match the approved hash")
		return
	}
	if !bound {
		// The proxy was restarted between the approval and the run: mint the credential again from the same approval. A spent id
		// (one that already ran) is refused, and nothing runs.
		if err := engine.MintJob(runCtx, project, run, approved); err != nil {
			fail("the proxy refused to mint the job's credential: " + err.Error())
			return
		}
	}
	standIns, err := engine.JobStandIns(runCtx, project, job)
	if err != nil {
		fail("the proxy gave no stand-ins for the job's services: " + err.Error())
		return
	}
	published, err := engine.jobPublished(runCtx, project)
	if err != nil {
		fail("read the published templates: " + err.Error())
		return
	}
	image := run.Reference
	if image == "" {
		fail("the approved request has no image reference")
		return
	}
	timeout, err := time.ParseDuration(run.Timeout)
	if err != nil || timeout <= 0 {
		fail(fmt.Sprintf("the job template's timeout %q is not a positive duration", run.Timeout))
		return
	}
	env := jobPlaceholders(published.JobProfiles[run.Egress], run.Services, standIns)
	if !bound {
		binding, err = engine.JobBinding(runCtx, project, job)
		if err != nil {
			fail("read the job's proxy credential: " + err.Error())
			return
		}
	}
	token := binding.Token

	pinned := run
	pinned.Image = image
	pinned.Request = approved // the helper presents the approved hash when it fetches the secrets
	outcome, runErr := engine.runJob(runCtx, stack.JobRun{
		Project: project, JobRun: pinned, Timeout: timeout, User: published.User, Token: token, StandIns: env, Dir: published.Dir,
	}, os.Stderr)
	end := hublink.JobEnd{State: hublink.JobDone, Exit: outcome.Exit, Stdout: outcome.Stdout, Stderr: outcome.Stderr, Hash: outcome.OutputHash,
		Truncated: outcome.Truncated}
	if outcome.Killed {
		if outcome.TimedOut {
			end.State = hublink.JobKilled
			end.KilledBy = "timeout"
			end.Reason = "it reached the job template's timeout (" + run.Timeout + ")"
		} else {
			killed := l.killedEnd(job, "")
			killed.Exit, killed.Stdout, killed.Stderr, killed.Hash, killed.Truncated =
				end.Exit, end.Stdout, end.Stderr, end.Hash, end.Truncated
			killed.Reason = "killed by " + killed.KilledBy
			end = killed
		}
	}
	if runErr != nil {
		if runCtx.Err() != nil {
			end = l.killedEnd(job, "killed while the job was starting")
		} else {
			end = hublink.JobEnd{State: hublink.JobDone, Exit: -1, Error: runErr.Error()}
		}
	}
	// Every end revokes the credential: what the run left behind can reach nothing through the proxy.
	_ = engine.RevokeJob(ctx, project, job)
	if err := engine.JobEnded(ctx, project, job, end); err != nil {
		l.warnJob(job, "report", err)
	}
}

// jobRunHash recomputes the canonical request hash from exactly what the link is about to run: the approved request's fields
// and bundle, with sorted secrets and services. It must equal the hash the approval carries.
func jobRunHash(run hublink.JobRun) string {
	return hublink.JobHash(hublink.JobHashInput{Template: run.Template, Image: run.Reference, Egress: run.Egress,
		Timeout: run.Timeout, Resources: run.Resources, Runtime: run.Runtime, Command: run.Command, Files: run.Files,
		Secrets: run.Secrets, Services: run.Services})
}

// jobPublished reads the templates `up` published; a test may stand in for it.
func (d *Engine) jobPublished(ctx context.Context, project string) (stack.Published, error) {
	if d.jobPublishedCall != nil {
		return d.jobPublishedCall(ctx, project)
	}
	return stack.ReadPublished(ctx, d.client, project)
}

// runJob makes and runs a job's container; a test may stand in for it.
func (d *Engine) runJob(ctx context.Context, run stack.JobRun, out io.Writer) (stack.JobOutcome, error) {
	if d.runJobCall != nil {
		return d.runJobCall(ctx, run, out)
	}
	return stack.RunJob(ctx, d.client, run, out)
}

// JobBindingToken is the job's proxy credential, read from the binding the proxy holds: the link puts it in the container's proxy
// settings and nowhere else.
func (d *Engine) JobBindingToken(ctx context.Context, project, job string) (string, error) {
	binding, err := d.JobBinding(ctx, project, job)
	return binding.Token, err
}

// jobPlaceholders maps each approved service to its placeholder variable and the job's stand-in for it: what the command reads,
// and what only works through the proxy.
func jobPlaceholders(profile *config.ResolvedProfile, services []string, standIns map[string]string) map[string]string {
	env := map[string]string{}
	if profile == nil {
		return env
	}
	for _, name := range services {
		service := profile.Services[name]
		if service == nil || service.Placeholder == "" {
			continue
		}
		if value := standIns[name]; value != "" {
			env[service.Placeholder] = value
		}
	}
	return env
}

// KillJob stops a running job for a person of the hub: control checks the actor, the request's hash and that it is running, then
// the run is cancelled and reports the kill.
func (l *Link) KillJob(ctx context.Context, project, job, request, actor string) error {
	if err := l.options.Engine.KillJobRequested(ctx, project, job, request, actor); err != nil {
		return err
	}
	l.jobsMu.Lock()
	running := l.jobs[job]
	if running != nil {
		running.actor = actor
	}
	l.jobsMu.Unlock()
	if running == nil {
		return fmt.Errorf("job %s is not running in this link", job)
	}
	running.cancel()
	return nil
}

// killer is the hub user who stopped a run, or "".
func (l *Link) killer(job string) string {
	l.jobsMu.Lock()
	defer l.jobsMu.Unlock()
	if running := l.jobs[job]; running != nil {
		return running.actor
	}
	return ""
}

func (l *Link) warnJob(job, what string, err error) {
	fmt.Fprintf(os.Stderr, "%s job %s: %v\n", what, job, err)
}
