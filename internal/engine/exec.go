// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package engine

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
)

// ExecResult is the outcome of a command run inside a container.
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// execTimeout is how long an exec may run before its stream is closed: a sidecar that does not answer must not hang the CLI for ever.
const execTimeout = 2 * time.Minute

// Exec runs command in a container and feeds it stdin (which may be nil). It is how the CLI and the
// hub talk to the sidecars: nothing is published on the network, and what is piped through stdin
// never appears in `inspect`.
func (c *Client) Exec(ctx context.Context, containerID string, command []string, stdin io.Reader) (ExecResult, error) {
	var result ExecResult
	ctx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()
	created, err := c.API.ContainerExecCreate(ctx, containerID, container.ExecOptions{
		Cmd:          command,
		AttachStdin:  stdin != nil,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return result, err
	}
	attached, err := c.attachAPI().ContainerExecAttach(ctx, created.ID, container.ExecAttachOptions{})
	if err != nil {
		return result, err
	}
	defer attached.Close()
	// The stream is a hijacked connection: the engine does not close it when ctx ends, and Demux would wait for
	// the command to end however long ago the caller's deadline passed. Closing the connection ends the read.
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
			attached.Close()
		case <-finished:
		}
	}()

	if stdin != nil {
		go func() {
			_, _ = io.Copy(attached.Conn, stdin)
			_ = attached.CloseWrite()
		}()
	}
	what := "the output of `" + strings.Join(command, " ") + "`"
	stdout, stderr := boundedBuffer{what: what}, boundedBuffer{what: what}
	if _, err := Demux(&stdout, &stderr, attached.Reader); err != nil && err != io.EOF {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return result, execStopped(command, ctxErr)
		}
		return result, err
	}
	result.Stdout, result.Stderr = stdout.Bytes(), stderr.Bytes()

	result.ExitCode, err = c.waitExit(ctx, created.ID)
	if err != nil && ctx.Err() != nil {
		return result, execStopped(command, err)
	}
	return result, err
}

// execStopped is what Exec returns when its context ends the stream: the caller's cancellation or Exec's timeout, named.
func execStopped(command []string, err error) error {
	return fmt.Errorf("the command `%s` did not finish: %w", strings.Join(command, " "), err)
}

// exitWait is how long to wait for the engine to report that a command has finished.
var exitWait = 10 * time.Second

// waitExit returns the exit code of an exec. The engine only reports it once the process is gone, which
// can be a moment after its output ended: asking once would read "still running, code 0".
func (c *Client) waitExit(ctx context.Context, id string) (int, error) {
	deadline := time.Now().Add(exitWait)
	for {
		inspected, err := c.API.ContainerExecInspect(ctx, id)
		if err != nil {
			return 1, err
		}
		if !inspected.Running {
			return inspected.ExitCode, nil
		}
		if time.Now().After(deadline) {
			return 1, fmt.Errorf("exec did not finish")
		}
		select {
		case <-ctx.Done():
			return 1, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
