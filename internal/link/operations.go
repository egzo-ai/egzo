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
	"sync"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

// Operation is what an agent asked, as the control sidecar hands it on after checking spawns: and ownership
// (internal/control/operations.go).
type Operation struct {
	ID       string `json:"id"`
	Verb     string `json:"verb"`
	Parent   string `json:"parent"`
	Agent    string `json:"agent"`
	Template string `json:"template"`
}

// followOperations carries out the operations agents ask for, until ctx ends. It needs no hub connection: the hub hears of each through
// the events feed.
func (l *Link) followOperations(ctx context.Context) {
	engine, project := l.options.Engine, l.options.Project
	var spawning sync.Mutex // spawns and removals one at a time: each takes the project's lock, which waits only so long
	_ = retry(ctx, func() error { return nil }, func() error {
		err := engine.FollowOperations(ctx, project, func(op Operation) {
			go func() {
				if op.Verb == "spawn" || op.Verb == "rm" {
					spawning.Lock()
					defer spawning.Unlock()
				}
				agent, err := engine.Operate(ctx, project, op)
				failure := ""
				if err != nil {
					failure = err.Error()
				}
				if err := engine.OperationDone(ctx, project, op.ID, agent, failure); err != nil && ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "say how operation %s ended: %v\n", op.ID, err)
				}
			}()
		})
		if err != nil && ctx.Err() == nil && !errors.Is(err, hublink.ErrStreamEnded) {
			fmt.Fprintf(os.Stderr, "follow the agents' operations: %v\n", err)
		}
		return nil
	})
}

// FollowOperations follows the operations the control sidecar hands on.
func (d *Engine) FollowOperations(ctx context.Context, project string, on func(Operation)) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := stack.ControlStream(ctx, d.client, project, "GET", "/v1/operations", writer, io.Discard)
		writer.CloseWithError(err)
		done <- err
	}()
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		var op Operation
		if json.Unmarshal(scanner.Bytes(), &op) == nil && op.ID != "" {
			on(op)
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

// Operate does one operation as the agent that asked: what it spawns has the actor agent:<parent> and the parent's principal, and what it
// starts, stops or removes must have both, so a later agent of the parent's name owns nothing.
func (d *Engine) Operate(ctx context.Context, project string, op Operation) (string, error) {
	_, parent, err := d.instance(ctx, project, op.Parent)
	if err != nil || parent.Principal == "" {
		return "", fmt.Errorf("agent %q has no container that says who it works for", op.Parent)
	}
	actor := "agent:" + op.Parent
	if op.Verb == "spawn" {
		return d.spawn(ctx, project, stack.SpawnRequest{Template: op.Template, Name: op.Agent, Actor: actor, Principal: parent.Principal,
			Unattended: true}, func(string) {})
	}
	if _, child, err := d.instance(ctx, project, op.Agent); err != nil || child.Actor != actor || child.Principal != parent.Principal {
		return "", fmt.Errorf("no agent %q that you spawned", op.Agent)
	}
	switch op.Verb {
	case "start":
		err = d.Start(ctx, project, op.Agent)
	case "stop":
		err = d.Stop(ctx, project, op.Agent)
	case "rm":
		err = d.Remove(ctx, project, op.Agent, func(string) {})
	default:
		err = fmt.Errorf("no operation %q", op.Verb)
	}
	return op.Agent, err
}

// OperationDone tells the control sidecar how an operation ended.
func (d *Engine) OperationDone(ctx context.Context, project, id, agent, failure string) error {
	body, _ := json.Marshal(map[string]string{"agent": agent, "error": failure})
	_, err := stack.ControlRequest(context.WithoutCancel(ctx), d.client, project, "POST", "/v1/operations/"+url.PathEscape(id)+"/done", body)
	return err
}
