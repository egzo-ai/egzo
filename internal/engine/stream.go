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

// noDetach replaces the engine's own detach sequence (Ctrl-P Ctrl-Q) on terminals, which would
// otherwise swallow those keys and end the session of a TUI that uses them. It is a sequence of
// three NUL bytes: nobody types it, and a lone NUL still passes through. Detaching is the job of the
// session client, with its own configurable key.
const noDetach = "ctrl-@,ctrl-@,ctrl-@"

// Stream describes how a command's input and output are wired to the caller.
type Stream struct {
	In  io.Reader
	Out io.Writer
	Err io.Writer
	// TTY gives the command a terminal: output is one raw stream and the window size matters.
	TTY bool
	// Size reports the caller's terminal size, for TTY commands.
	Size func() (width, height uint)
}

// streamGrace is how long a command's stream may stay open after its container stopped.
var streamGrace = 2 * time.Second

// ExecStream runs command in a container with its streams connected to the caller, and returns the
// command's exit code. Resizes of the caller's terminal are applied through Resize.
func (c *Client) ExecStream(ctx context.Context, containerID string, command []string, s Stream, resized <-chan struct{}) (int, error) {
	created, err := c.API.ContainerExecCreate(ctx, containerID, container.ExecOptions{
		Cmd:          command,
		AttachStdin:  s.In != nil,
		AttachStdout: true,
		AttachStderr: !s.TTY,
		Tty:          s.TTY,
		DetachKeys:   noDetach,
	})
	if err != nil {
		return 1, err
	}
	attached, err := c.attachAPI().ContainerExecAttach(ctx, created.ID, container.ExecAttachOptions{Tty: s.TTY})
	if err != nil {
		return 1, err
	}
	defer attached.Close()
	// The stream blocks until the command ends; a cancelled context must end it too, or a caller that
	// stops following (`send --wait` once it has its answer) would wait for the command forever.
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
			attached.Close()
		case <-finished:
		}
	}()

	// The command cannot outlive its container. Docker ends the stream when it is told the command exited, but Kata's
	// runtime-rs can report an exec's exit after the container's when both end together, and Docker, which forgets
	// the container's execs once it has stopped, then never closes that exec's stream (#TBD). So once the container
	// has stopped, the stream gets a moment to end by itself, then it is closed and the container's exit code is the
	// command's.
	stopped := make(chan int, 1)
	waitCtx, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	go func() {
		waiting, errs := c.API.ContainerWait(waitCtx, containerID, container.WaitConditionNotRunning)
		select {
		case result := <-waiting:
			select {
			case <-time.After(streamGrace):
				stopped <- int(result.StatusCode)
				attached.Close()
			case <-finished:
			}
		case err := <-errs:
			_ = err // the wait failed or was cancelled: the stream ends the usual way
		}
	}()

	resize := func() {
		if s.TTY && s.Size != nil {
			width, height := s.Size()
			_ = c.API.ContainerExecResize(ctx, created.ID, container.ResizeOptions{Width: width, Height: height})
		}
	}
	resize()
	if resized != nil {
		go func() {
			for range resized {
				resize()
			}
		}()
	}

	if s.In != nil {
		go func() {
			_, _ = io.Copy(attached.Conn, s.In)
			_ = attached.CloseWrite()
		}()
	}
	if s.TTY {
		_, err = io.Copy(s.Out, attached.Reader)
	} else {
		_, err = Demux(s.Out, s.Err, attached.Reader)
	}
	select {
	case code := <-stopped:
		return code, nil
	default:
	}
	if err != nil && err != io.EOF {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 1, fmt.Errorf("the command `%s` did not finish: %w", strings.Join(command, " "), ctxErr)
		}
		return 1, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return 1, fmt.Errorf("the command `%s` did not finish: %w", strings.Join(command, " "), ctxErr)
	}
	code, err := c.waitExit(ctx, created.ID)
	if err != nil && ctx.Err() != nil {
		return 1, fmt.Errorf("the command `%s` did not finish: %w", strings.Join(command, " "), err)
	}
	return code, err
}
