// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/container"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/harness"
	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// SpawnRequest says what to spawn.
type SpawnRequest struct {
	Template string
	// Name is the instance's name; empty gives `<template>-<n>`.
	Name string
	// Actor is who asks: "operator" for the CLI, "user:<id>" for a hub user, "agent:<instance id>" for an agent of the project
	// (through the link). The agent is told it started it.
	Actor string
	// Principal is who the instance works for in the end (the label ai.egzo.principal): for an agent:<instance id> actor, its parent's principal,
	// which it needs; otherwise empty, which is the actor.
	Principal string
	// StarterName is what the agent calls its starter besides its id: a hub user's or a parent agent's name. Empty for the operator.
	StarterName string
	// Task is what the agent starts on. Typed as its first prompt, as if the starter had typed it; with Unattended, sent as a request from
	// the starter instead, and the agent is told nobody reads its terminal. Unattended needs a task.
	Task       string
	Subject    string // the task's, for an unattended agent
	Unattended bool
	// AHP spawns the agent in AHP mode: its harness serves the chat of its main session over the Agent Host Protocol, which the project's
	// link carries to the hub. Only a harness that has an AHP mode takes it, and the instance keeps it for its life.
	AHP bool
	// ParentAHP says the parent agent is in AHP mode: its child is too when its harness has one, and is spawned without it when not.
	ParentAHP bool
	// GitIdentity is the commit identity fixed at spawn (user.name / user.email through GIT_CONFIG_COUNT) and whether the agent's
	// instructions may add a Co-authored-by: trailer. Nil when no identity is set. An agent without a git workspace only keeps it for
	// the agents it spawns, and it is dropped when none of those can have a git workspace either (gitident.Wanted).
	GitIdentity *gitident.Identity
	// NoFetch makes the worktrees from the base clones as they are, without fetching first.
	NoFetch bool
	// Reuse continues with a worktree or a branch an earlier instance of the name left, instead of refusing it.
	Reuse bool
}

// Spawned is the instance a spawn made.
type Spawned struct {
	Name      string
	ID        string
	Template  string
	Container string
	Actor     string
	// TemplateHash is the hash of the template the instance was made from.
	TemplateHash string
}

// ExistsError is what a spawn answers when the name is taken by an instance.
type ExistsError struct {
	Name     string
	Template string
}

func (e *ExistsError) Error() string {
	return fmt.Sprintf("instance %q already exists (from template %q); nothing was changed", e.Name, e.Template)
}

// NotUpError means the infrastructure a spawn needs is not running.
type NotUpError struct{ Sidecar, State string }

func (e *NotUpError) Error() string {
	if e.State == "" {
		return fmt.Sprintf("the project is not up: the %s does not exist: run `egzo project up` first", e.Sidecar)
	}
	return fmt.Sprintf("the project is not up: the %s is %s: run `egzo project up` first", e.Sidecar, e.State)
}

// Spawn makes an instance from a template `up` published. It never reads the project file and never
// reads a secret: the proxy already holds the profiles, and the instance is only bound to one. A spawn
// that fails removes what it created, and never a worktree that holds work.
func Spawn(ctx context.Context, c *engine.Client, project, dir string, req SpawnRequest, out io.Writer) (Spawned, error) {
	observed, err := Observe(ctx, c, project)
	if err != nil {
		return Spawned{}, err
	}
	if dir != "" {
		if err := CheckOwnership(observed, project, dir); err != nil {
			return Spawned{}, err
		}
	}
	for _, name := range []string{"control", "proxy"} {
		r := observed.find("container", project+"-"+name+"-1")
		switch {
		case r == nil:
			return Spawned{}, &NotUpError{Sidecar: name}
		case r.State != "running":
			return Spawned{}, &NotUpError{Sidecar: name, State: r.State}
		}
	}
	published, err := ReadPublished(ctx, c, project)
	if err != nil {
		return Spawned{}, err
	}
	template, ok := published.Templates[req.Template]
	if !ok {
		return Spawned{}, fmt.Errorf("no template %q is published (templates: %s); a template added to egzo.yaml needs `egzo project up`",
			req.Template, templateNamesList(published))
	}
	if err := CheckExternalVolumes(ctx, c, template.Workspaces); err != nil {
		return Spawned{}, err
	}
	env := PrepEnv{Image: published.Image, User: published.User}
	if dir == "" {
		dir = published.Dir
	}
	name := req.Name
	if name == "" {
		if name, err = freeName(ctx, c, env, observed, project, dir, req.Template, template.Workspaces); err != nil {
			return Spawned{}, err
		}
	}
	if err := config.CheckInstanceName(name, published.Names()); err != nil {
		return Spawned{}, err
	}
	if existing, ok := observed.Instance(name); ok {
		return Spawned{}, &ExistsError{Name: name, Template: existing.Template}
	}
	for _, taken := range []struct{ kind, name string }{
		{"container", InstanceContainer(project, name)}, {"network", InstanceNetwork(project, name)},
	} {
		if r := observed.find(taken.kind, taken.name); r != nil {
			return Spawned{}, fmt.Errorf("the name %q is taken: the %s %s already exists", name, taken.kind, r.Name)
		}
	}
	// The home of an instance whose removal did not finish is taken up again by a spawn of the name;
	// a volume of that name that is not an instance's home is something else's.
	if r := observed.find("volume", homeVolume(project, name)); r != nil && r.Instance != name {
		return Spawned{}, fmt.Errorf("the name %q is taken: the volume %s already exists", name, r.Name)
	}
	actor := req.Actor
	if actor == "" {
		actor = "operator"
	}
	if !names.Actor(actor, "user", "agent") {
		return Spawned{}, fmt.Errorf("invalid actor %q: use operator, user:<id> or agent:<instance id>", actor)
	}
	principal, err := principalOf(req, actor)
	if err != nil {
		return Spawned{}, err
	}
	if err := checkStart(req, actor); err != nil {
		return Spawned{}, err
	}
	ahp, err := ahpMode(req, template.Agent.Harness)
	if err != nil {
		return Spawned{}, err
	}

	if runtime := template.Agent.Runtime; runtime != nil {
		runtimes, err := c.Runtimes(ctx)
		if err != nil {
			return Spawned{}, fmt.Errorf("cannot list the engine's runtimes: %w", err)
		}
		if !engine.HasRuntime(runtimes, runtime.Name) {
			return Spawned{}, fmt.Errorf("template %q runs under runtime %q, which the engine does not have (its runtimes: %s)",
				req.Template, runtime.Name, engine.RuntimeNames(runtimes))
		}
	}

	instances := map[string]string{name: req.Template}
	view := published.View(instances)
	gitIdentity := req.GitIdentity
	if gitIdentity != nil && !wantsGitIdentity(published, req.Template) {
		gitIdentity = nil
	}
	identity := InstanceIdentity{ID: NewInstanceID(), Template: req.Template, Actor: actor, Principal: principal, TemplateHash: template.Hash, StarterName: req.StarterName,
		Unattended: req.Unattended, AHP: ahp, GitIdentity: gitIdentity}
	// The resources first: their specs do not depend on the token, which only exists once the instance is
	// registered, and the registration must wait until the network has decided who wins a race.
	desired, err := DesireInstance(view, dir, published.inputs(instances, map[string]string{}, nil), name, identity)
	if err != nil {
		return Spawned{}, err
	}
	worktrees := PlanWorktrees(view, name)
	if err := CheckWorktrees(ctx, c, env, project, dir, worktrees, req.Reuse); err != nil {
		return Spawned{}, err
	}
	homeExisted := observed.find("volume", homeVolume(project, name)) != nil
	var own []diskVolume // the volumes that can be disks, and whether this spawn makes them
	for _, volume := range desired.Volumes {
		own = append(own, diskVolume{name: volume.Name, target: homeDir, made: !homeExisted})
	}

	var undo undoStack
	spawned := Spawned{Name: name, ID: identity.ID, Template: req.Template, Container: InstanceContainer(project, name), Actor: actor, TemplateHash: template.Hash}
	plan := spawnPlan{
		project: project, dir: dir, name: name, published: published, view: view, template: template, templateName: req.Template, resources: desired,
		env: env, identity: identity, worktrees: worktrees, homeExisted: homeExisted, own: own, options: WorktreeOptions{NoFetch: req.NoFetch, Reuse: req.Reuse},
		task: req.Task, subject: req.Subject,
		container: func(tokens map[string]string) (ContainerSpec, error) {
			inputs := published.inputs(instances, tokens, nil)
			inputs.SignIns = map[string]map[string]string{name: signInEnv(ctx, c, project, view, name)}
			standIns, err := standInEnv(ctx, c, project, template.Profile, identity.ID, name) // the proxy has bound the instance by now
			if err != nil {
				return ContainerSpec{}, err
			}
			if identity.GitIdentity != nil && templateHasGitWorkspace(template) { // without one it only passes the identity on
				if standIns == nil {
					standIns = map[string]string{}
				}
				gitIdentityEnv(standIns, *identity.GitIdentity)
			}
			inputs.StandIns = map[string]map[string]string{name: standIns}
			full, err := DesireInstance(view, dir, inputs, name, identity)
			if err != nil {
				return ContainerSpec{}, err
			}
			return full.Containers[0], nil
		},
		relay: func(tokens map[string]string, input RelayInput) (ContainerSpec, error) {
			inputs := published.inputs(instances, tokens, nil)
			inputs.Relay = map[string]RelayInput{name: input}
			full, err := DesireInstance(view, dir, inputs, name, identity)
			if err != nil {
				return ContainerSpec{}, err
			}
			return full.Containers[1], nil
		},
	}
	if err := spawnSteps(ctx, c, plan, &undo, out); err != nil {
		cleanup := context.WithoutCancel(ctx)
		undo.run(cleanup)
		// Another spawn of the same name may have won the race. The network is the arbiter: its name is the
		// first thing a spawn creates, so a spawn that created nothing lost, and says so instead of the clash.
		if again, observeErr := Observe(cleanup, c, project); observeErr == nil {
			if existing, ok := again.Instance(name); ok && undo.empty() {
				return Spawned{}, &ExistsError{Name: name, Template: existing.Template}
			}
		}
		return Spawned{}, err
	}
	return spawned, nil
}

// ahpMode says whether the instance is spawned in AHP mode. Asked for, it needs a harness that has one; inherited from the parent, it
// applies only where the harness has one.
func ahpMode(req SpawnRequest, harnessName string) (bool, error) {
	_, has := harness.AHPModeOf(harnessName)
	if req.AHP && !has {
		return false, fmt.Errorf("template %q runs %s, which has no AHP mode (harnesses with one: %s)", req.Template, harnessName,
			strings.Join(harness.WithAHP(), ", "))
	}
	return req.AHP || req.ParentAHP && has, nil
}

// spawnPlan is everything spawnSteps needs.
type spawnPlan struct {
	project, dir, name string
	env                PrepEnv
	identity           InstanceIdentity
	task, subject      string // see SpawnRequest
	published          Published
	view               *config.Resolved
	template           Template
	templateName       string
	resources          Desired // the network, the home volume and the attachments
	worktrees          []Worktree
	options            WorktreeOptions
	homeExisted        bool
	own                []diskVolume // the instance's home and clones
	// localAddresses maps a port name to the address people use on the local machine, for an instance that has a relay.
	localAddresses map[string]string
	// relay builds the instance's relay, for the host ports chosen; it is only called for an instance that has one.
	relay func(tokens map[string]string, input RelayInput) (ContainerSpec, error)
	// container builds the container once the instance's token is known.
	container func(tokens map[string]string) (ContainerSpec, error)
}

// undoStack remembers what a spawn made, so that a failure removes exactly that.
type undoStack struct{ steps []func(context.Context) }

func (u *undoStack) add(step func(context.Context)) { u.steps = append(u.steps, step) }
func (u *undoStack) empty() bool                    { return len(u.steps) == 0 }
func (u *undoStack) run(ctx context.Context) {
	for i := len(u.steps) - 1; i >= 0; i-- {
		u.steps[i](ctx)
	}
}

// hasRelay says whether an instance gets a relay: it declares ports, and the project has local ports.
func hasRelay(view *config.Resolved, name string) bool {
	return view.LocalPorts != nil && len(view.Agents[name].Ports) > 0
}

func spawnSteps(ctx context.Context, c *engine.Client, p spawnPlan, undo *undoStack, out io.Writer) error {
	out = &lockedWriter{w: out}
	do := func(action Action) error {
		fmt.Fprintln(out, action)
		if err := run(ctx, c, p.resources, action); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		return nil
	}
	network := p.resources.Networks[0]
	if err := do(Action{Verb: "create", Type: "network", Name: network.Name}); err != nil {
		return err
	}
	undo.add(func(ctx context.Context) { _ = c.API.NetworkRemove(ctx, network.Name) })
	for _, volume := range p.resources.Volumes {
		if p.homeExisted {
			fmt.Fprintf(out, "reuse volume %s\n", volume.Name) // the instance's home, left by a removal that did not finish
			continue
		}
		if err := do(Action{Verb: "create", Type: "volume", Name: volume.Name}); err != nil {
			return err
		}
		undo.add(func(ctx context.Context) { _ = c.API.VolumeRemove(ctx, volume.Name, true) })
	}
	for _, attachment := range p.resources.Attachments {
		if err := do(Action{Verb: "connect", Type: "network", Name: network.Name, Peer: attachment.Container, Alias: attachment.Alias}); err != nil {
			return err
		}
		undo.add(func(ctx context.Context) { _ = c.API.NetworkDisconnect(ctx, network.Name, attachment.Container, true) })
	}

	// Registering makes the agent known and gives it a token of its own. Everything the sidecars keep of an agent is keyed by
	// its instance id, never by the name, which can come back.
	if err := registerControl(ctx, c, p.project, p.identity.ID, p.name); err != nil {
		return fmt.Errorf("register %s with the control sidecar: %w", p.name, err)
	}
	undo.add(func(ctx context.Context) { _ = unregisterControl(ctx, c, p.project, p.identity.ID) })
	byID, err := fetchTokens(ctx, c, p.project+"-control-1", []string{p.identity.ID})
	if err != nil {
		return err
	}
	tokens := map[string]string{p.name: byID[p.identity.ID]}
	if err := bindProxy(ctx, c, p.project, p.identity.ID, byID[p.identity.ID], p.template.Agent.ProfileName()); err != nil {
		return err
	}
	undo.add(func(ctx context.Context) { _ = unbindProxy(ctx, c, p.project, p.identity.ID) })
	// What the agent may reach, for its `access`: a new agent is told nothing more, it asks.
	if err := ControlPushAccess(ctx, c, p.project, p.identity.ID, p.template); err != nil {
		return err
	}
	if err := ControlPushIdentity(ctx, c, p.project, p.identity.ID, p.templateName, p.template, p.identity); err != nil {
		return err
	}
	// The task waits in control before the agent starts: it is the first thing the agent gets once it takes input.
	if err := controlTask(ctx, c, p.project, p.name, p.identity, p.task, p.subject); err != nil {
		return err
	}
	// The relay comes before the agent: it holds the host ports, and an agent whose ports could not be published is not worth starting. It
	// only needs the agent's network and a name to dial, and the agent is not up yet when the first connection comes.
	if hasRelay(p.view, p.name) {
		addresses, err := startRelay(ctx, c, p, tokens, undo, out)
		if err != nil {
			return err
		}
		p.localAddresses = addresses
	}
	if err := putControlPorts(ctx, c, p.project, p.identity.ID, p.view.Agents[p.name].Ports, p.localAddresses); err != nil {
		return err
	}

	if len(p.worktrees) > 0 {
		// The base is cloned and fetched through the proxy as the instance, so its network and its binding come
		// first. A worktree is never undone: it holds work.
		if err := RunWorktreePreps(ctx, c, p.view, p.dir, p.env, p.identity, tokens, p.worktrees, p.options, out); err != nil {
			return err
		}
	}

	if err := EnsureDirectoryVolumes(ctx, c, p.env, p.view, p.dir, DirectoryWorkspacesOf(p.view, p.view.Agents[p.name])...); err != nil {
		return err
	}
	disks, err := prepareDisks(ctx, c, p, p.own, out)
	if err != nil {
		return err
	}
	if err := prepareWorkspaceRoot(ctx, c, p); err != nil {
		return err
	}
	for _, d := range disks {
		if d.made && d.target == homeDir { // the home goes with a spawn that fails, and its image with it
			undo.add(func(ctx context.Context) {
				_, _ = runDisks(ctx, c, p.env, p.project, p.dir, DiskJob{Disks: []DiskEntry{{Name: d.name, Do: "forget"}}}) // best effort cleanup
			})
		}
	}
	if err := checkDiskUsers(ctx, c, disks); err != nil {
		return err
	}
	spec, err := p.container(tokens)
	if err != nil {
		return err
	}
	if err := ensureImage(ctx, c, spec.Image); err != nil {
		return err
	}
	fmt.Fprintln(out, Action{Verb: "create", Type: "container", Name: spec.Name})
	id, err := createContainer(ctx, c, spec, p.resources.PrepImage)
	if id != "" {
		undo.add(func(ctx context.Context) {
			timeout := stopTimeoutSeconds
			_ = c.API.ContainerStop(ctx, id, container.StopOptions{Timeout: &timeout}) // best effort cleanup
			_ = c.API.ContainerRemove(ctx, id, container.RemoveOptions{Force: true})   // best effort cleanup
		})
	}
	if err != nil {
		return fmt.Errorf("create container %s: %w", spec.Name, err)
	}
	checkDisks(ctx, c, p, id, disks, out)
	return nil
}

// freeName is `<template>-<n>` for the first n that no instance has and that no worktree volume or branch of an
// earlier instance is left under.
func freeName(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir, template string, workspaces map[string]config.ResolvedWorkspace) (string, error) {
	taken, err := leftOverNames(ctx, c, env, observed, project, dir, workspaces)
	if err != nil {
		return "", err
	}
	for _, name := range observed.InstanceNames() {
		taken[name] = true
	}
	for n := 1; ; n++ {
		if name := fmt.Sprintf("%s-%d", template, n); !taken[name] {
			return name, nil
		}
	}
}

// RemoveInstances removes instances: the container, its registration in control and in the proxy, its
// network and its home volume. Its worktrees stay, with what the agent left uncommitted in them, unless worktrees
// says to delete them too; the base clones forget only the worktrees that are deleted, so one that is kept is still
// a worktree for `agent spawn --reuse`. The branches stay either way. Nothing is removed unless every name is an
// instance and, without force, every instance is stopped. It returns the names it removed.
func RemoveInstances(ctx context.Context, c *engine.Client, observed Observed, env PrepEnv, project, dir string, names []string, force, worktrees bool, out io.Writer) (removed []string, err error) {
	out = &lockedWriter{w: out}
	for _, name := range names {
		instance, ok := observed.Instance(name)
		if !ok {
			return nil, fmt.Errorf("no instance %q in this project (instances: %s)", name, strings.Join(observed.InstanceNames(), ", "))
		}
		if instance.State == "running" && !force {
			return nil, fmt.Errorf("instance %q is running: stop it first (egzo stop %s) or use --force", name, name)
		}
	}
	// whatever happens, the base clones forget the worktrees that were deleted, and only those bases
	var forget, forgetIn []string
	defer func() {
		var bases []string
		for _, base := range baseWorkspaces(observed) {
			if slices.Contains(forgetIn, base) {
				bases = append(bases, base)
			}
		}
		if forgetErr := ForgetWorktrees(ctx, c, env, project, dir, bases, forget); forgetErr != nil && err == nil {
			err = forgetErr
		}
	}()
	control, proxy := observed.find("container", project+"-control-1"), observed.find("container", project+"-proxy-1")
	for _, name := range names {
		instance, _ := observed.Instance(name)
		var container, relay, network *Resource
		var volumes []*Resource
		for i := range observed.Resources {
			r := &observed.Resources[i]
			switch {
			case r.Type == "container" && r.Instance == name && r.Kind == kindAgent:
				container = r
			case r.Type == "container" && r.Instance == name && r.Kind == kindRelay:
				relay = r
			case r.Type == "network" && r.Instance == name:
				network = r
			case r.Type == "volume" && r.Instance == name && (r.Kind != kindWorkspace || worktrees):
				volumes = append(volumes, r)
			}
		}
		// The container goes first: while it runs it can still report to control, which would bring a
		// forgotten agent back.
		if container != nil {
			fmt.Fprintf(out, "remove container %s\n", container.Name)
			if err := run(ctx, c, Desired{}, Action{Verb: "remove", Type: "container", Name: container.Name, ID: container.ID}); err != nil {
				return removed, fmt.Errorf("remove container %s: %w", container.Name, err)
			}
		}
		if relay != nil {
			fmt.Fprintf(out, "remove container %s\n", relay.Name)
			if err := run(ctx, c, Desired{}, Action{Verb: "remove", Type: "container", Name: relay.Name, ID: relay.ID}); err != nil {
				return removed, fmt.Errorf("remove container %s: %w", relay.Name, err)
			}
		}
		if proxy != nil && proxy.State == "running" {
			if err := unbindProxy(ctx, c, project, instance.ID); err != nil {
				return removed, fmt.Errorf("unbind %s in the proxy: %w", name, err)
			}
		}
		if control != nil && control.State == "running" {
			if err := unregisterControl(ctx, c, project, instance.ID); err != nil {
				return removed, fmt.Errorf("unregister %s: %w", name, err)
			}
		}
		if network != nil {
			fmt.Fprintf(out, "remove network %s\n", network.Name)
			if err := removeSidecarNetwork(ctx, c, project, network.ID); err != nil {
				return removed, fmt.Errorf("remove network %s: %w", network.Name, err)
			}
		}
		var deleted []string // the worktrees: a file helper shows no home volume
		for _, volume := range volumes {
			if volume.Kind == kindWorkspace {
				deleted = append(deleted, volume.Name)
			}
		}
		if err := RemoveFileHelpers(ctx, c, project, deleted); err != nil {
			return removed, err
		}
		var names []string
		for _, volume := range volumes {
			names = append(names, volume.Name)
		}
		keys := diskKeys(ctx, c, observed, project, names)
		forgetImages := func() { _ = forgetDisks(context.WithoutCancel(ctx), c, env, observed, project, dir, keys, false, out) } // it warns
		for _, volume := range volumes {
			fmt.Fprintf(out, "remove volume %s\n", volume.Name)
			if err := removeVolume(ctx, c, project, volume.Name); err != nil {
				forgetImages() // the images of the volumes that went, and only those
				return removed, fmt.Errorf("remove volume %s: %w", volume.Name, err)
			}
			if volume.Kind == kindWorkspace && volume.Name == WorktreeVolume(project, volume.Workspace, name) { // a clone's base has nothing to forget
				if !slices.Contains(forget, name) {
					forget = append(forget, name)
				}
				if !slices.Contains(forgetIn, volume.Workspace) {
					forgetIn = append(forgetIn, volume.Workspace)
				}
			}
		}
		forgetImages()
		removed = append(removed, name)
	}
	return removed, nil
}

// principalOf is who an instance works for in the end: its parent's for an agent's child, which must say it, and its actor otherwise.
func principalOf(req SpawnRequest, actor string) (string, error) {
	principal := cmp.Or(req.Principal, actor)
	if !names.Actor(principal, "user") {
		return "", fmt.Errorf("invalid principal %q: operator or user:<id>, which an agent's child takes from its parent", principal)
	}
	return principal, nil
}

// maxStarterName is the longest name of a starter: a hub user's name.
const maxStarterName = 100

// wantsGitIdentity says whether an instance of a template keeps the commit identity it is given: for itself, or for what it spawns.
func wantsGitIdentity(published Published, template string) bool {
	return gitident.Wanted(template,
		func(name string) bool { return templateHasGitWorkspace(published.Templates[name]) },
		func(name string) []string { return published.Templates[name].Agent.Spawns })
}

// templateHasGitWorkspace says whether a template mounts or clones a git workspace: git is given the commit identity only there.
func templateHasGitWorkspace(template Template) bool {
	for name := range template.Workspaces {
		if ws, ok := template.Workspaces[name]; ok && ws.Git != nil {
			return true
		}
	}
	return false
}

// checkStart refuses a spawn whose starter, task, commit identity or unattended settings do not go together.
func checkStart(req SpawnRequest, actor string) error {
	if req.GitIdentity != nil {
		if err := gitident.Validate(*req.GitIdentity); err != nil {
			return err
		}
	}
	if len(req.StarterName) > maxStarterName || termsafe.Line(req.StarterName) != req.StarterName || strings.ContainsAny(req.StarterName, "\n\r") {
		return fmt.Errorf("a starter's name is one line of at most %d characters", maxStarterName)
	}
	if req.StarterName != "" && !strings.HasPrefix(actor, "user:") && !strings.HasPrefix(actor, "agent:") {
		return fmt.Errorf("only a user:<id> or agent:<instance id> starter has a name")
	}
	if req.Unattended && req.Task == "" {
		return fmt.Errorf("an unattended agent needs a task: nobody types into its terminal")
	}
	if len(req.Task) > maxTask {
		return fmt.Errorf("a task is at most %d KB: put what is longer in a file of a workspace, and name the file", maxTask>>10)
	}
	return nil
}

// maxTask is the longest task: the most text a message carries.
const maxTask = 16 << 10

// controlTask gives control the task an agent starts on: a request from its starter for an unattended agent, keyed by the instance so a
// retry sends it once; else the first prompt typed into its terminal.
func controlTask(ctx context.Context, c *engine.Client, project, name string, identity InstanceIdentity, task, subject string) error {
	if task == "" {
		return nil
	}
	if identity.Unattended {
		body, _ := json.Marshal(map[string]string{"from": identity.Actor, "to": "agent:" + identity.ID, "subject": subject, "text": task, "key": "spawn:" + identity.ID})
		if _, err := ControlRequest(ctx, c, project, "POST", "/v1/messages", body); err != nil {
			return fmt.Errorf("give %s its task: %w", name, err)
		}
		return nil
	}
	body, _ := json.Marshal(map[string]string{"text": task})
	if _, err := ControlRequest(ctx, c, project, "PUT", "/v1/agents/"+identity.ID+"/task", body); err != nil {
		return fmt.Errorf("give %s its task: %w", name, err)
	}
	return nil
}
