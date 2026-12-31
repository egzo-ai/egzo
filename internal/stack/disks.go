// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/go-units"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
)

// Disks (runtime: {disk: SIZE}, #318). Under Kata every volume reaches the guest over virtio-fs, which is slow on small files. An
// instance's own volumes, its home and its clones, can instead be ext4 disk images that Kata attaches to the VM as disks:
//
//	<project>_disks                    the project volume that holds the images, <volume>.img each
//	/run/kata-containers/shared/direct-volumes/<base64url(mountpoint)>/mountInfo.json
//	                                   Kata's registration of a volume: the engine hands a named volume to the runtime as a bind mount of
//	                                   its mountpoint, and Kata's runtime attaches the device the registration names in place of sharing
//	                                   the folder. Any other runtime ignores it and mounts the folder.
//
// A volume is a disk exactly when its image is there. egzo cannot tell Kata from the engine before a start, so it always makes the image
// and the registration; once the agent runs it reads the agent's own mounts, and an image made for nothing is deleted again.

// KataDirectVolumes is where Kata's runtime looks for the registrations of disk volumes, on a rootful host.
const KataDirectVolumes = "/run/kata-containers/shared/direct-volumes"

const kindDisks = "disks"

// DisksVolume is the project volume that holds the disk images of its instances' own volumes.
func DisksVolume(project string) string { return project + "_disks" }

// DiskKey is the name of a volume's registration folder: its mountpoint in base64, URL-safe and padded, as Kata's runtime reads it.
func DiskKey(mountpoint string) string { return base64.URLEncoding.EncodeToString([]byte(mountpoint)) }

// DiskJob is what the disk helper (`egzo prep disk`) does, in one container: it mounts the disks volume at DiskImages and the
// registrations folder at DiskRegistry.
type DiskJob struct {
	Size  int64  `json:"size,omitempty"`  // of the images to make, in bytes
	Owner string `json:"owner,omitempty"` // "uid:gid" of the root of the images to make
	// Dirs are the directories the images hold from the start, on top of an empty root: the workspace root, which the agent
	// needs writable before the guest creates a mount target under it, and which the host cannot add to an image later.
	Dirs []string `json:"dirs,omitempty"`
	// Images is the disks volume's folder on the host: a registration names the image <Images>/<name>.img.
	Images string      `json:"images"`
	Disks  []DiskEntry `json:"disks"`
}

// DiskEntry is one volume of a DiskJob.
type DiskEntry struct {
	Name string `json:"name"` // the volume: its image is <name>.img in the disks volume
	Key  string `json:"key"`  // its registration folder (DiskKey), empty when the volume is gone
	Do   string `json:"do"`   // make, register (when the image is there) or forget
}

// The disk helper's mount points.
const (
	DiskImages   = "/disks"
	DiskRegistry = "/registry"
)

// DiskRegistration is Kata's mountInfo.json for a disk image.
func DiskRegistration(device string) []byte {
	data, _ := json.Marshal(map[string]string{"volume-type": "directvol", "device": device, "fstype": "ext4"})
	return data
}

// diskSize is the size disk: says, or 0 when the template has none.
func diskSize(t Template) int64 {
	if t.Agent.Runtime == nil || t.Agent.Runtime.Disk == "" {
		return 0
	}
	size, err := units.RAMInBytes(t.Agent.Runtime.Disk)
	if err != nil || size <= 0 {
		return 0 // `up` refused it
	}
	return size
}

// diskResult is what the helper did with each volume ("made"; "registered", or "present" when the registration was already there;
// "forgot"; or "failed: why"), and how many images are left in the disks volume.
type diskResult struct {
	done map[string]string
	left int
}

// runDisks runs a disk job. Without a disks volume there is nothing to register or forget, and none is made unless the job makes a disk.
// A job with no volume only counts the images. An entry with no key gets the key of its volume, which must exist unless it is forgotten.
func runDisks(ctx context.Context, c *engine.Client, env PrepEnv, project, dir string, job DiskJob) (diskResult, error) {
	result := diskResult{done: map[string]string{}}
	disks := DisksVolume(project)
	identity := engine.Identity{Project: project, Service: kindDisks, Kind: kindDisks, ProjectDir: dir}
	making := false
	for _, d := range job.Disks {
		making = making || d.Do == "make"
	}
	madeDisks := false
	if making {
		var err error
		if madeDisks, err = ensureVolume(ctx, c, disks, identity); err != nil {
			return result, err
		}
	}
	inspected, err := c.API.VolumeInspect(ctx, disks)
	if err != nil {
		if exists, _ := volumeExists(ctx, c, disks); !exists {
			return result, nil
		}
		return result, fmt.Errorf("inspect volume %s: %w", disks, err)
	}
	job.Images = inspected.Mountpoint
	for i, d := range job.Disks {
		if d.Key != "" {
			continue
		}
		if volume, err := c.API.VolumeInspect(ctx, d.Name); err == nil {
			job.Disks[i].Key = DiskKey(volume.Mountpoint)
		} else if d.Do != "forget" {
			return result, fmt.Errorf("inspect volume %s: %w", d.Name, err)
		} else if there, ok := siblingMountpoint(inspected.Mountpoint, disks, d.Name); ok {
			job.Disks[i].Key = DiskKey(there)
		}
	}
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return result, err
	}
	encoded, err := json.Marshal(job)
	if err != nil {
		return result, err
	}
	stdout, err := RunPrep(ctx, c, PrepSpec{
		Image: env.Image,
		Cmd:   []string{"/egzo", "prep", "disk", string(encoded)},
		Mounts: []MountSpec{
			{Source: disks, Target: DiskImages},
			{Source: KataDirectVolumes, Target: DiskRegistry, Bind: true, Create: true},
		},
		// the image's starting directories (DiskJob.Dirs) belong to the agent, and the helper runs with every capability dropped
		CapAdd:   []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"},
		Identity: engine.Identity{Project: project, Service: "prep", Kind: "prep", ProjectDir: dir},
		Timeout:  2 * time.Minute,
	})
	if err != nil {
		if madeDisks { // a host where the helper cannot run has no disks volume, so nothing else tries
			_ = c.API.VolumeRemove(context.WithoutCancel(ctx), disks, true) // best effort cleanup
		}
		return result, err
	}
	for _, line := range strings.Split(stdout, "\n") {
		verb, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "left":
			result.left, _ = strconv.Atoi(rest)
		case "made", "registered", "present", "forgot":
			result.done[rest] = verb
		case "failed":
			name, why, _ := strings.Cut(rest, " ")
			result.done[name] = "failed: " + why
		}
	}
	return result, nil
}

// siblingMountpoint is where a volume that is gone was mounted from, told from the mountpoint of another one: an engine keeps its volumes in
// a folder each, by name.
func siblingMountpoint(mountpoint, volume, gone string) (string, bool) {
	if strings.Count(mountpoint, "/"+volume+"/") != 1 {
		return "", false
	}
	return strings.Replace(mountpoint, "/"+volume+"/", "/"+gone+"/", 1), true
}

// ownVolumes lists the volumes of an instance that are its own and can be disks: its home, which holds its workspaces too.
func ownVolumes(observed Observed, project, name string) []string {
	var volumes []string
	for _, r := range observed.Resources {
		if r.Type == "volume" && r.Instance == name && r.Name == homeVolume(project, name) {
			volumes = append(volumes, r.Name)
		}
	}
	sort.Strings(volumes)
	return volumes
}

// RegisterDisks writes again the registrations of the instances' disk volumes that are missing: /run is a tmpfs, and after the host
// restarts an agent started without them would see the empty folder of its volume. `up` and `start` do it before an agent starts.
func RegisterDisks(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string, instances []string, out io.Writer) error {
	job := DiskJob{}
	for _, name := range instances {
		for _, volume := range ownVolumes(observed, project, name) {
			job.Disks = append(job.Disks, DiskEntry{Name: volume, Do: "register"})
		}
	}
	if observed.find("volume", DisksVolume(project)) == nil || len(job.Disks) == 0 {
		return nil
	}
	result, err := runDisks(ctx, c, env, project, dir, job)
	if err != nil {
		return fmt.Errorf("register the disk volumes again: %w", err)
	}
	for _, d := range job.Disks {
		if result.done[d.Name] == "registered" {
			fmt.Fprintf(out, "register disk %s\n", d.Name)
		}
	}
	return nil
}

// diskKeys reads the registration keys of volumes, while they exist: a volume that is gone has no mountpoint to read.
func diskKeys(ctx context.Context, c *engine.Client, observed Observed, project string, volumes []string) map[string]string {
	keys := map[string]string{}
	if observed.find("volume", DisksVolume(project)) == nil {
		return keys
	}
	for _, name := range volumes {
		if volume, err := c.API.VolumeInspect(ctx, name); err == nil {
			keys[name] = DiskKey(volume.Mountpoint)
		}
	}
	return keys
}

// removedOnly keeps the keys of the volumes that are gone: an image goes only once its volume did, and the files of a volume that could
// not be removed are still in it.
func removedOnly(keys map[string]string, exists func(name string) bool) map[string]string {
	gone := map[string]string{}
	for name, key := range keys {
		if !exists(name) {
			gone[name] = key
		}
	}
	return gone
}

var errImagesLeft = errors.New("the disk images and their registrations were not deleted")

// warnImagesLeft makes a warning of errImagesLeft, for `project down`: a few files are no reason to keep what is being removed.
func warnImagesLeft(err error, out io.Writer) error {
	if errors.Is(err, errImagesLeft) {
		fmt.Fprintf(out, "warning: %v\n", err)
		return nil
	}
	return err
}

// forgetDisks deletes the images and the registrations of the volumes in keys (diskKeys) that were removed. With all, it also removes
// the disks volume when no image is left in it. It fails with errImagesLeft when the helper does.
func forgetDisks(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string, keys map[string]string, all bool, out io.Writer) error {
	disks := observed.find("volume", DisksVolume(project))
	gone := removedOnly(keys, func(name string) bool {
		exists, err := volumeExists(ctx, c, name)
		return exists || err != nil
	})
	if disks == nil || (len(gone) == 0 && !all) {
		return nil
	}
	job := DiskJob{}
	for _, name := range sortedKeys(gone) {
		job.Disks = append(job.Disks, DiskEntry{Name: name, Key: gone[name], Do: "forget"})
	}
	result, err := runDisks(ctx, c, env, project, dir, job)
	if err != nil {
		return fmt.Errorf("%w in %s: %w", errImagesLeft, disks.Name, err)
	}
	for _, d := range job.Disks {
		if result.done[d.Name] == "forgot" {
			fmt.Fprintf(out, "remove disk %s\n", d.Name)
		}
	}
	if !all {
		return nil
	}
	if result.left > 0 {
		fmt.Fprintf(out, "keep volume %s (the disk images of %d homes)\n", disks.Name, result.left)
		return nil
	}
	fmt.Fprintf(out, "remove volume %s\n", disks.Name)
	return c.API.VolumeRemove(ctx, disks.Name, true)
}

// prepareWorkspaceRoot makes the workspace root in an instance's home, writable by the agent. It is where the agent finds its
// workspaces (config.WorkspaceRoot): a directory workspace or a worktree is mounted under it, and the engine's guest creates the
// parent of a mount target itself, as root. Without this an agent could not make its clone there, and one that starts at the
// workspace root could not write in it. A disk gets the same directory in its image (DiskJob.Dirs), and the directory in the
// volume stays as the fallback for a runtime that turns out not to be Kata: egzo deletes the image then, and the home is the
// volume, with the workspace root in it.
func prepareWorkspaceRoot(ctx context.Context, c *engine.Client, p spawnPlan) error {
	if !hasHome(p.template.Agent) {
		return nil
	}
	owner := p.env.User
	if owner == "" {
		owner = "0:0" // the engine maps users itself: the agent is root in its container
	}
	_, err := RunPrep(ctx, c, PrepSpec{
		Image:    p.env.Image,
		Cmd:      []string{"/egzo", "prep", "mkdir", owner, "/instance/" + filepath.Base(config.WorkspaceRoot)},
		Mounts:   []MountSpec{{Source: homeVolume(p.project, p.name), Target: "/instance"}},
		CapAdd:   []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"},
		Identity: engine.Identity{Project: p.project, Service: "prep", Kind: "prep", ProjectDir: p.dir},
		Timeout:  time.Minute,
	})
	if err != nil {
		return fmt.Errorf("agent %q: make the workspace root in its home: %w", p.name, err)
	}
	return nil
}

// diskVolume is an own volume of an instance being spawned: whether the spawn made it, and where the agent mounts it.
type diskVolume struct {
	name, target string
	made         bool
}

// prepareDisks readies an instance's own volumes before its container is created. The volumes the spawn made become disks when the template
// says disk:, and lose any registration a volume of the same name left otherwise; the volumes that were there keep what they are, and a disk among
// them is registered again. It returns the volumes that are disks.
func prepareDisks(ctx context.Context, c *engine.Client, p spawnPlan, volumes []diskVolume, out io.Writer) ([]diskVolume, error) {
	size := diskSize(p.template)
	haveDisks, err := volumeExists(ctx, c, DisksVolume(p.project))
	if err != nil {
		return nil, err
	}
	owner := p.env.User
	if owner == "" {
		owner = "0:0" // the engine maps users itself: the agent is root in its container
	}
	job := DiskJob{Size: size, Owner: owner}
	if size > 0 {
		// The workspace root, in the image: the agent's home is the disk, and a mount target under it is made by the guest.
		job.Dirs = []string{filepath.Base(config.WorkspaceRoot)}
	}
	for _, v := range volumes {
		switch {
		case v.made && size > 0:
			job.Disks = append(job.Disks, DiskEntry{Name: v.name, Do: "make"})
		case v.made && haveDisks:
			job.Disks = append(job.Disks, DiskEntry{Name: v.name, Do: "forget"}) // a registration an earlier volume of the name left
		case !v.made && haveDisks:
			job.Disks = append(job.Disks, DiskEntry{Name: v.name, Do: "register"})
		}
	}
	if len(job.Disks) == 0 {
		return nil, nil
	}
	result, err := runDisks(ctx, c, p.env, p.project, p.dir, job)
	if err != nil {
		if size == 0 {
			return nil, err
		}
		fmt.Fprintf(out, "warning: agent %q: disk: had no effect: its disk images could not be made: %v\n", p.name, err)
		return nil, nil
	}
	var disks []diskVolume
	for _, v := range volumes {
		done := result.done[v.name]
		switch {
		case done == "made":
			fmt.Fprintf(out, "make disk %s (%s)\n", v.name, p.template.Agent.Runtime.Disk)
			disks = append(disks, v)
		case done == "registered" || done == "present":
			disks = append(disks, v)
		case strings.HasPrefix(done, "failed: "):
			fmt.Fprintf(out, "warning: agent %q: disk: had no effect on %s: its disk image could not be made: %s\n", p.name, v.name, strings.TrimPrefix(done, "failed: "))
		}
	}
	return disks, nil
}

// checkDisks reads the agent's own mounts once it runs: a disk volume is mounted as the root of an ext4 filesystem of its own. One that
// is not means the runtime is not Kata, and it is a folder: an image the spawn made for it is deleted with its registration; an image that
// was there before holds files, and is kept.
func checkDisks(ctx context.Context, c *engine.Client, p spawnPlan, id string, disks []diskVolume, out io.Writer) {
	if len(disks) == 0 {
		return
	}
	runtime := p.template.Agent.Runtime
	name := "the engine's default"
	if runtime != nil && runtime.Name != "" {
		name = runtime.Name
	}
	read, err := c.Exec(ctx, id, []string{"cat", "/proc/self/mountinfo"}, nil)
	if err == nil && read.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", read.ExitCode, strings.TrimSpace(string(read.Stderr)))
	}
	if err != nil {
		fmt.Fprintf(out, "warning: agent %q: could not tell whether its disk volumes are disks: `cat /proc/self/mountinfo` in it: %v\n", p.name, err)
		return
	}
	var forget []string
	for _, d := range disks {
		if OnDisk(string(read.Stdout), d.target) {
			continue
		}
		if d.made {
			fmt.Fprintf(out, "warning: agent %q: disk: had no effect on %s: the runtime %s is not Kata, and the volume is a folder; its disk image is deleted\n", p.name, d.name, name)
			forget = append(forget, d.name)
		} else {
			fmt.Fprintf(out, "warning: agent %q: the volume %s is a disk image, which only Kata mounts: under the runtime %s the agent sees an empty folder; its files stay in the image\n", p.name, d.name, name)
		}
	}
	if len(forget) == 0 {
		return
	}
	job := DiskJob{}
	for _, volume := range forget {
		job.Disks = append(job.Disks, DiskEntry{Name: volume, Do: "forget"})
	}
	if _, err := runDisks(ctx, c, p.env, p.project, p.dir, job); err != nil { // the agent runs fine: a few files are left
		fmt.Fprintf(out, "warning: agent %q: the unused disk images of %s were not deleted: %v\n", p.name, strings.Join(forget, ", "), err)
	}
}

// OnDisk says whether, in a /proc/<pid>/mountinfo, target is the root of an ext4 filesystem: a disk Kata attached. A folder bind-mounted
// from the host is not the root of its filesystem, whatever that filesystem is.
func OnDisk(mountinfo, target string) bool {
	for _, line := range strings.Split(mountinfo, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		fields, tail := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 5 || len(tail) < 1 || fields[4] != target {
			continue
		}
		return fields[3] == "/" && tail[0] == "ext4"
	}
	return false
}

// checkDiskUsers refuses to start an instance on a disk volume another container mounts, but for except, which its caller stops first: Kata attaches an image to every VM that asks, and
// ext4 does not survive two writers.
func checkDiskUsers(ctx context.Context, c *engine.Client, disks []diskVolume, except ...string) error {
	for _, d := range disks {
		listed, err := c.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("volume", d.name))})
		if err != nil {
			return fmt.Errorf("list the containers that use %s: %w", d.name, err)
		}
		var names []string
		for _, item := range listed {
			if !slices.Contains(except, item.ID) {
				names = append(names, helperName(item))
			}
		}
		if len(names) > 0 {
			return fmt.Errorf("the volume %s is a disk image and the container %s mounts it: a disk is mounted by one container at a time; remove %s first",
				d.name, strings.Join(names, ", "), strings.Join(names, ", "))
		}
	}
	return nil
}
