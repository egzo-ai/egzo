// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

// A job request (#362, #364) is made by an agent to the control sidecar, which checks it. The link does the two things control
// cannot: it resolves the job template's image tag to a digest with the engine, and it mints the job's proxy credential when a
// person approves the request (#365/#422). The approval itself is the hub's: the decision verbs approve_job and deny_job come
// down the link's control stream, and the job's request and state changes reach the hub as job.* events on the events feed.

// JobImage is one line of the control sidecar's stream of jobs to prepare: the request and the image whose digest it needs.
type JobImage struct {
	Job   string
	Image string
}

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
		err := engine.FollowUnresolvedJobs(ctx, project, func(job JobImage) {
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
func (d *Engine) FollowUnresolvedJobs(ctx context.Context, project string, on func(JobImage)) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := stack.ControlStream(ctx, d.client, project, "GET", "/v1/jobs/unresolved", writer, io.Discard)
		writer.CloseWithError(err)
		done <- err
	}()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), maxLogLine)
	for scanner.Scan() {
		var job JobImage
		if json.Unmarshal(scanner.Bytes(), &job) == nil && job.Job != "" && job.Image != "" {
			on(job)
		}
	}
	reader.CloseWithError(io.EOF)
	err := <-done
	if ctx.Err() != nil {
		return nil
	}
	if err == nil {
		return hublink.ErrStreamEnded
	}
	return err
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
	var mint jobMintReply
	err := retryJobSidecar(ctx, func() error {
		body, err := d.control(ctx, project, "POST", path+"/approve", decision)
		if err != nil {
			return err
		}
		mint = jobMintReply{}
		if err := json.Unmarshal(body, &mint); err != nil {
			return fmt.Errorf("control sidecar: the approval answer: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if mint.Committed {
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
	if stateErr == nil && jobPastApprovingState(state) {
		return nil
	}
	if stateErr != nil && stack.SidecarStatus(stateErr) != 404 {
		return err // cannot confirm the refusal: do not revoke on an unanswered state query
	}
	d.revokeJob(ctx, project, job)
	d.failJob(ctx, project, job, "the approval could not be recorded: "+err.Error())
	return err
}

// jobMintReply is control's answer to /approve: the request the proxy mints, and whether the decision already stood.
type jobMintReply struct {
	Job       string   `json:"job"`
	Template  string   `json:"template"`
	Request   string   `json:"request"`
	Secrets   []string `json:"secrets,omitempty"`
	Services  []string `json:"services,omitempty"`
	Committed bool     `json:"committed,omitempty"`
}

// jobApproving is one record whose approval is in flight, from GET /v1/jobs/approving.
type jobApproving struct {
	Job     string `json:"job"`
	Request string `json:"request"`
	Actor   string `json:"actor"`
}

// jobStateReply is control's answer to GET /v1/jobs/{id}/state.
type jobStateReply struct {
	State string `json:"state"`
	Actor string `json:"actor,omitempty"`
}

func jobPastApprovingState(state string) bool {
	switch state {
	case "approved", "running", "done", "killed":
		return true
	}
	return false
}

// jobState asks control what a job record's state is. It returns a *stack.SidecarError with status 404 when there is no record.
func (d *Engine) jobState(ctx context.Context, project, job string) (string, error) {
	body, err := d.control(ctx, project, "GET", "/v1/jobs/"+url.PathEscape(job)+"/state", nil)
	if err != nil {
		return "", err
	}
	var reply jobStateReply
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", fmt.Errorf("control sidecar: the job state answer: %w", err)
	}
	return reply.State, nil
}

// RecoverApprovingJobs re-drives every job whose approval was in flight when a link ended: it mints and commits again, or
// denies it with a reason when the proxy or control definitely refuses. A job whose decision already stood is left alone.
func (d *Engine) RecoverApprovingJobs(ctx context.Context, project string) error {
	var list []jobApproving
	err := retryJobSidecar(ctx, func() error {
		body, err := d.control(ctx, project, "GET", "/v1/jobs/approving", nil)
		if err != nil {
			return err
		}
		var got []jobApproving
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
	delay := 50 * time.Millisecond
	for {
		err := f()
		if err == nil || stack.IsSidecarRefusal(err) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Second)
	}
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
