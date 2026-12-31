// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/gitprep"
	"github.com/egzo-ai/egzo/internal/harness"
)

// A git workspace is a base clone and one worktree per instance, each in an engine volume (see volumes.go):
//
//	/workspace/<name>/.base         the base clone, made by `up`, with no files checked out
//	/workspace/<name>/<instance>    the instance's worktree, on the branch egzo/<instance>, made by `spawn`
//
// In every container that has them the two volumes are mounted side by side under these names, so the relative
// links git writes between a worktree and its base resolve. The git work runs in short-lived prep containers, on a
// network of an identity the proxy knows, so the clone and the fetch go through the project's proxy under that
// identity's egress profile and no credential is ever the CLI's or the agent's. Nothing here touches the host.
//
// In clone mode (git.layout: clone) an instance has a full clone of its own inside its home, instead of a worktree:
//
//	<workspace root>/<name>         the instance's clone, made when the agent starts (gitprep.MakeClone)
//
// The clone is a plain `git clone` from the remote, run inside the agent's container, so it has no volume and no base: the
// shared base every worktree starts from would be a second mount under the home, and the home is the instance's disk
// (`disk:`). The clone lives and dies with the instance's home.

const baseName = gitprep.BaseName

// prepIdentity is the name the base clones of `up` are made under: reserved, so no instance has it.
const prepIdentity = "prep"

func containerBase(workspace string) string {
	return config.WorkspaceRoot + "/" + workspace + "/" + baseName
}

func containerWorktree(workspace, instance string) string {
	return config.WorkspaceRoot + "/" + workspace + "/" + instance
}

// worktreeMounts are what a container needs of a git workspace: the instance's own worktree and the base.
func worktreeMounts(project, workspace, instance string) []MountSpec {
	return []MountSpec{
		{Source: WorktreeVolume(project, workspace, instance), Target: containerWorktree(workspace, instance)},
		{Source: BaseVolume(project, workspace), Target: containerBase(workspace)},
	}
}

// instanceWorkdir moves a working directory that is inside a git workspace into the instance's worktree:
// the workspace directory holds the base and every worktree, and the agent works in its own. A clone is at the
// workspace directory itself, so an instance's working directory there needs no moving.
func instanceWorkdir(project *config.Resolved, agent config.ResolvedAgent, instance string) string {
	for _, mount := range agent.Workspaces {
		ws, ok := project.Workspaces[mount.Name]
		if !ok || ws.Git == nil || ws.Git.Clone() {
			continue
		}
		if agent.Workdir == mount.Mount || strings.HasPrefix(agent.Workdir, mount.Mount+"/") {
			return containerWorktree(mount.Name, instance) + strings.TrimPrefix(agent.Workdir, mount.Mount)
		}
	}
	return agent.Workdir
}

// workdirInClone says whether dir is the instance's clone, or inside it: a clone is made by the agent when it starts, so
// nothing may point the container at it before then.
func workdirInClone(project *config.Resolved, agent config.ResolvedAgent, dir string) bool {
	for _, mount := range agent.Workspaces {
		ws, ok := project.Workspaces[mount.Name]
		if !ok || !ws.Git.Clone() {
			continue
		}
		if dir == mount.Mount || strings.HasPrefix(dir, mount.Mount+"/") {
			return true
		}
	}
	return false
}

// Worktree is the worktree of an instance of a git workspace, which `spawn` makes before the agent starts. A clone is not
// one: it is the instance's own repository inside its home, and the agent makes it when it starts (gitprep.MakeClone).
type Worktree struct {
	Workspace string
	Instance  string
	Volume    string // the worktree's volume
	Base      string // the base's volume
	URL       string
	Branch    string
}

// what names what Volume holds, for people.
func (c Worktree) what() string {
	return "worktree"
}

func (c Worktree) String() string {
	return fmt.Sprintf("workspace %s for %s into %s", c.Workspace, c.Instance, c.Volume)
}

// listing returns the agents that list a git workspace, sorted.
func listing(project *config.Resolved, workspace string) []string {
	var agents []string
	for name, agent := range project.Agents {
		for _, mount := range agent.Workspaces {
			if mount.Name == workspace {
				agents = append(agents, name)
				break
			}
		}
	}
	sort.Strings(agents)
	return agents
}

// PlanWorktrees lists the worktrees instance needs, one per git workspace it lists in worktree layout. A workspace in clone
// layout plans nothing: the instance's clone is a plain directory in its home, made when the agent starts.
func PlanWorktrees(project *config.Resolved, instance string) []Worktree {
	var plan []Worktree
	agent, ok := project.Agents[instance]
	if !ok {
		return nil
	}
	for _, mount := range agent.Workspaces {
		ws, ok := project.Workspaces[mount.Name]
		if !ok || ws.Git == nil || ws.Git.Clone() {
			continue
		}
		plan = append(plan, Worktree{
			Workspace: mount.Name, Instance: instance, Volume: WorktreeVolume(project.Name, mount.Name, instance),
			Base: BaseVolume(project.Name, mount.Name), URL: ws.Git.URL, Branch: ws.Git.Branch,
		})
	}
	return plan
}

// quietPrep is a prep container that works on volumes and has no network: nothing it does leaves the engine.
func quietPrep(env PrepEnv, project, dir string, cmd []string, mounts []MountSpec) PrepSpec {
	return PrepSpec{
		Image:    env.Image,
		Cmd:      cmd,
		User:     env.User,
		Env:      []string{"HOME=/tmp"},
		Mounts:   mounts,
		Identity: engine.Identity{Project: project, Service: "prep", Kind: "prep", ProjectDir: dir},
	}
}

// baseInfo asks the base clone of a workspace about itself, in a prep container: the volume cannot be read from
// here. A base that has no volume is not cloned, and says so without a container.
func baseInfo(ctx context.Context, c *engine.Client, env PrepEnv, project, dir, workspace string) (gitprep.BaseInfo, error) {
	none := gitprep.BaseInfo{Branches: []string{}}
	volume := BaseVolume(project, workspace)
	exists, err := volumeExists(ctx, c, volume)
	if err != nil || !exists {
		return none, err
	}
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return none, err
	}
	out, err := RunPrep(ctx, c, quietPrep(env, project, dir, []string{"/egzo", "prep", "git", "info", containerBase(workspace)},
		[]MountSpec{{Source: volume, Target: containerBase(workspace), ReadOnly: true}}))
	if err != nil {
		return none, fmt.Errorf("read the base clone of workspace %q: %w", workspace, err)
	}
	var info gitprep.BaseInfo
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return none, fmt.Errorf("read the base clone of workspace %q: %w", workspace, err)
	}
	return info, nil
}

// CheckWorktrees refuses a plan that would take over what is already there: a worktree volume, or the branch of the
// instance in the base. Both are somebody's work, so only reuse continues with them. A clone is not planned: it is the
// instance's own repository in its home, and a spawn of its name is refused while that home exists.
func CheckWorktrees(ctx context.Context, c *engine.Client, env PrepEnv, project, dir string, plan []Worktree, reuse bool) error {
	if reuse {
		return nil
	}
	for _, worktree := range plan {
		exists, err := volumeExists(ctx, c, worktree.Volume)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("the volume %s already exists: it is the %s of %q in workspace %q; pass --reuse to continue with it, "+
				"or delete it with `docker volume rm %s`", worktree.Volume, worktree.what(), worktree.Instance, worktree.Workspace, worktree.Volume)
		}
		info, err := baseInfo(ctx, c, env, project, dir, worktree.Workspace)
		if err != nil {
			return err
		}
		branch := gitprep.Branch(worktree.Instance)
		for _, have := range info.Branches {
			if have == branch {
				return fmt.Errorf("the branch %s already exists in the base clone of workspace %q, left by an earlier instance of that name: "+
					"pass --reuse to continue it, or pick another name", branch, worktree.Workspace)
			}
		}
	}
	return nil
}

// leftOverNames are the instance names that an earlier instance left a worktree volume or a branch under in the git
// workspaces: such a name is not free for an automatic name, which would fail on it. A clone leaves nothing: it goes with
// its instance's home, and the name with it.
func leftOverNames(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string, workspaces map[string]config.ResolvedWorkspace) (map[string]bool, error) {
	left := map[string]bool{}
	for _, r := range observed.Resources {
		if r.Type == "volume" && r.Kind == kindWorkspace && r.Instance != "" {
			left[r.Instance] = true
		}
	}
	for _, name := range sortedKeys(workspaces) {
		if workspaces[name].Git == nil {
			continue
		}
		info, err := baseInfo(ctx, c, env, project, dir, name)
		if err != nil {
			return nil, err
		}
		for _, branch := range info.Branches {
			left[strings.TrimPrefix(branch, "egzo/")] = true
		}
	}
	return left, nil
}

// proxyEnv is how an agent, or a prep container acting for it, reaches the world: only through the
// project's proxy, as that agent's instance id, trusting the project CA.
func proxyEnv(project, agentID, token string) map[string]string {
	proxyURL := fmt.Sprintf("http://%s:%s@proxy:%s", agentID, token, proxyPort)
	bundle, certificate := caAgentDir+"/ca-bundle.crt", caAgentDir+"/ca.crt"
	return map[string]string{
		"HTTPS_PROXY": proxyURL, "https_proxy": proxyURL, "HTTP_PROXY": proxyURL, "http_proxy": proxyURL,
		"NO_PROXY": "control,localhost,127.0.0.1", "no_proxy": "control,localhost,127.0.0.1",
		"SSL_CERT_FILE": bundle, "REQUESTS_CA_BUNDLE": bundle, "CURL_CA_BUNDLE": bundle, "GIT_SSL_CAINFO": bundle,
		"NODE_EXTRA_CA_CERTS": certificate,
	}
}

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for _, key := range sortedKeys(env) {
		out = append(out, key+"="+env[key])
	}
	return out
}

// WorktreeOptions are what `spawn` may say about the worktrees it makes.
type WorktreeOptions struct {
	NoFetch bool
	Reuse   bool
}

// warningPrefix starts a line of a prep run's output that is a warning for the person, not an answer.
const warningPrefix = "egzo-warning: "

// RunWorktreePreps makes the worktrees of an instance, one at a time, on the instance's own network, so the
// base is cloned (when it is missing) and fetched through the proxy under the instance's identity. A volume that
// this call made and that the prep run did not fill is removed again: an empty base or worktree is not work.
func RunWorktreePreps(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, env PrepEnv, from InstanceIdentity, tokens map[string]string, plan []Worktree, options WorktreeOptions, out io.Writer) error {
	if len(plan) == 0 {
		return nil
	}
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return err
	}
	var made []string // the volumes this call created, removed again when it fails: they hold no work yet
	fail := func(err error) error {
		for _, name := range made {
			_ = c.API.VolumeRemove(context.WithoutCancel(ctx), name, true) // best effort cleanup
		}
		return err
	}
	for _, worktree := range plan {
		fmt.Fprintf(out, "%s %s\n", worktree.what(), worktree)
		madeBase, err := ensureOwnedVolume(ctx, c, env, worktree.Base, workspaceIdentity(project.Name, dir, worktree.Workspace, nil, ""))
		if err != nil {
			return err
		}
		treeIdentity := workspaceIdentity(project.Name, dir, worktree.Workspace, &from, worktree.Instance)
		madeTree, err := ensureOwnedVolume(ctx, c, env, worktree.Volume, treeIdentity)
		if err == nil && !madeTree {
			// a worktree volume that was there (--reuse): hand it to the agent user too, whoever made it
			err = chownVolumes(ctx, c, env.Image, env.User, []string{worktree.Volume}, treeIdentity)
		}
		if madeTree {
			made = append(made, worktree.Volume)
		}
		if err != nil {
			if madeBase {
				_ = c.API.VolumeRemove(context.WithoutCancel(ctx), worktree.Base, true) // best effort cleanup
			}
			return fail(err)
		}
		cmd := []string{"/egzo", "prep", "git", "worktree", "--url", worktree.URL,
			"--base", containerBase(worktree.Workspace), "--agent", worktree.Instance}
		target, mounts := containerWorktree(worktree.Workspace, worktree.Instance), worktreeMounts(project.Name, worktree.Workspace, worktree.Instance)
		if worktree.Branch != "" {
			cmd = append(cmd, "--branch", worktree.Branch)
		}
		if options.NoFetch {
			cmd = append(cmd, "--no-fetch")
		}
		if options.Reuse {
			cmd = append(cmd, "--reuse")
		}
		cmd = append(cmd, target)
		stdout, err := runGit(ctx, c, project, dir, env, project.Agents[worktree.Instance].ProfileName(), from.ID, worktree.Instance,
			tokens[worktree.Instance], InstanceNetwork(project.Name, worktree.Instance), cmd, mounts)
		if err != nil {
			if madeBase {
				_ = c.API.VolumeRemove(context.WithoutCancel(ctx), worktree.Base, true) // best effort cleanup
			}
			if strings.Contains(err.Error(), gitprep.Orphaned) {
				return fail(fmt.Errorf("agent %q: the worktree volume %s %s (the base clone %s was deleted and made again): "+
					"delete it with `docker volume rm %s` and spawn again; what it held that was not committed goes with it",
					worktree.Instance, worktree.Volume, gitprep.Orphaned, worktree.Base, worktree.Volume))
			}
			return fail(gitFailure(project, worktree.Instance, worktree.Workspace, worktree.URL, err))
		}
		for _, line := range strings.Split(stdout, "\n") {
			if warning, ok := strings.CutPrefix(line, warningPrefix); ok {
				fmt.Fprintf(out, "warning: workspace %s: %s\n", worktree.Workspace, warning)
			}
		}
	}
	return nil
}

// runGit runs one prep run in a prep container on a network the proxy serves, as the agent of instance id and name, which the proxy
// has bound to profile. The run gets the agent's stand-ins and git's credential helper, as the agent does, so the proxy swaps in the
// token for it alone.
func runGit(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, env PrepEnv, profile, agentID, agentName, token, network string,
	cmd []string, mounts []MountSpec) (string, error) {
	vars, err := standInEnv(ctx, c, project.Name, usedProfiles(project)[profile], agentID, agentName)
	if err != nil {
		return "", err
	}
	if vars == nil {
		vars = map[string]string{}
	}
	maps.Copy(vars, proxyEnv(project.Name, agentID, token))
	vars["HOME"] = "/tmp"
	all := append([]MountSpec{{Source: project.Name + "_ca", Target: caAgentDir, ReadOnly: true}}, mounts...)
	return RunPrep(ctx, c, PrepSpec{
		Image:    env.Image,
		Cmd:      cmd,
		User:     env.User,
		Env:      envList(vars),
		Mounts:   all,
		Network:  network,
		Identity: engine.Identity{Project: project.Name, Service: "prep", Kind: "prep", ProjectDir: dir},
	})
}

// worktreeVolumesCommand is the engine command that lists the worktree volumes of a git workspace.
func worktreeVolumesCommand(project, workspace string) string {
	return fmt.Sprintf("`docker volume ls -q --filter label=%s=%s --filter label=%s=%s --filter label=%s`",
		engine.LabelProject, project, engine.LabelWorkspace, workspace, engine.LabelInstance)
}

func gitFailure(project *config.Resolved, agent, workspace, rawURL string, err error) error {
	host := rawURL
	if parsed, perr := url.Parse(rawURL); perr == nil {
		host = parsed.Hostname()
	}
	profile := project.Agents[agent].Egress
	return fmt.Errorf("agent %q: could not prepare git workspace %q from %s: %w\n"+
		"the agent's egress profile %q must allow %s", agent, workspace, rawURL, err, profile, host)
}

// CloneBases makes the base clone of every git workspace in worktree layout that an agent lists and that has none yet, as `up`'s
// last step. A failure is not fatal: it is written to warn, and the next `spawn` tries again. A workspace in clone layout has
// no base: each instance clones the remote itself when it starts, so `up` has nothing to fetch for it.
// The clone goes through the proxy under the egress profile of the first template that lists the workspace.
func CloneBases(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, env PrepEnv, out, warn io.Writer) {
	for _, name := range sortedKeys(project.Workspaces) {
		ws := project.Workspaces[name]
		agents := listing(project, name)
		if ws.Git == nil || len(agents) == 0 {
			continue
		}
		if ws.Git.Clone() {
			// nothing to clone here: the agent clones the remote itself. `up` still checks that it can be read, so a wrong
			// URL or an egress profile that does not allow the host is said now, not by the first agent that starts.
			if err := checkRemote(ctx, c, project, dir, env, name, ws, agents[0]); err != nil {
				fmt.Fprintf(warn, "warning: workspace %q: %v\n", name, err)
			}
			continue
		}
		info, err := baseInfo(ctx, c, env, project.Name, dir, name)
		if err != nil {
			fmt.Fprintf(warn, "warning: workspace %q was not cloned: %v\n", name, err)
			continue
		}
		if info.Cloned {
			if info.URL != "" && info.URL != ws.Git.URL {
				fmt.Fprintf(warn, "warning: workspace %q: the base clone %s has the url %s, but egzo.yaml says %s: it is left as it is. "+
					"To clone again, delete its worktree volumes first, which a new base would not know (%s lists them), "+
					"then `docker volume rm %s`; the next `up` clones again\n",
					name, BaseVolume(project.Name, name), info.URL, ws.Git.URL, worktreeVolumesCommand(project.Name, name), BaseVolume(project.Name, name))
			}
			continue
		}
		fmt.Fprintf(out, "clone workspace %s into %s\n", name, BaseVolume(project.Name, name))
		if err := cloneBase(ctx, c, project, dir, env, name, ws, agents[0]); err != nil {
			fmt.Fprintf(warn, "warning: workspace %q was not cloned: %v\n", name, err)
		}
	}
}

// checkRemote says whether a clone workspace's remote can be read through the proxy as the egress profile `up` runs under.
// It writes nothing and keeps no volume.
func checkRemote(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, env PrepEnv, name string, ws config.ResolvedWorkspace, agent string) error {
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return err
	}
	profile := project.Agents[agent].ProfileName()
	cmd := []string{"/egzo", "prep", "git", "remote", "--url", ws.Git.URL}
	err := withPrepIdentity(ctx, c, project, dir, profile, func(network, id, token string) error {
		_, err := runGit(ctx, c, project, dir, env, profile, id, prepIdentity, token, network, cmd, nil)
		return err
	})
	if err != nil {
		return gitFailure(project, agent, name, ws.Git.URL, err)
	}
	return nil
}

func cloneBase(ctx context.Context, c *engine.Client, project *config.Resolved, dir string, env PrepEnv, name string, ws config.ResolvedWorkspace, agent string) error {
	profile := project.Agents[agent].ProfileName()
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return err
	}
	volume := BaseVolume(project.Name, name)
	identity := workspaceIdentity(project.Name, dir, name, nil, "")
	made, err := ensureOwnedVolume(ctx, c, env, volume, identity)
	if err == nil && !made {
		// an empty base that was there (a clone cut short, or a volume made by hand): hand it over too
		err = chownVolumes(ctx, c, env.Image, env.User, []string{volume}, identity)
	}
	if err != nil {
		return err
	}
	cmd := []string{"/egzo", "prep", "git", "clone", "--url", ws.Git.URL}
	if ws.Git.Branch != "" {
		cmd = append(cmd, "--branch", ws.Git.Branch)
	}
	cmd = append(cmd, containerBase(name))
	err = withPrepIdentity(ctx, c, project, dir, profile, func(network, id, token string) error {
		_, err := runGit(ctx, c, project, dir, env, profile, id, prepIdentity, token, network, cmd,
			[]MountSpec{{Source: volume, Target: containerBase(name)}})
		return err
	})
	if err != nil {
		if made {
			_ = c.API.VolumeRemove(context.WithoutCancel(ctx), volume, true) // best effort cleanup
		}
		return gitFailure(project, agent, name, ws.Git.URL, err)
	}
	return nil
}

// withPrepIdentity gives fn a network the proxy serves and a token that is bound to profile, then takes both
// away again. It is how a prep run that belongs to no instance reaches the world: through the proxy, like an agent.
func withPrepIdentity(ctx context.Context, c *engine.Client, project *config.Resolved, dir, profile string, fn func(network, id, token string) error) (err error) {
	net := InstanceNetwork(project.Name, prepIdentity)
	control := project.Name + "-control-1"
	prepID := NewInstanceID()
	_ = removeSidecarNetwork(ctx, c, project.Name, net) // a network left by a run that was killed
	identity := engine.Identity{Project: project.Name, Service: "prep", Kind: "prep", ProjectDir: dir}
	removeNetwork, err := sidecarNetwork(ctx, c, project.Name, net, identity)
	if err != nil {
		return err
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer func() {
		defer stop()
		_ = unbindProxy(cleanup, c, project.Name, prepID)       // best effort cleanup
		_ = unregisterControl(cleanup, c, project.Name, prepID) // best effort cleanup
		_ = removeNetwork(cleanup)                              // best effort cleanup
	}()
	if err := registerControl(ctx, c, project.Name, prepID, prepIdentity); err != nil {
		return fmt.Errorf("register %s with the control sidecar: %w", prepIdentity, err)
	}
	tokens, err := fetchTokens(ctx, c, control, []string{prepID})
	if err != nil {
		return err
	}
	// Each prep run is an identity of its own in the audit trail, as an instance is.
	if err := bindProxy(ctx, c, project.Name, prepID, tokens[prepID], profile); err != nil {
		return err
	}
	return fn(net, prepID, tokens[prepID])
}

// baseWorkspaces lists the git workspaces that have a base clone, from the volumes observed.
func baseWorkspaces(observed Observed) []string {
	var names []string
	for _, r := range observed.Resources {
		if r.Type == "volume" && r.Kind == kindWorkspace && r.Instance == "" && strings.HasSuffix(r.Name, ".base") {
			names = append(names, r.Workspace)
		}
	}
	sort.Strings(names)
	return names
}

// Discarded is what `egzo prep git discard` prints. It says what it deleted even when it could not delete everything.
type Discarded struct {
	Deleted map[string][]gitprep.BranchInfo `json:"deleted"` // by workspace
	Failed  map[string]string               `json:"failed"`  // why, by workspace
}

// discardBranches makes the base clones of workspaces forget the worktrees of instances whose volumes are gone, and deletes their branches.
// It returns the branches it deleted, by workspace, with an error too when others could not be. An instance a base knows nothing of is no error.
func discardBranches(ctx context.Context, c *engine.Client, env PrepEnv, project, dir string, workspaces, instances []string) (map[string][]gitprep.BranchInfo, error) {
	if len(instances) == 0 || len(workspaces) == 0 {
		return nil, nil
	}
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return nil, err
	}
	cmd := []string{"/egzo", "prep", "git", "discard"}
	var mounts []MountSpec
	for _, workspace := range workspaces {
		cmd = append(cmd, "--workspace", workspace)
		mounts = append(mounts, MountSpec{Source: BaseVolume(project, workspace), Target: containerBase(workspace)})
	}
	out, err := RunPrep(ctx, c, quietPrep(env, project, dir, append(cmd, instances...), mounts))
	if err != nil {
		return nil, fmt.Errorf("delete the branches of %s in the base clones: %w", strings.Join(instances, ", "), err)
	}
	var discarded Discarded
	if err := json.Unmarshal([]byte(out), &discarded); err != nil {
		return nil, fmt.Errorf("delete the branches of %s in the base clones: %w", strings.Join(instances, ", "), err)
	}
	var failed []error
	for _, workspace := range sortedKeys(discarded.Failed) {
		failed = append(failed, fmt.Errorf("delete the branches of %s in workspace %s: %s", strings.Join(instances, ", "), workspace, discarded.Failed[workspace]))
	}
	return discarded.Deleted, errors.Join(failed...)
}

// describeWorkspaces is what an instance is told about its own workspaces (harness.WorkspacesEnv): where each one is, its kind, and for a
// git workspace the branch of its worktree and the branch it started from, and in clone mode the layout and the remote, the clone's origin.
// Nothing about other agents or templates.
func describeWorkspaces(project *config.Resolved, agent config.ResolvedAgent, instance string) []harness.Workspace {
	out := make([]harness.Workspace, 0, len(agent.Workspaces))
	for _, mount := range agent.Workspaces {
		ws := harness.Workspace{Name: mount.Name, Kind: "directory", Path: mount.Mount, Mode: "rw"}
		if mount.Mode == "ro" {
			ws.Mode = "ro"
		}
		declared := project.Workspaces[mount.Name]
		ws.Host = declared.HostDirectory() != ""
		if declared.Git != nil {
			ws.Kind, ws.Path, ws.Mode = "git", containerWorktree(mount.Name, instance), "rw"
			ws.Branch, ws.From = gitprep.Branch(instance), declared.Git.Branch
			if declared.Git.Clone() {
				ws.Path, ws.Layout, ws.Origin = config.WorkspaceRoot+"/"+mount.Name, harness.LayoutClone, declared.Git.URL
			}
		}
		out = append(out, ws)
	}
	return out
}
