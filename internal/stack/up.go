// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
)

// Options are the flags of `egzo project up`.
type Options struct {
	DryRun   bool
	Recreate bool
	// NoRecreate leaves stale instances as they are, and RemoveOrphans removes the containers of those whose template is gone.
	NoRecreate    bool
	RemoveOrphans bool
	// Force recreates and removes also the instances that lose something by it (recreateLoss).
	Force bool
	Image string
	// HarnessPrefix overrides where harness images are pulled from (EGZO_HARNESS_PREFIX).
	HarnessPrefix string
	// Warnings is where what went wrong without failing `up` is written (a base clone that could not be made).
	Warnings io.Writer
}

// AgentUser is who agents run as, whatever the image's USER says: the invoking user, so files they write on the host are theirs.
func AgentUser(c *engine.Client) string { return agentUser(c, os.Getuid(), os.Getgid()) }

// rootlessAgentUser is who agents run as on a rootless engine: container root, the invoking user on the host.
const rootlessAgentUser = "0:0"

// agentUser is the "uid:gid" agents run as. A rootless engine maps the invoking user to root of the container's user
// namespace, so there it is 0:0 (with no capabilities), which is the invoking user on the host; an image's user would be a
// subordinate uid that owns nothing of the user's and cannot write the workspaces. Root is never an agent's user on a rootful
// engine: someone running egzo as root (sudo) still gets agents that run unprivileged.
func agentUser(c *engine.Client, uid, gid int) string {
	switch {
	case c.IsRootless():
		return rootlessAgentUser
	case uid < 0:
		return ""
	case uid == 0:
		return "1000:1000"
	}
	return fmt.Sprintf("%d:%d", uid, gid)
}

// Up converges a project's infrastructure: the sidecars, their networks and volumes, the proxy's
// policy, and the published templates. It spawns no agent, and recreates on their data those whose template changed.
func Up(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, opts Options, out io.Writer) error {
	observed, err := Observe(ctx, c, project.Name)
	if err != nil {
		return err
	}
	if err := CheckOwnership(observed, project.Name, dir); err != nil {
		return err
	}
	if err := CheckExternalVolumes(ctx, c, project.Workspaces); err != nil {
		return err
	}
	missingDirs, err := missingHostDirectories(c, project.Workspaces)
	if err != nil {
		return err
	}
	warnings := opts.Warnings
	if warnings == nil {
		warnings = io.Discard
	}
	if value := os.Getenv("EGZO_UPSTREAM_RESOLVES"); value != "" && value != "0" && value != "1" {
		return errors.New("EGZO_UPSTREAM_RESOLVES must be 1 or unset")
	}
	for _, name := range slices.Sorted(maps.Keys(project.Agents)) {
		if err := refuseRuntime(c, fmt.Sprintf("template %q", name), project.Agents[name].Runtime); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(project.Jobs)) {
		if err := refuseRuntime(c, fmt.Sprintf("job %q", name), project.Jobs[name].Runtime); err != nil {
			return err
		}
	}
	published, err := Publish(project, dir, opts.Image, opts.HarnessPrefix, AgentUser(c))
	if err != nil {
		return err
	}
	outdated := outdatedOf(observed, published, opts)
	losses, err := outdated.losses(ctx, c, observed, published, project.Name, dir, opts)
	if err != nil {
		return err
	}
	if len(losses) > 0 && !opts.Force {
		instead := "use --force"
		if slices.ContainsFunc(outdated.recreate, func(i Instance) bool { return reasonOf(losses, i.Name) != "" }) {
			instead += "; --no-recreate leaves those whose template changed as they are"
		}
		refusal := lossError(losses, instead)
		if !opts.DryRun {
			return refusal
		}
		fmt.Fprintf(warnings, "`egzo project up` would refuse: %v\n", refusal)
	}

	// Read the secrets first: nothing should be half-created when one is missing.
	var secrets map[string]string
	if !opts.DryRun {
		if secrets, err = ResolveSecrets(project, dir); err != nil {
			return err
		}
	} else if resolved, err := ResolveSecrets(project, dir); err == nil {
		secrets = resolved // a dry run compares the policy too, when the secrets can be read
	}

	// The images first: a build or a job image that cannot be pulled is where `up` is most likely to fail, and nothing is
	// changed yet.
	pinnedImages, err := pinJobImages(ctx, c, project, published, opts, out)
	if err != nil {
		return err
	}
	built, err := buildImages(ctx, c, project, dir, published, opts, out)
	if err != nil {
		return err
	}

	fresh := map[string]bool{} // resources created by this run: nothing can be stored in them yet
	inputs := Inputs{Image: opts.Image, User: AgentUser(c), HarnessPrefix: opts.HarnessPrefix, Instances: observed.InstanceNames(),
		UpstreamProxy: os.Getenv("EGZO_UPSTREAM_PROXY"), UpstreamResolves: os.Getenv("EGZO_UPSTREAM_RESOLVES"),
		LinkHostGateway: !c.IsPodman()}
	switch {
	case project.Hub != nil && opts.DryRun:
		inputs.LinkSocket = observedLinkSocket(ctx, c, project.Name)
	case project.Hub != nil:
		if inputs.LinkSocket, err = FindLinkSocket(ctx, c, opts.Image); err != nil {
			return err
		}
	}
	desired, err := Desire(project, dir, inputs)
	if err != nil {
		return err
	}
	ResolveImages(ctx, c, &desired)
	plan := BuildPlan(desired, observed, opts.Recreate)
	if err := makeHostDirectories(missingDirs, AgentUser(c), opts.DryRun, out, warnings); err != nil {
		return err
	}
	if project.Hub == nil && !opts.DryRun {
		unlink(ctx, c, observed, out) // before the plan removes the link
	}
	if err := Apply(ctx, c, desired, plan, opts.DryRun, out); err != nil {
		return err
	}
	if project.Hub == nil && !opts.DryRun {
		if err := removeLinkVolume(ctx, c, observed, out); err != nil {
			return err
		}
		// Whether or not a link was here to leave: an `up` that failed after removing it leaves the address behind, and the next one finds no
		// link. The same goes for this: it is said, and the next `up` tries again.
		if err := SetPreviewTemplate(ctx, c, project.Name, ""); err != nil {
			fmt.Fprintf(out, "warning: the preview address was not cleared: %v\n", err)
		}
	}
	markFresh(fresh, plan)
	// Instance relays are not in the plan (instances are spawned, not declared), but a relay whose ports the engine no longer publishes is
	// put right here, so `up` after a reboot that lost them brings them back (#551).
	var repaired bool
	if project.LocalPorts != nil {
		repairs, err := RepairRelays(ctx, c, project.Name, RelayRepairOptions{DryRun: opts.DryRun}, out)
		if err != nil {
			return err
		}
		repaired = len(repairs) > 0
	}

	snapshot, specHash, err := newSnapshot(project, desired)
	if err != nil {
		return err
	}
	published.Spec = specHash

	out = &lockedWriter{w: out}
	var pushed, stored, published2 bool
	var pushErr, storeErr, publishErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		pushed, pushErr = pushPolicy(ctx, c, project, desired, secrets, opts, fresh[desired.Proxy], out)
		if pushErr == nil && !opts.DryRun && desired.Proxy != "" {
			// A proxy that was created, started again or restarted has no bindings: the instances that
			// exist and are not bound get theirs back.
			if pushErr = bindMissing(ctx, c, project.Name, observed.Instances(), published); pushErr == nil {
				// The profile an instance was bound to can be gone from the policy when its template names another one now.
				pushErr = BindInstances(ctx, c, project.Name, StaleInstances(observed, published), published)
			}
		}
	}()
	go func() {
		defer wg.Done()
		if opts.DryRun {
			published2 = dryRunTemplates(ctx, c, desired.Control, published, out)
			return
		}
		// The snapshot first, and recorded as current: a hub told the templates changed reads it at once.
		if stored, storeErr = pushSnapshot(ctx, c, snapshot, specHash, desired, fresh[project.Name+"_control"], out); storeErr != nil {
			return
		}
		published2, publishErr = publishTemplates(ctx, c, published, desired.Control, fresh[desired.Control], out)
	}()
	wg.Wait()
	for _, err := range []error{pushErr, storeErr, publishErr} {
		if err != nil {
			return err
		}
	}
	if !opts.DryRun && desired.Control != "" {
		// After the policy: the proxy has published its ssh servers again by now, so an agent told its access changed
		// finds them. A running agent whose access changed is told what changed.
		if err := pushAccess(ctx, c, project.Name, observed.Instances(), published); err != nil {
			return err
		}
		if err := pushIdentities(ctx, c, project.Name, observed.Instances(), published); err != nil {
			return err
		}
	}
	if !opts.DryRun {
		if desired.Link != "" {
			if err := unlockLink(ctx, c, project.Name, secrets[project.SecretKey], out, warnings); err != nil {
				return err
			}
		}
		env := PrepEnv{Image: opts.Image, User: AgentUser(c)}
		if err := EnsureDirectoryVolumes(ctx, c, env, project, dir); err != nil {
			return err
		}
		// after a restart of the host, before any agent starts again
		if err := RegisterDisks(ctx, c, env, observed, project.Name, dir, observed.InstanceNames(), out); err != nil {
			return err
		}
		// Last, and never fatal: a repository that cannot be reached must not keep the project down.
		CloneBases(ctx, c, project, dir, env, out, warnings)
	}
	// Everything the instances need is there by now. What fails here leaves an instance as it was, and the project up.
	if err := outdated.converge(ctx, c, observed, losses, project.Name, dir, opts, out, warnings); err != nil {
		return err
	}
	removedBuilds := false
	if !opts.DryRun { // once no agent runs on them
		if removedBuilds, err = removeOldBuilds(ctx, c, project, published, out); err != nil {
			return err
		}
	}
	if len(plan) == 0 && len(missingDirs) == 0 && !repaired && !pinnedImages && !built && !pushed && !stored && !published2 && !removedBuilds && !outdated.changes(opts) {
		fmt.Fprintln(out, "nothing to do")
	}
	return nil
}

// dryRunTemplates reports whether `up` would publish different templates than the control sidecar holds.
func dryRunTemplates(ctx context.Context, c *engine.Client, controlName string, p Published, out io.Writer) bool {
	data, err := p.Marshal()
	if err != nil {
		return false
	}
	current, err := SidecarRequest(ctx, c, controlName, "control", "GET", "/v1/templates", nil)
	if err == nil && current.ExitCode == 0 && bytes.Equal(bytes.TrimSpace(current.Stdout), data) {
		return false
	}
	fmt.Fprintln(out, "would publish templates "+strings.Join(p.Names(), ", "))
	return true
}

// bindMissing binds the instances the proxy does not know. The proxy keeps its bindings in memory, so
// whatever made it start again took them.
func bindMissing(ctx context.Context, c *engine.Client, project string, instances []Instance, p Published) error {
	if len(instances) == 0 {
		return nil
	}
	result, err := SidecarRequest(ctx, c, project+"-proxy-1", "proxy", "GET", "/agents", nil)
	if err != nil {
		return fmt.Errorf("list the agents bound in the proxy: %w", err)
	}
	var bound []string
	if result.ExitCode == 0 {
		_ = json.Unmarshal(result.Stdout, &bound)
	}
	// Registered agents are the ones with an id: bind every instance, comparing the proxy's bound ids.
	var missing []Instance
	for _, instance := range instances {
		if instance.State != "missing" && !slices.Contains(bound, instance.ID) {
			missing = append(missing, instance)
		}
	}
	return BindInstances(ctx, c, project, missing, p)
}

// BindInstances gives the proxy the credentials of the instances, bound to their templates' profiles.
// It binds every instance it can and reports each one it could not.
func BindInstances(ctx context.Context, c *engine.Client, project string, instances []Instance, p Published) error {
	var bindable []Instance
	var ids []string
	for _, instance := range instances {
		// a stale instance whose template is gone stays denied; what is left of a removed one has no
		// registration and needs nothing
		if _, ok := p.Templates[instance.Template]; ok && instance.State != "missing" {
			bindable = append(bindable, instance)
			ids = append(ids, instance.ID)
		}
	}
	if len(bindable) == 0 {
		return nil
	}
	tokens, err := fetchTokens(ctx, c, project+"-control-1", ids)
	if err != nil {
		return err
	}
	var failures []error
	for _, instance := range bindable {
		if err := bindProxy(ctx, c, project, instance.ID, tokens[instance.ID], p.Templates[instance.Template].Agent.ProfileName()); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// fetchTokens asks the control sidecar for the token of each agent, all at once, by instance id.
func fetchTokens(ctx context.Context, c *engine.Client, controlName string, ids []string) (map[string]string, error) {
	values := make([]string, len(ids))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			result, err := SidecarRequest(ctx, c, controlName, "control", "GET", "/v1/tokens/"+id, nil)
			switch {
			case err != nil:
				errs[i] = fmt.Errorf("token for agent %q: %w", id, err)
			case result.ExitCode != 0:
				errs[i] = fmt.Errorf("token for agent %q: %s", id, strings.TrimSpace(string(result.Stderr)))
			default:
				values[i] = strings.TrimSpace(string(result.Stdout))
			}
		}()
	}
	wg.Wait()
	tokens := map[string]string{}
	for i, id := range ids {
		if errs[i] != nil {
			return nil, errs[i]
		}
		tokens[id] = values[i]
	}
	return tokens, nil
}

// bindProxy lets an instance through the proxy under a profile: its id, its token and the profile's name, never a secret. The
// binding is keyed by the id, which is also the proxy credential's user name.
func bindProxy(ctx context.Context, c *engine.Client, project, id, token, profile string) error {
	body, _ := json.Marshal(BindingFor(id, token, profile))
	result, err := SidecarRequest(ctx, c, project+"-proxy-1", "proxy", "PUT", "/agents/"+id, body)
	if err != nil {
		return fmt.Errorf("bind %s in the proxy: %w", id, err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("bind %s in the proxy: %s", id, strings.TrimSpace(string(result.Stderr)))
	}
	return nil
}

func unbindProxy(ctx context.Context, c *engine.Client, project, id string) error {
	result, err := SidecarRequest(ctx, c, project+"-proxy-1", "proxy", "DELETE", "/agents/"+id, nil)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("%s", strings.TrimSpace(string(result.Stderr)))
	}
	return nil
}

// registerControl makes an agent known to the control sidecar by its instance id, with the name to show for it.
func registerControl(ctx context.Context, c *engine.Client, project, id, name string) error {
	body, _ := json.Marshal(map[string]string{"name": name})
	_, err := ControlRequest(ctx, c, project, "PUT", "/v1/agents/"+id, body)
	return err
}

func unregisterControl(ctx context.Context, c *engine.Client, project, id string) error {
	_, err := ControlRequest(ctx, c, project, "DELETE", "/v1/agents/"+id, nil)
	return err
}

// ReloadPolicy loads the egress policy into a proxy that was started again, and binds the instances
// again: the policy and the bindings live in the proxy's memory, so a restarted proxy refuses everything
// until it is given them. The policy comes from the published templates, as spawn does, so a file edited
// since `up` changes nothing for the instances that run; only the secrets' locations come from the file.
// The proxy needs a moment before its operator API answers, so this retries for a while.
func ReloadPolicy(ctx context.Context, c *engine.Client, project *config.Resolved, dir string) error {
	published, err := ReadPublished(ctx, c, project.Name)
	source, notPublished := project, errors.Is(err, ErrNotPublished)
	if err == nil {
		source = published.AsProject(project)
	} else if !notPublished {
		return err
	}
	secrets, err := ResolveSecrets(source, dir)
	if err != nil {
		return err
	}
	body, err := json.Marshal(BuildPolicy(source, secrets))
	if err != nil {
		return err
	}
	proxyName := project.Name + "-proxy-1"
	deadline := time.Now().Add(30 * time.Second)
	for {
		result, err := SidecarRequest(ctx, c, proxyName, "proxy", "PUT", "/policy", body)
		if err == nil && result.ExitCode == 0 {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if err == nil {
				err = fmt.Errorf("%s", strings.TrimSpace(string(result.Stderr)))
			}
			return fmt.Errorf("load proxy policy: %w", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if notPublished {
		return nil
	}
	observed, err := Observe(ctx, c, project.Name)
	if err != nil {
		return err
	}
	return BindInstances(ctx, c, project.Name, observed.Instances(), published)
}

// pushPolicy loads the egress policy into the proxy when the proxy does not already have it. The
// policy carries secret values, so it goes through exec stdin and lives only in the proxy's memory.
func pushPolicy(
	ctx context.Context, c *engine.Client, project *config.Resolved, desired Desired,
	secrets map[string]string, opts Options, fresh bool, out io.Writer,
) (bool, error) {
	if desired.Proxy == "" {
		return false, nil
	}
	if opts.DryRun {
		observed, err := Observe(ctx, c, project.Name)
		if err != nil {
			return false, err
		}
		proxy := observed.find("container", desired.Proxy)
		if proxy == nil || proxy.State != "running" {
			fmt.Fprintln(out, "would load the egress policy into the proxy")
			return true, nil
		}
		if secrets != nil {
			policy := BuildPolicy(project, secrets)
			loaded, err := SidecarRequest(ctx, c, desired.Proxy, "proxy", "GET", "/policy", nil)
			var current struct {
				Hash string `json:"hash"`
			}
			if err == nil && loaded.ExitCode == 0 {
				_ = json.Unmarshal(loaded.Stdout, &current)
			}
			if current.Hash != policy.Hash {
				fmt.Fprintln(out, "would load the egress policy into the proxy")
				return true, nil
			}
		}
		fmt.Fprintln(out, "would check the egress policy loaded in the proxy")
		return false, nil
	}

	policy := BuildPolicy(project, secrets)

	// The policy lives in the proxy's memory only: a proxy this run just created has none.
	if !fresh {
		loaded, err := SidecarRequest(ctx, c, desired.Proxy, "proxy", "GET", "/policy", nil)
		if err != nil {
			return false, fmt.Errorf("query proxy policy: %w", err)
		}
		var current struct {
			Hash string `json:"hash"`
		}
		if loaded.ExitCode == 0 {
			_ = json.Unmarshal(loaded.Stdout, &current)
		}
		if current.Hash == policy.Hash {
			return false, nil
		}
	}

	body, err := json.Marshal(policy)
	if err != nil {
		return false, err
	}
	fmt.Fprintln(out, "load egress policy into proxy")
	result, err := SidecarRequest(ctx, c, desired.Proxy, "proxy", "PUT", "/policy", body)
	if err != nil {
		return false, fmt.Errorf("load proxy policy: %w", err)
	}
	if result.ExitCode != 0 {
		return false, fmt.Errorf("load proxy policy: %s", strings.TrimSpace(string(result.Stderr)))
	}
	return true, nil
}

// markFresh records the containers and volumes a plan creates.
func markFresh(fresh map[string]bool, plan []Action) {
	for _, action := range plan {
		if action.Verb == "create" && (action.Type == "container" || action.Type == "volume") {
			fresh[action.Name] = true
		}
	}
}

// refuseRuntime refuses a runtime a template or a job template names on Podman, whose Docker API ignores it (#353 lifts this once
// Podman honours it). subject is what names it: `template "coder"` or `job "deploy"`.
func refuseRuntime(c *engine.Client, subject string, runtime *config.Runtime) error {
	if runtime == nil || !c.IsPodman() {
		return nil
	}
	return fmt.Errorf("%s names runtime %q, which egzo refuses on Podman: %s", subject, runtime.Name, engine.PodmanIgnoresRuntime)
}
