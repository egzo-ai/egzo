// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"

	"github.com/egzo-ai/egzo/internal/engine"
)

// PrepSpec is a short-lived container that does one job for the CLI and is removed afterwards:
// cloning a repository, handing a volume to the agent's user, checking a clone before it is deleted.
type PrepSpec struct {
	Image    string
	Cmd      []string
	User     string // "" runs as the image's user (root)
	CapAdd   []string
	Env      []string
	Mounts   []MountSpec
	Network  string // "" has no network at all
	Identity engine.Identity
	Timeout  time.Duration
	// Runtime is the OCI runtime it runs under: "" is the engine's default, as for every prep container but a probe of a runtime.
	Runtime string
}

// RunPrep runs a prep container to completion and returns what it printed. A non-zero exit is an
// error carrying that output.
func RunPrep(ctx context.Context, c *engine.Client, spec PrepSpec) (string, error) {
	if spec.Timeout == 0 {
		spec.Timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	config := &container.Config{Image: spec.Image, Cmd: strslice.StrSlice(spec.Cmd), User: spec.User, Env: spec.Env, Labels: spec.Identity.Labels()}
	host := &container.HostConfig{
		CapDrop:     strslice.StrSlice{"ALL"},
		CapAdd:      strslice.StrSlice(spec.CapAdd),
		SecurityOpt: []string{"no-new-privileges"},
		Init:        boolPointer(true),
		Runtime:     spec.Runtime,
	}
	if spec.Network == "" {
		host.NetworkMode = "none"
	} else {
		host.NetworkMode = container.NetworkMode(spec.Network)
	}
	for _, m := range spec.Mounts {
		kind := mount.TypeVolume
		if m.Bind {
			kind = mount.TypeBind
		}
		mounted := mount.Mount{Type: kind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly}
		if m.Bind && m.Create {
			mounted.BindOptions = &mount.BindOptions{CreateMountpoint: true}
		}
		host.Mounts = append(host.Mounts, mounted)
	}
	var networking *network.NetworkingConfig
	if spec.Network != "" {
		networking = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{spec.Network: {}}}
	}
	created, err := c.API.ContainerCreate(ctx, config, host, networking, nil, "")
	if err != nil {
		return "", err
	}
	defer func() {
		// the caller's context may be the thing that ended
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_ = c.API.ContainerRemove(cleanup, created.ID, container.RemoveOptions{Force: true}) // best effort cleanup
	}()
	if err := c.API.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		return "", err
	}
	waiting, errs := c.API.ContainerWait(ctx, created.ID, container.WaitConditionNotRunning)
	var exit int64
	select {
	case result := <-waiting:
		exit = result.StatusCode
	case err := <-errs:
		return "", err
	case <-ctx.Done():
		return "", ctx.Err()
	}
	stdout, stderr := prepLogs(context.WithoutCancel(ctx), c, created.ID)
	if exit != 0 {
		return stdout, fmt.Errorf("%s", strings.TrimSpace(stderr+"\n"+stdout))
	}
	// Only standard output is the job's answer: what git or anything else says on standard error is a
	// diagnostic, never something to parse.
	return stdout, nil
}

func prepLogs(ctx context.Context, c *engine.Client, id string) (stdout, stderr string) {
	reader, err := c.API.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return "", ""
	}
	defer func() { _ = reader.Close() }() // read only
	var out, errs bytes.Buffer
	_, _ = engine.Demux(&out, &errs, reader)
	return out.String(), errs.String()
}

func boolPointer(b bool) *bool { return &b }

// chownVolumes hands volumes to the user agents run as. It runs after an agent's container is
// created and before it starts: the engine makes the container's working directory, and when that
// directory is a volume's mount point it gives it to root, undoing any earlier chown.
func chownVolumes(ctx context.Context, c *engine.Client, image, owner string, volumes []string, id engine.Identity) error {
	if len(volumes) == 0 || owner == "" {
		return nil
	}
	if err := ensureImage(ctx, c, image); err != nil {
		return err
	}
	cmd := []string{"/egzo", "prep", "chown", owner}
	var mounts []MountSpec
	for i, name := range volumes {
		target := fmt.Sprintf("/volume%d", i)
		cmd = append(cmd, target)
		mounts = append(mounts, MountSpec{Source: name, Target: target})
	}
	_, err := RunPrep(ctx, c, PrepSpec{
		Image:    image,
		Cmd:      cmd,
		CapAdd:   []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"},
		Mounts:   mounts,
		Identity: engine.Identity{Project: id.Project, Service: "prep", Kind: "prep", ProjectDir: id.ProjectDir},
		Timeout:  time.Minute,
	})
	if err != nil {
		return fmt.Errorf("give %s to %s: %w", strings.Join(volumes, ", "), owner, err)
	}
	return nil
}
