// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/container"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/harness"
)

// replacedSuffix ends the name of a container that a recreate set aside: it is removed once the new one is up, and gets its name back when
// that fails. An instance's name has no dot, so this is never another instance's container.
const replacedSuffix = ".old"

// RecreateInstance makes the container of an instance again from its published template, on the data it has: its home, disk image, worktrees
// and branches. It stays the same instance: its id, its token, its network, its messages and who started it. What is in the container
// besides the volumes goes. One that is stopped stays stopped. When the new container does not come up, the old one is put back.
func RecreateInstance(ctx context.Context, c *engine.Client, project, dir, name string, out io.Writer) error {
	out = &lockedWriter{w: out}
	observed, err := Observe(ctx, c, project)
	if err != nil {
		return err
	}
	published, err := ReadPublished(ctx, c, project)
	if err != nil {
		return err
	}
	instance, ok := observed.Instance(name)
	if !ok {
		return fmt.Errorf("no instance %q in this project (instances: %s)", name, strings.Join(observed.InstanceNames(), ", "))
	}
	template, ok := published.Templates[instance.Template]
	if !ok {
		return fmt.Errorf("%s was made from the template %q, which is gone (templates: %s): `egzo agent rm %s` removes it", name, instance.Template,
			templateNamesList(published), name)
	}
	old := instanceContainers(observed, name)
	if old.agent == nil {
		return fmt.Errorf("the container of %s is gone: `egzo agent rm --keep-data %s`, then `egzo agent spawn %s %s --reuse`", name, name, instance.Template, name)
	}
	identity, err := identityOf(ctx, c, instance, *old.agent, template)
	if err != nil {
		return err
	}
	plan, err := planInstance(ctx, c, project, dir, published, name, identity)
	if err != nil {
		return err
	}

	if isUp(instance.State) && isWorking(ctx, c, project, instance.ID) {
		fmt.Fprintf(out, "recreate %s (it was working)\n", name)
	} else {
		fmt.Fprintf(out, "recreate %s\n", name)
	}
	for _, stray := range old.strays { // of a recreate that was cut short after it made the new container
		if err := removeContainer(ctx, c, stray.ID); err != nil {
			return fmt.Errorf("remove container %s: %w", stray.Name, err)
		}
	}
	var undo undoStack
	if err := recreateSteps(ctx, c, observed, plan, old, &undo, out); err != nil {
		undo.run(context.WithoutCancel(ctx))
		return fmt.Errorf("recreate %s: %w", name, err)
	}
	for _, r := range old.all() {
		if err := removeContainer(context.WithoutCancel(ctx), c, r.ID); err != nil { // stopped, and the next recreate or rm removes it
			fmt.Fprintf(out, "warning: the old container of %s was not removed: %v\n", name, err)
		}
	}
	return nil
}

// isWorking asks control whether the agent last said it was working. Best effort: it is only told to people.
func isWorking(ctx context.Context, c *engine.Client, project, id string) bool {
	reply, err := ControlRequest(ctx, c, project, "GET", "/v1/agents", nil)
	if err != nil {
		return false
	}
	var agents []struct{ ID, Activity string }
	if json.Unmarshal(reply, &agents) != nil {
		return false
	}
	return slices.ContainsFunc(agents, func(a struct{ ID, Activity string }) bool { return a.ID == id && a.Activity == "working" })
}

// outdated are the instances that do not match the templates `up` publishes: what it does about them, as compose does about its services.
type outdated struct {
	recreate []Instance
	orphans  []Instance // their template is gone
	lost     []Instance // their container is gone: nothing to recreate
}

func outdatedOf(observed Observed, published Published, opts Options) outdated {
	var found outdated
	for _, instance := range StaleInstances(observed, published) {
		_, ok := published.Templates[instance.Template]
		switch {
		case !ok:
			found.orphans = append(found.orphans, instance)
		case instance.State == "missing":
			found.lost = append(found.lost, instance)
		case !opts.NoRecreate:
			found.recreate = append(found.recreate, instance)
		}
	}
	return found
}

// changes says whether converge does anything but warn.
func (o outdated) changes(opts Options) bool {
	return len(o.recreate) > 0 || opts.RemoveOrphans && len(o.orphans) > 0
}

// losses lists the instances that would lose something by what converge does to them.
func (o outdated) losses(ctx context.Context, c *engine.Client, observed Observed, published Published, project, dir string, opts Options) ([]recreateLoss, error) {
	losses, err := recreateLosses(ctx, c, PrepEnv{Image: opts.Image, User: AgentUser(c)}, observed, published, project, dir, o.recreate)
	if err != nil || !opts.RemoveOrphans {
		return losses, err
	}
	for _, instance := range o.orphans {
		if isUp(instance.State) {
			losses = append(losses, recreateLoss{instance: instance.Name, running: true})
		}
	}
	return losses, nil
}

// converge recreates and removes one instance after the other. One that fails is left as it was and does not keep the others from theirs.
func (o outdated) converge(ctx context.Context, c *engine.Client, observed Observed, losses []recreateLoss, project, dir string, opts Options, out, warnings io.Writer) error {
	for _, instance := range o.lost {
		fmt.Fprintf(warnings, "warning: the container of %s is gone: `egzo agent rm --keep-data %s`, then `egzo agent spawn %s %s --reuse` brings it back\n",
			instance.Name, instance.Name, instance.Template, instance.Name)
	}
	var orphans []string
	for _, instance := range o.orphans {
		orphans = append(orphans, instance.Name)
		if !opts.RemoveOrphans {
			fmt.Fprintf(warnings, "warning: %s was made from the template %q, which is gone, and the access it gave with it: it may reach nothing any more. Put the template back, or remove it with --remove-orphans, which keeps its data\n",
				instance.Name, instance.Template)
		}
	}
	if !opts.RemoveOrphans {
		orphans = nil
	}
	if opts.DryRun {
		for _, instance := range o.recreate {
			fmt.Fprintf(out, "would recreate %s%s\n", instance.Name, reasonOf(losses, instance.Name))
		}
		for _, name := range orphans {
			fmt.Fprintf(out, "would remove %s%s\n", name, reasonOf(losses, name))
		}
		return nil
	}
	var failures []error
	for _, instance := range o.recreate {
		if err := RecreateInstance(ctx, c, project, dir, instance.Name, out); err != nil {
			failures = append(failures, err)
		}
	}
	if len(orphans) > 0 {
		env := PrepEnv{Image: opts.Image, User: AgentUser(c)}
		if _, err := RemoveInstances(ctx, c, observed, env, project, dir, orphans, RemoveOptions{Force: true, KeepData: true}, out); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// oldContainers are the containers an instance has before a recreate. strays are what an earlier one set aside and did not remove.
type oldContainers struct {
	agent, relay *Resource
	strays       []Resource
}

func (o oldContainers) all() []Resource {
	var all []Resource
	for _, r := range []*Resource{o.agent, o.relay} {
		if r != nil {
			all = append(all, *r)
		}
	}
	return all
}

// instanceContainers finds an instance's agent and relay. A container set aside stands for the instance when it has no successor.
func instanceContainers(observed Observed, name string) oldContainers {
	var found oldContainers
	for _, r := range observed.Resources {
		switch {
		case r.Type != "container" || r.Instance != name:
		case r.Kind == kindAgent:
			found.agent = &r
		case r.Kind == kindRelay:
			found.relay = &r
		}
	}
	for _, r := range observed.Replaced {
		if r.Instance == name {
			found.strays = append(found.strays, r)
		}
	}
	return found
}

// identityOf reads back what an instance was spawned with. Its labels say most of it, and its environment the rest.
func identityOf(ctx context.Context, c *engine.Client, instance Instance, old Resource, template Template) (InstanceIdentity, error) {
	inspected, err := c.API.ContainerInspect(ctx, old.ID)
	if err != nil {
		return InstanceIdentity{}, fmt.Errorf("inspect container %s: %w", old.Name, err)
	}
	var env []string
	if inspected.Config != nil {
		env = inspected.Config.Env
	}
	_, hasAHP := harness.AHPModeOf(template.Agent.Harness) // the template can have another harness now
	return InstanceIdentity{
		ID: instance.ID, Template: instance.Template, Actor: instance.Actor, Principal: instance.Principal, TemplateHash: template.Hash,
		StarterName: envValue(env, harness.StarterNameEnv), Unattended: envValue(env, harness.UnattendedEnv) == "1",
		AHP: old.AHP && hasAHP, GitIdentity: instance.GitIdentity,
	}, nil
}

// recreateSteps does first all that can be done beside the old container, so that the agent is away as short as possible and a failure there
// leaves it as it is. undo puts the old containers back.
func recreateSteps(ctx context.Context, c *engine.Client, observed Observed, p spawnPlan, old oldContainers, undo *undoStack, out io.Writer) error {
	id := p.identity.ID
	byID, err := fetchTokens(ctx, c, p.project+"-control-1", []string{id})
	if err != nil {
		return err
	}
	tokens := map[string]string{p.name: byID[id]}
	if err := bindProxy(ctx, c, p.project, id, byID[id], p.template.Agent.ProfileName()); err != nil {
		return err
	}
	if err := ControlPushAccess(ctx, c, p.project, id, p.template); err != nil {
		return err
	}
	if err := ControlPushIdentity(ctx, c, p.project, id, p.templateName, p.template, p.identity); err != nil {
		return err
	}
	spec, err := p.container(tokens)
	if err != nil {
		return err
	}
	if err := ensureImage(ctx, c, spec.Image); err != nil {
		return err
	}

	// The data stays as it is. Only what the template asks for and the instance has not yet is made.
	var missing []Worktree
	for _, worktree := range p.worktrees {
		if observed.find("volume", worktree.Volume) == nil {
			missing = append(missing, worktree)
		}
	}
	if err := RunWorktreePreps(ctx, c, p.view, p.dir, p.env, p.identity, tokens, missing, WorktreeOptions{Reuse: true}, out); err != nil {
		return err
	}
	if err := EnsureDirectoryVolumes(ctx, c, p.env, p.view, p.dir, DirectoryWorkspacesOf(p.view, p.view.Agents[p.name])...); err != nil {
		return err
	}
	for _, volume := range p.resources.Volumes {
		made := observed.find("volume", volume.Name) == nil
		if made {
			action := Action{Verb: "create", Type: "volume", Name: volume.Name}
			fmt.Fprintln(out, action)
			if err := run(ctx, c, p.resources, action); err != nil {
				return fmt.Errorf("%s: %w", action, err)
			}
			undo.add(func(ctx context.Context) { _ = c.API.VolumeRemove(ctx, volume.Name, true) }) // best effort cleanup
			if err := prepareWorkspaceRoot(ctx, c, p); err != nil {
				return err
			}
		}
		p.own = append(p.own, diskVolume{name: volume.Name, target: homeDir, made: made})
	}
	disks, err := prepareDisks(ctx, c, p, p.own, out)
	if err != nil {
		return err
	}
	var oldIDs []string
	for _, r := range old.all() {
		oldIDs = append(oldIDs, r.ID)
	}
	if err := checkDiskUsers(ctx, c, disks, oldIDs...); err != nil {
		return err
	}

	for _, r := range old.all() {
		if err := setAside(ctx, c, r, undo, out); err != nil {
			return err
		}
	}
	running := isUp(old.agent.State)
	var addresses map[string]string
	if hasRelay(p.view, p.name) {
		if addresses, err = startRelay(ctx, c, p, tokens, undo, out); err != nil {
			return err
		}
	}
	if err := putControlPorts(ctx, c, p.project, id, p.view.Agents[p.name].Ports, addresses); err != nil {
		return err
	}
	fmt.Fprintln(out, Action{Verb: "create", Type: "container", Name: spec.Name})
	create := createContainerSpec
	if running {
		create = createContainer
	}
	made, err := create(ctx, c, spec, p.resources.PrepImage)
	if made != "" {
		undo.add(func(ctx context.Context) { _ = removeContainer(ctx, c, made) }) // best effort cleanup
	}
	if err != nil {
		return fmt.Errorf("create container %s: %w", spec.Name, err)
	}
	if running {
		checkDisks(ctx, c, p, made, disks, out)
	}
	return nil
}

// setAside stops a container and takes its name away, so that another can have it.
func setAside(ctx context.Context, c *engine.Client, r Resource, undo *undoStack, out io.Writer) error {
	running := isUp(r.State)
	if running {
		fmt.Fprintf(out, "stop container %s\n", r.Name)
		undo.add(func(ctx context.Context) { _ = c.API.ContainerStart(ctx, r.ID, container.StartOptions{}) }) // best effort: it ran before
		// Podman does not stop a paused container
		if r.State == "paused" {
			if err := c.API.ContainerUnpause(ctx, r.ID); err != nil {
				return fmt.Errorf("unpause container %s: %w", r.Name, err)
			}
		}
		timeout := stopTimeoutSeconds
		if err := c.API.ContainerStop(ctx, r.ID, container.StopOptions{Timeout: &timeout}); err != nil {
			return fmt.Errorf("stop container %s: %w", r.Name, err)
		}
	}
	name := strings.TrimSuffix(r.Name, replacedSuffix)
	undo.add(func(ctx context.Context) { _ = c.API.ContainerRename(ctx, r.ID, name) }) // best effort: it runs under either name
	if name == r.Name {
		if err := c.API.ContainerRename(ctx, r.ID, name+replacedSuffix); err != nil {
			return fmt.Errorf("rename container %s: %w", r.Name, err)
		}
	}
	return nil
}

// splitReplaced moves the containers a recreate set aside whose successor is there to Replaced: one instance has one agent.
func (o *Observed) splitReplaced() {
	all := o.Resources
	o.Resources = nil
	for _, r := range all {
		name, aside := strings.CutSuffix(r.Name, replacedSuffix)
		if aside && slices.ContainsFunc(all, func(other Resource) bool { return other.Name == name }) {
			o.Replaced = append(o.Replaced, r)
		} else {
			o.Resources = append(o.Resources, r)
		}
	}
}
