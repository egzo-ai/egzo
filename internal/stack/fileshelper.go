// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/strslice"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/files"
)

// kindFiles labels a file helper: a container that shows the hub one workspace volume, read only (see docs/hub.md, "Files").
const kindFiles = "files"

// The bounds of a file helper. It serves listings and downloads to a few people at a time.
const (
	filesMemory = 128 << 20
	filesPids   = 64
	filesCPUs   = 500_000_000 // half a CPU
	filesIdle   = 5 * time.Minute
)

// FilesTarget is the volume a file helper shows: a directory workspace's, or the worktree of an instance of a git workspace.
type FilesTarget struct {
	Workspace string
	Instance  string // "" for a directory workspace
}

// Volume is the volume of the target.
func (t FilesTarget) Volume(project string) string {
	if t.Instance != "" {
		return WorktreeVolume(project, t.Workspace, t.Instance)
	}
	return WorkspaceVolume(project, t.Workspace)
}

// NotReadable is what egzo says of an instance's clone, in a workspace in clone mode: it never reads one.
const NotReadable = "a clone belongs to its agent and is not readable by egzo"

// fileHelperName is the helper's container: one per volume.
func fileHelperName(volume string) string { return volume + "-files" }

// externalFileHelperName is the helper's container for an existing engine volume: the project is in its name too, because
// two projects may name the same volume. The "files." prefix cannot start an egzo workspace volume's helper (its first
// segment is <project>_ws), and a project name holds no dot, so this cannot collide with another project's helper.
func externalFileHelperName(project, volume string) string {
	return "files." + project + "." + volume + "-files"
}

// hostFileHelperName is the helper's container for a directory of the host: the project, and a hash of the path, which is not a
// container name. No other helper's name starts with "files-dir.".
func hostFileHelperName(project, path string) string {
	sum := sha256.Sum256([]byte(path))
	return "files-dir." + project + "." + hex.EncodeToString(sum[:8]) + "-files"
}

// publishedWorkspace is the declaration of a workspace in the published templates, if any template lists it.
func publishedWorkspace(published Published, workspace string) (config.ResolvedWorkspace, bool) {
	for _, template := range published.Templates {
		if ws, ok := template.Workspaces[workspace]; ok {
			return ws, true
		}
	}
	return config.ResolvedWorkspace{}, false
}

// FilesConnectCommand is what the link runs in a file helper for one connection.
var FilesConnectCommand = []string{"/egzo", "files", "connect", "--announce"}

// FileHelper finds the running file helper of a workspace volume, or makes one, and returns its container's id. The volume must be one of
// the project's workspace volumes that holds files: a directory, or a worktree (a base clone has none checked out). A workspace that names
// an existing engine volume opens only that volume, when a published template of the project names it for the workspace;
// one that is a directory of the host opens it on the same terms. A missing one is an error, except on Podman, whose Docker API makes it.
//
// The helper runs the egzo image as the agents' user, with the volume read only at /w, no network, a read-only root and no capability,
// and bounded memory, pids and CPU. It removes itself when its server has been idle for five minutes.
//
// source is asked for the published templates only when a helper has to be made, or to find an external volume: it costs a question to
// the control sidecar.
func FileHelper(ctx context.Context, c *engine.Client, source func(context.Context) (Published, error), project string, target FilesTarget) (string, error) {
	volume, external, directory := target.Volume(project), false, false
	if published, err := source(ctx); err == nil {
		if ws, ok := publishedWorkspace(published, target.Workspace); ok && ws.Volume != "" {
			if target.Instance != "" {
				return "", fmt.Errorf("workspace %q is not a git workspace and has no instance %q", target.Workspace, target.Instance)
			}
			directory = ws.HostDirectory() != ""
			if !directory && !config.ValidVolumeName(ws.Volume) {
				return "", fmt.Errorf("workspace %q: volume %q is not an engine volume name", target.Workspace, ws.Volume)
			}
			volume, external = ws.Volume, true
		}
	}
	if !directory {
		if err := checkFilesVolume(ctx, c, project, target, volume, external); err != nil {
			return "", err
		}
	}
	name := fileHelperName(volume)
	mounted := mount.Mount{Type: mount.TypeVolume, Source: volume, Target: "/w", ReadOnly: true}
	switch {
	case directory:
		name, mounted.Type = hostFileHelperName(project, volume), mount.TypeBind // without CreateMountpoint: Docker refuses a missing one
	case external:
		name = externalFileHelperName(project, volume)
	}
	deadline := time.Now().Add(filesStarting)
	for {
		id, starting, err := runningHelper(ctx, c, name)
		if err != nil || id != "" {
			return id, err
		}
		if !starting {
			published, err := source(ctx)
			if err != nil {
				return "", err
			}
			prep := PrepEnv{Image: published.Image, User: published.User}
			id, err = startFileHelper(ctx, c, prep, project, target, mounted, name)
			if directory && err != nil && (strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "no such file or directory")) {
				return "", fmt.Errorf("there is no directory %s on the engine's machine", volume)
			}
			if err == nil || !cerrdefs.IsConflict(err) && !cerrdefs.IsNotFound(err) {
				return id, err
			}
			// another connection made it at the same moment, or the last one is still removing itself
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the file helper of %s did not start", volume)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// checkFilesVolume refuses a volume that is not there, or not the target's: an external one that is egzo's own, or one egzo made for
// something else.
func checkFilesVolume(ctx context.Context, c *engine.Client, project string, target FilesTarget, volume string, external bool) error {
	inspected, err := c.API.VolumeInspect(ctx, volume)
	switch {
	case cerrdefs.IsNotFound(err):
		return fmt.Errorf("there is no volume %s", volume)
	case err != nil:
		return err
	}
	if external {
		for _, key := range sortedKeys(inspected.Labels) {
			if strings.HasPrefix(key, engine.LabelPrefix) {
				return fmt.Errorf("the volume %s is egzo's own (label %s): a volume: workspace must be an existing volume without ai.egzo.* labels", volume, key)
			}
		}
		return nil
	}
	identity, err := engine.IdentityOf(inspected.Labels)
	if err != nil || identity.Project != project || identity.Kind != kindWorkspace || identity.Workspace != target.Workspace || identity.Instance != target.Instance {
		return fmt.Errorf("the volume %s is not a workspace of project %s", volume, project)
	}
	return nil
}

// filesStarting is how long a helper that another connection made may take to start before it is taken for one that never will.
const filesStarting = 15 * time.Second

// runningHelper returns the id of the helper if it runs. One that another connection made and is starting is waited for: starting says
// so. One that does not run otherwise (it exited and is being removed, it was stopped, or it was made and never started) is removed.
func runningHelper(ctx context.Context, c *engine.Client, name string) (id string, starting bool, err error) {
	inspected, err := c.API.ContainerInspect(ctx, name)
	switch {
	case cerrdefs.IsNotFound(err):
		return "", false, nil
	case err != nil:
		return "", false, err
	case inspected.State == nil:
	case inspected.State.Running:
		return inspected.ID, false, nil
	case inspected.State.Status == container.StateRemoving:
		return "", true, nil
	case inspected.State.Status == container.StateCreated:
		if made, err := time.Parse(time.RFC3339Nano, inspected.Created); err == nil && time.Since(made) < filesStarting {
			return "", true, nil
		}
	}
	if err := c.API.ContainerRemove(ctx, inspected.ID, container.RemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) && !cerrdefs.IsConflict(err) {
		return "", false, err
	}
	return "", false, nil
}

func startFileHelper(ctx context.Context, c *engine.Client, env PrepEnv, project string, target FilesTarget, mounted mount.Mount, name string) (string, error) {
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return "", err
	}
	identity := engine.Identity{Project: project, Service: kindFiles, Kind: kindFiles, Workspace: target.Workspace, Instance: target.Instance}
	config := &container.Config{
		Image:  env.Image,
		Cmd:    strslice.StrSlice{"/egzo", "files", "serve", "--root", "/w", "--socket", files.Socket, "--idle", filesIdle.String()},
		User:   env.User,
		Labels: identity.Labels(),
	}
	pids := int64(filesPids)
	host := &container.HostConfig{
		NetworkMode:    "none",
		Mounts:         []mount.Mount{mounted},
		ReadonlyRootfs: true,
		Tmpfs:          map[string]string{"/tmp": "rw,noexec,nosuid,nodev,size=1m,mode=1777"},
		CapDrop:        strslice.StrSlice{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		AutoRemove:     true,
		Init:           boolPointer(true),
		Resources:      container.Resources{Memory: filesMemory, PidsLimit: &pids, NanoCPUs: filesCPUs},
	}
	created, err := c.API.ContainerCreate(ctx, config, host, nil, nil, name)
	if err != nil {
		return "", err
	}
	if err := c.API.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		_ = c.API.ContainerRemove(context.WithoutCancel(ctx), created.ID, container.RemoveOptions{Force: true}) // best effort cleanup
		return "", fmt.Errorf("start the file helper of %s: %w", mounted.Source, err)
	}
	return created.ID, nil
}

// RemoveFileHelpers removes the file helpers that mount any of volumes, before the volumes are deleted: a volume a container mounts cannot
// be. A person browsing it sees the connection end.
func RemoveFileHelpers(ctx context.Context, c *engine.Client, project string, volumes []string) error {
	if len(volumes) == 0 {
		return nil
	}
	// one that exited is removing itself: wait for it, or the volume is still in use
	for wait := 0; ; wait++ {
		listed, err := fileHelpersOf(ctx, c, project, volumes)
		if err != nil {
			return err
		}
		if len(listed) == 0 {
			return nil
		}
		if wait == 50 {
			var left []string
			for _, helper := range listed {
				left = append(left, helperName(helper))
			}
			return fmt.Errorf("the file helpers %s are still there", strings.Join(left, ", "))
		}
		for _, helper := range listed {
			err := c.API.ContainerRemove(ctx, helper.ID, container.RemoveOptions{Force: true})
			if err != nil && !cerrdefs.IsNotFound(err) && !cerrdefs.IsConflict(err) {
				return fmt.Errorf("remove the file helper %s: %w", helperName(helper), err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// removeVolume deletes a volume whose file helpers were removed (RemoveFileHelpers). A request of the hub in between makes a helper
// again, and the volume is in use: the helper is removed and the volume tried again, a few times. A container that is not a file helper
// is a reason to fail.
func removeVolume(ctx context.Context, c *engine.Client, project, volume string) error {
	for attempt := 0; ; attempt++ {
		err := c.API.VolumeRemove(ctx, volume, true)
		if err == nil || !cerrdefs.IsConflict(err) || attempt == 4 {
			return err
		}
		if users, listErr := containersUsing(ctx, c, project, volume); listErr != nil || len(users) > 0 {
			return err
		}
		if err := RemoveFileHelpers(ctx, c, project, []string{volume}); err != nil {
			return err
		}
	}
}

// isFileHelper says whether a container's labels are those of a file helper of project.
func isFileHelper(labels map[string]string, project string) bool {
	return labels[engine.LabelProject] == project && labels[engine.LabelKind] == kindFiles
}

// helperName is a listed container's name.
func helperName(helper container.Summary) string {
	if len(helper.Names) == 0 {
		return helper.ID
	}
	return strings.TrimPrefix(helper.Names[0], "/")
}

// fileHelpersOf lists the file helpers of project that mount any of volumes, in one question to the engine.
func fileHelpersOf(ctx context.Context, c *engine.Client, project string, volumes []string) ([]container.Summary, error) {
	listed, err := c.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindFiles))})
	if err != nil {
		return nil, fmt.Errorf("list the file helpers of project %s: %w", project, err)
	}
	var found []container.Summary
	for _, helper := range listed {
		for _, volume := range volumes {
			mounts := slices.ContainsFunc(helper.Mounts, func(m container.MountPoint) bool { return m.Name == volume })
			if mounts || slices.Contains(helper.Names, "/"+fileHelperName(volume)) || slices.Contains(helper.Names, "/"+externalFileHelperName(project, volume)) {
				found = append(found, helper)
				break
			}
		}
	}
	return found, nil
}
