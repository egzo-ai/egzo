// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"fmt"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/egzo-ai/egzo/internal/engine"
)

// sidecarNetwork creates an internal network labelled with id, attaches control and proxy under their aliases, and returns
// its teardown. It is the network of a one-shot run that belongs to no instance: a job's, or a prep run's.
func sidecarNetwork(ctx context.Context, c *engine.Client, project, name string, id engine.Identity) (remove func(context.Context) error, err error) {
	if _, err := c.API.NetworkCreate(ctx, name, engine.NetworkOptions(true, id.Labels())); err != nil {
		return nil, fmt.Errorf("create network %s: %w", name, err)
	}
	ok := false
	defer func() {
		if ok {
			return
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer stop()
		_ = removeSidecarNetwork(cleanup, c, project, name) // best effort cleanup
	}()
	for _, peer := range []struct{ container, alias string }{{project + "-control-1", "control"}, {project + "-proxy-1", "proxy"}} {
		if err := connectSidecar(ctx, c, name, peer.container, peer.alias); err != nil {
			return nil, fmt.Errorf("connect %s to %s: %w", peer.container, name, err)
		}
	}
	ok = true
	return func(ctx context.Context) error { return removeSidecarNetwork(ctx, c, project, name) }, nil
}

// removeSidecarNetwork detaches the sidecars from a network and removes it. The engine's endpoint bookkeeping can lag a
// container's removal, so an engine that still sees endpoints is asked again briefly; an already absent network is fine.
func removeSidecarNetwork(ctx context.Context, c *engine.Client, project, network string) error {
	return RetryUntil(ctx, 45*time.Second, 200*time.Millisecond, func() (bool, error) {
		for _, sidecar := range []string{"control", "proxy"} {
			_ = c.API.NetworkDisconnect(ctx, network, project+"-"+sidecar+"-1", true) // best effort cleanup
		}
		err := c.API.NetworkRemove(ctx, network)
		if err == nil || cerrdefs.IsNotFound(err) || strings.Contains(err.Error(), "no such network") || strings.Contains(err.Error(), "network not found") {
			return true, nil
		}
		return false, err
	})
}

// RetryUntil repeats f until it reports done, or the timeout passes or ctx ends. A positive wait sleeps that long between
// attempts; zero starts at 50ms and doubles up to 1s. f's error is kept as the last failure for the caller that runs out
// of time; done with a non-nil error stops with that error at once.
func RetryUntil(ctx context.Context, timeout, wait time.Duration, f func() (done bool, err error)) error {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	delay := wait
	if delay <= 0 {
		delay = 50 * time.Millisecond
	}
	var lastErr error
	for {
		done, err := f()
		if done {
			return err
		}
		lastErr = err
		if !deadline.IsZero() && time.Now().After(deadline) {
			if lastErr != nil {
				return lastErr
			}
			return nil
		}
		if ctx.Err() != nil {
			if lastErr != nil {
				return lastErr
			}
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return lastErr
			}
			return ctx.Err()
		case <-time.After(delay):
		}
		if wait <= 0 {
			delay = min(delay*2, time.Second)
		}
	}
}
