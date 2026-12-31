// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"

	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

// Operation is what an agent asked, as the control sidecar hands it on after checking spawns: and ownership.
type Operation = hublink.Operation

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
				agentID, agentName, err := engine.Operate(ctx, project, op)
				failure := ""
				if err != nil {
					failure = err.Error()
				}
				if err := engine.OperationDone(ctx, project, op.ID, agentID, agentName, failure); err != nil && ctx.Err() == nil {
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
	return d.followControl(ctx, project, "/v1/operations", func(line []byte) {
		var op Operation
		if json.Unmarshal(line, &op) == nil && op.ID != "" {
			on(op)
		}
	})
}

// Operate does one operation as the agent that asked: what it spawns has the actor agent:<parent instance id> and the parent's
// principal, and what it starts, stops or removes must have both, so a later agent of the parent's name owns nothing. What it spawns is in
// AHP mode when the parent is and its own harness has the mode. It returns the target agent's instance id and name.
func (d *Engine) Operate(ctx context.Context, project string, op Operation) (agentID, agentName string, err error) {
	_, parent, err := d.instance(ctx, project, op.ParentID)
	if err != nil || parent.Principal == "" || parent.InstanceID == "" {
		return "", "", fmt.Errorf("agent %s has no container that says who it works for", op.ParentID)
	}
	actor := "agent:" + parent.InstanceID
	if op.Verb == "spawn" {
		spawned, err := d.spawnResult(ctx, project, stack.SpawnRequest{Template: op.Template, Name: op.Name, Actor: actor, Principal: parent.Principal,
			StarterName: parent.Instance, Subject: op.Subject, Task: op.Task, Unattended: true, ParentAHP: parent.AHP,
			GitIdentity: parent.GitIdentity}, func(string) {})
		if err != nil {
			return "", "", err
		}
		return spawned.ID, spawned.Name, nil
	}
	_, child, err := d.instance(ctx, project, op.AgentID)
	if err != nil || child.Actor != actor || child.Principal != parent.Principal {
		shown := op.AgentID
		if child != nil && child.Instance != "" {
			shown = child.Instance
		}
		return "", "", fmt.Errorf("no agent %q that you spawned", shown)
	}
	switch op.Verb {
	case "start":
		err = d.Start(ctx, project, op.AgentID)
	case "stop":
		err = d.Stop(ctx, project, op.AgentID)
	case "rm":
		err = d.Remove(ctx, project, op.AgentID, false, func(string) {})
	default:
		err = fmt.Errorf("no operation %q", op.Verb)
	}
	return child.InstanceID, child.Instance, err
}

// OperationDone tells the control sidecar how an operation ended.
func (d *Engine) OperationDone(ctx context.Context, project, id, agentID, agentName, failure string) error {
	body, _ := json.Marshal(map[string]string{"agent_id": agentID, "agent_name": agentName, "error": failure})
	_, err := stack.ControlRequest(context.WithoutCancel(ctx), d.client, project, "POST", "/v1/operations/"+url.PathEscape(id)+"/done", body)
	return err
}
