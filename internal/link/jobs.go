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
		err := engine.FollowUnresolvedJobs(ctx, project, func(job JobImage) {
			digest, resolveErr := stack.ResolveImageDigest(ctx, engine.Client(), job.Image)
			failure := ""
			if resolveErr != nil {
				failure = resolveErr.Error()
			}
			if err := engine.JobResolved(ctx, project, job.Job, digest, failure); err != nil && ctx.Err() == nil &&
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

// JobResolved tells the control sidecar which digest a request's image stands for, or why there is none.
func (d *Engine) JobResolved(ctx context.Context, project, job, digest, failure string) error {
	body, _ := json.Marshal(map[string]string{"digest": digest, "error": failure})
	_, err := stack.ControlRequest(ctx, d.client, project, "PUT", "/v1/jobs/"+url.PathEscape(job)+"/resolved", body)
	return err
}

// ApproveJob carries one of the hub's users approving a job: control checks the hash, the link mints the job's proxy credential
// (#422), and control records the decision only once the mint succeeded. The proxy keeps no secret value away from the job: it
// mints a credential for this job alone.
func (d *Engine) ApproveJob(ctx context.Context, project, job, request, actor string) error {
	decision, _ := json.Marshal(map[string]string{"request": request, "actor": actor})
	mint, err := stack.ControlRequest(ctx, d.client, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/approve", decision)
	if err != nil {
		return err
	}
	if _, err := stack.ProxyRequest(ctx, d.client, project, "POST", "/jobs", mint); err != nil {
		reason, _ := json.Marshal(map[string]string{"reason": "the proxy refused to mint the job's credential: " + err.Error()})
		_, _ = stack.ControlRequest(context.WithoutCancel(ctx), d.client, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/failed", reason)
		return err
	}
	committed, _ := json.Marshal(map[string]string{"request": request, "actor": actor})
	_, err = stack.ControlRequest(ctx, d.client, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/approved", committed)
	return err
}

// DenyJob carries one of the hub's users denying a job request, with an optional reason that reaches the agent.
func (d *Engine) DenyJob(ctx context.Context, project, job, request, actor, reason string) error {
	body, _ := json.Marshal(map[string]string{"request": request, "actor": actor, "reason": reason})
	_, err := stack.ControlRequest(ctx, d.client, project, "POST", "/v1/jobs/"+url.PathEscape(job)+"/deny", body)
	return err
}
