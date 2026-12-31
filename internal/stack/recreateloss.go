// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/harness"
)

// recreateLoss is what recreating an instance takes from it: nobody loses that without having said --force.
type recreateLoss struct {
	instance string
	running  bool     // it is interrupted
	hidden   []string // what it has and would not see any more; the data itself stays
}

func (l recreateLoss) reasons() string {
	reasons := l.hidden
	if l.running {
		reasons = append([]string{"running"}, reasons...)
	}
	return strings.Join(reasons, ", ")
}

// reasonOf is what an instance would lose, in parentheses after its name, or nothing.
func reasonOf(losses []recreateLoss, instance string) string {
	for _, loss := range losses {
		if loss.instance == instance {
			return " (" + loss.reasons() + ")"
		}
	}
	return ""
}

// CheckRecreate refuses to recreate instances that would lose something: one that runs, or would not see all its files any more.
func CheckRecreate(ctx context.Context, c *engine.Client, env PrepEnv, project, dir string, names []string) error {
	observed, err := Observe(ctx, c, project)
	if err != nil {
		return err
	}
	published, err := ReadPublished(ctx, c, project)
	if err != nil {
		return err
	}
	var instances []Instance
	for _, name := range names {
		if instance, ok := observed.Instance(name); ok { // RecreateInstance says what is wrong with the others
			instances = append(instances, instance)
		}
	}
	losses, err := recreateLosses(ctx, c, env, observed, published, project, dir, instances)
	if err != nil || len(losses) == 0 {
		return err
	}
	return lossError(losses, "use --force to recreate them")
}

// lossError names each instance with what it would lose, and what to do about it.
func lossError(losses []recreateLoss, instead string) error {
	text := "these agents would be interrupted, or not see some of their files any more:\n"
	stop := ""
	for _, loss := range losses {
		text += "  " + loss.instance + ": " + loss.reasons() + "\n"
		if loss.running {
			stop = "stop the running ones, or "
		}
	}
	return errors.New(text + stop + instead)
}

// recreateLosses lists the instances that would lose something by a recreate from the published templates.
func recreateLosses(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, published Published, project, dir string, instances []Instance) ([]recreateLoss, error) {
	var losses []recreateLoss
	var images map[string]bool // the instances whose home is a disk image, once one has to be known
	for _, instance := range instances {
		template, ok := published.Templates[instance.Template]
		old := instanceContainers(observed, instance.Name).agent
		if !ok || old == nil {
			continue
		}
		loss := recreateLoss{instance: instance.Name, running: isUp(instance.State), hidden: hiddenVolumes(observed, project, template, *old)}
		clones, err := coveredClones(ctx, c, template, *old)
		if err != nil {
			return nil, err
		}
		loss.hidden = append(loss.hidden, clones...)
		moves, err := changesRuntime(ctx, c, observed, project, template, *old)
		if err != nil {
			return nil, err
		}
		if moves && images == nil {
			if images, err = diskHomes(ctx, c, env, observed, project, dir); err != nil {
				return nil, err
			}
		}
		if moves && images[instance.Name] {
			loss.hidden = append(loss.hidden, fmt.Sprintf("its home is a disk image of the runtime %s, which its template no longer names", old.Runtime))
		}
		if loss.running || len(loss.hidden) > 0 {
			losses = append(losses, loss)
		}
	}
	return losses, nil
}

// hiddenVolumes are the volumes of its own an instance's container mounts and a new one of the template would not.
func hiddenVolumes(observed Observed, project string, template Template, old Resource) []string {
	var kept []string
	if hasHome(template.Agent) {
		kept = append(kept, homeVolume(project, old.Instance))
	}
	for name, workspace := range template.Workspaces {
		if workspace.Git != nil && !workspace.Git.Clone() {
			kept = append(kept, WorktreeVolume(project, name, old.Instance))
		}
	}
	var hidden []string
	for _, r := range observed.Resources {
		if r.Type != "volume" || r.Instance != old.Instance || !slices.Contains(old.Volumes, r.Name) || slices.Contains(kept, r.Name) {
			continue
		}
		if r.Kind == kindWorkspace {
			hidden = append(hidden, fmt.Sprintf("its worktree of %q is no longer used", r.Workspace))
		} else {
			hidden = append(hidden, "its home is no longer used")
		}
	}
	return hidden
}

// coveredClones are the clones in an instance's home that a directory workspace of the template would be mounted over. Only the container
// says that a workspace was in clone mode: a clone is no volume.
func coveredClones(ctx context.Context, c *engine.Client, template Template, old Resource) ([]string, error) {
	directories := map[string]bool{}
	for _, mount := range template.Agent.Workspaces {
		if template.Workspaces[mount.Name].Git == nil {
			directories[mount.Mount] = true
		}
	}
	if len(directories) == 0 {
		return nil, nil
	}
	inspected, err := c.API.ContainerInspect(ctx, old.ID)
	if err != nil {
		return nil, fmt.Errorf("inspect container %s: %w", old.Name, err)
	}
	if inspected.Config == nil {
		return nil, nil
	}
	workspaces, err := harness.ParseWorkspaces(envValue(inspected.Config.Env, harness.WorkspacesEnv))
	if err != nil {
		return nil, fmt.Errorf("read the workspaces of %s: %w", old.Instance, err)
	}
	var covered []string
	for _, workspace := range workspaces {
		if workspace.Layout == harness.LayoutClone && directories[workspace.Path] {
			covered = append(covered, fmt.Sprintf("a directory would be mounted over its clone of %q", workspace.Name))
		}
	}
	return covered, nil
}

// isUp says whether a container in this state has processes to lose, or the engine is about to start it again.
func isUp(state string) bool { return state == "running" || state == "paused" || state == "restarting" }

// changesRuntime says whether a project that has disk images would run the instance under another runtime, which may not mount its image:
// only Kata does, and no runtime says that it is Kata.
func changesRuntime(ctx context.Context, c *engine.Client, observed Observed, project string, template Template, old Resource) (bool, error) {
	if old.Runtime == "" || observed.find("volume", DisksVolume(project)) == nil {
		return false, nil
	}
	if template.Agent.Runtime != nil && template.Agent.Runtime.Name != "" {
		return template.Agent.Runtime.Name != old.Runtime, nil
	}
	info, err := c.API.Info(ctx)
	if err != nil {
		return false, fmt.Errorf("read the engine's default runtime: %w", err)
	}
	return info.DefaultRuntime != old.Runtime, nil
}

// diskHomes are the instances whose home has a disk image.
func diskHomes(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string) (map[string]bool, error) {
	contents, err := readVolumeContents(ctx, c, env, observed, project, dir)
	if err != nil {
		return nil, err
	}
	homes := map[string]bool{}
	for file := range contents.Images {
		if name, ok := diskImageInstance(project, file); ok {
			homes[name] = true
		}
	}
	return homes, nil
}
