// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/egzo-ai/egzo/internal/engine"
)

// RemoveOptions say how instances are removed.
type RemoveOptions struct {
	Force    bool // running ones too
	KeepData bool // leave the home, its disk image, the worktrees and the branches, for a spawn with Reuse
}

// CheckRemovable says why the instances of names cannot be removed, or nil. removed is what FindRemoved found: a name with no instance can
// still have data to delete.
func CheckRemovable(observed Observed, removed []RemovedAgent, names []string, options RemoveOptions) error {
	for _, name := range names {
		instance, ok := observed.Instance(name)
		switch {
		case ok && instance.State == "running" && !options.Force:
			return fmt.Errorf("instance %q is running: stop it first (egzo stop %s) or use --force", name, name)
		case ok:
		case !slices.ContainsFunc(removed, func(r RemovedAgent) bool { return r.Name == name }):
			return fmt.Errorf("no instance %q in this project, and none that left data (instances: %s)", name, strings.Join(observed.InstanceNames(), ", "))
		case options.KeepData:
			return fmt.Errorf("instance %q is removed already: only its data is left", name)
		}
	}
	return nil
}

// RemoveInstances removes instances: the container, its registration in control and in the proxy, its network, and unless KeepData, its data:
// the home with its disk image, the worktrees, and the branches egzo/<name>, whose commits that are on no branch of the remote it names. A
// name whose instance is gone has only data to remove, so that a removal that failed partway is finished by asking again. Nothing is removed
// unless every name can be (CheckRemovable); one that fails then does not stop the others. env.Image must be of this release. It returns the
// names it removed.
func RemoveInstances(ctx context.Context, c *engine.Client, observed Observed, env PrepEnv, project, dir string, names []string, options RemoveOptions, out io.Writer) (removed []string, err error) {
	out = &lockedWriter{w: out}
	var gone []RemovedAgent
	if slices.ContainsFunc(names, func(name string) bool { _, ok := observed.Instance(name); return !ok }) {
		if gone, err = FindRemoved(ctx, c, env, observed, project, dir); err != nil {
			return nil, err
		}
	}
	if err := CheckRemovable(observed, gone, names, options); err != nil {
		return nil, err
	}
	var failed []error
	for _, name := range names {
		if ctx.Err() != nil {
			failed = append(failed, ctx.Err())
			break
		}
		if instance, ok := observed.Instance(name); ok {
			if err := removeContainers(ctx, c, observed, project, instance, out); err != nil {
				failed = append(failed, err)
				continue
			}
		}
		if !options.KeepData {
			if err := removeData(ctx, c, observed, env, project, dir, name, out); err != nil {
				failed = append(failed, fmt.Errorf("%w\nthe data of %s is not all deleted: once that is solved, `egzo agent rm %s` deletes the rest", err, name, name))
				continue
			}
		}
		removed = append(removed, name)
	}
	return removed, errors.Join(failed...)
}

// removeContainers removes what an instance runs on: its containers, its registrations and its network.
func removeContainers(ctx context.Context, c *engine.Client, observed Observed, project string, instance Instance, out io.Writer) error {
	var agents, relays, networks []Resource
	for _, r := range slices.Concat(observed.Resources, observed.Replaced) {
		switch {
		case r.Instance != instance.Name:
		case r.Type == "container" && r.Kind == kindAgent:
			agents = append(agents, r)
		case r.Type == "container" && r.Kind == kindRelay:
			relays = append(relays, r)
		case r.Type == "network":
			networks = append(networks, r)
		}
	}
	// The container goes first: while it runs it can still report to control, which would bring a
	// forgotten agent back.
	for _, container := range append(agents, relays...) {
		fmt.Fprintf(out, "remove container %s\n", container.Name)
		if err := removeContainer(ctx, c, container.ID); err != nil {
			return fmt.Errorf("remove container %s: %w", container.Name, err)
		}
	}
	if proxy := observed.find("container", project+"-proxy-1"); proxy != nil && proxy.State == "running" {
		if err := unbindProxy(ctx, c, project, instance.ID); err != nil {
			return fmt.Errorf("unbind %s in the proxy: %w", instance.Name, err)
		}
	}
	if control := observed.find("container", project+"-control-1"); control != nil && control.State == "running" {
		if err := unregisterControl(ctx, c, project, instance.ID); err != nil {
			return fmt.Errorf("unregister %s: %w", instance.Name, err)
		}
	}
	for _, network := range networks {
		fmt.Fprintf(out, "remove network %s\n", network.Name)
		if err := removeSidecarNetwork(ctx, c, project, network.ID); err != nil {
			return fmt.Errorf("remove network %s: %w", network.Name, err)
		}
	}
	return nil
}

// removeData deletes what a name with no container has: its volumes, then its branches, which hold the work of its worktrees, then its disk
// image. What fails is left whole, and a second call goes on from there.
func removeData(ctx context.Context, c *engine.Client, observed Observed, env PrepEnv, project, dir, name string, out io.Writer) error {
	home := homeVolume(project, name)
	keys := diskKeys(ctx, c, observed, project, []string{home}) // while the volume can say its mountpoint
	var failed []error
	for _, r := range observed.Resources {
		if r.Type != "volume" || r.Instance != name {
			continue
		}
		if r.Kind == kindWorkspace { // a file helper shows no home volume
			if err := RemoveFileHelpers(ctx, c, project, []string{r.Name}); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "remove volume %s\n", r.Name)
		if err := removeVolume(ctx, c, project, r.Name); err != nil {
			failed = append(failed, fmt.Errorf("remove volume %s: %w", r.Name, err))
		}
	}
	if _, ok := keys[home]; !ok && observed.find("volume", DisksVolume(project)) != nil {
		keys[home] = "" // no volume: its image can be there without it
	}
	imagesErr := forgetDisks(context.WithoutCancel(ctx), c, env, observed, project, dir, keys, false, out) // only of a volume that went
	if len(failed) > 0 {
		return errors.Join(append(failed, imagesErr)...)
	}
	deleted, branchesErr := discardBranches(ctx, c, env, project, dir, baseWorkspaces(observed), []string{name})
	for _, workspace := range sortedKeys(deleted) {
		for _, branch := range deleted[workspace] {
			unpushed := ""
			if branch.Unpushed == nil {
				unpushed = ", which git could not read"
			} else if *branch.Unpushed > 0 {
				unpushed = fmt.Sprintf(", with %d commit(s) that were not pushed", *branch.Unpushed)
			}
			fmt.Fprintf(out, "delete branch %s of workspace %s (was %.12s)%s\n", branch.Name, workspace, cmp.Or(branch.Commit, "damaged"), unpushed)
		}
	}
	return errors.Join(imagesErr, branchesErr)
}
