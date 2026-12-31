// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/docker/go-units"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/gitprep"
	"github.com/egzo-ai/egzo/internal/names"
)

// The kinds of what an instance leaves.
const (
	DataHome     = "home"
	DataDisk     = "disk"
	DataWorktree = "worktree"
	DataBranch   = "branch"
)

// RemovedAgent is an instance that is gone and left data: what the project still holds under a name no instance has.
type RemovedAgent struct {
	Name string `json:"name"`
	// Template and Actor are those of the instance that made the home or the worktree. A branch or a disk alone does not say.
	Template string      `json:"template,omitempty"`
	Actor    string      `json:"actor,omitempty"`
	Items    []AgentData `json:"items"`
}

// AgentData is one thing an instance left.
type AgentData struct {
	Kind string `json:"kind"`
	// Workspace is the git workspace of a worktree or a branch.
	Workspace string `json:"workspace,omitempty"`
	// Name is the volume of a home or a worktree, the branch, or the file of a disk image in the project's disks volume.
	Name string `json:"name"`
	// Bytes is what a disk image takes on the host, which is less than its size: it is sparse.
	Bytes *int64 `json:"bytes,omitempty"`
	// Unpushed and Committed are a branch's, nil for one git cannot read (gitprep.BranchInfo).
	Unpushed  *int       `json:"unpushed,omitempty"`
	Committed *time.Time `json:"committed,omitempty"`
}

// String is an item in a line, as an error lists it.
func (d AgentData) String() string {
	switch d.Kind {
	case DataHome:
		return "home: volume " + d.Name
	case DataWorktree:
		return fmt.Sprintf("worktree of workspace %s: volume %s", d.Workspace, d.Name)
	case DataDisk:
		return "disk image: " + d.Name
	case DataBranch:
		line := fmt.Sprintf("branch of workspace %s: %s", d.Workspace, d.Name)
		if d.Unpushed != nil && *d.Unpushed > 0 {
			line += fmt.Sprintf(", with %d commit(s) that were not pushed", *d.Unpushed)
		}
		return line
	}
	return d.Kind + ": " + d.Name
}

// leftUnder is what is left under a name: no items when nothing is.
func leftUnder(name string, removed []RemovedAgent) RemovedAgent {
	for _, left := range removed {
		if left.Name == name {
			return left
		}
	}
	return RemovedAgent{Name: name}
}

func (r RemovedAgent) has(kind string) bool {
	return slices.ContainsFunc(r.Items, func(item AgentData) bool { return item.Kind == kind })
}

// PrepBases is where the contents helper (`egzo prep contents`) finds the base clones, a directory per workspace. The disk images
// are at DiskImages.
const PrepBases = "/bases"

// VolumeContents is what the contents helper reads in volumes: what no label says.
type VolumeContents struct {
	Branches map[string][]gitprep.BranchInfo `json:"branches"` // by workspace
	Images   map[string]int64                `json:"images"`   // the bytes each disk image takes, by file name
}

// FindRemoved lists what instances that are gone left in the project, by name. What is shared is never in it: directory workspaces, base
// clones, existing engine volumes. It changes nothing, and needs env.Image to be of this release, which has the helper.
func FindRemoved(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string) ([]RemovedAgent, error) {
	contents, err := readVolumeContents(ctx, c, env, observed, project, dir)
	if err != nil {
		return nil, err
	}
	return removedOf(observed, project, contents), nil
}

// readVolumeContents looks in the base clones and the disks volume, in one container with no network that mounts them read-only.
func readVolumeContents(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string) (VolumeContents, error) {
	var contents VolumeContents
	cmd := []string{"/egzo", "prep", "contents"}
	var mounts []MountSpec
	for _, workspace := range baseWorkspaces(observed) {
		cmd = append(cmd, workspace)
		mounts = append(mounts, MountSpec{Source: BaseVolume(project, workspace), Target: PrepBases + "/" + workspace, ReadOnly: true})
	}
	if disks := observed.find("volume", DisksVolume(project)); disks != nil {
		mounts = append(mounts, MountSpec{Source: disks.Name, Target: DiskImages, ReadOnly: true})
	}
	if len(mounts) == 0 {
		return contents, nil
	}
	if err := ensureImage(ctx, c, env.Image); err != nil {
		return contents, err
	}
	out, err := RunPrep(ctx, c, quietPrep(env, project, dir, cmd, mounts))
	if err == nil {
		err = json.Unmarshal([]byte(out), &contents)
	}
	if err != nil {
		return contents, fmt.Errorf("read what is left in the base clones and the disks volume: %w", err)
	}
	return contents, nil
}

// removedOf puts together what the labels and the volumes say, sorted by name.
func removedOf(observed Observed, project string, contents VolumeContents) []RemovedAgent {
	taken := map[string]bool{}
	for _, name := range observed.InstanceNames() {
		taken[name] = true
	}
	byName := map[string]*RemovedAgent{}
	add := func(name string, item AgentData) *RemovedAgent {
		if taken[name] || !names.Instance(name) {
			return nil // an instance's own, or nothing a spawn could clash with
		}
		if byName[name] == nil {
			byName[name] = &RemovedAgent{Name: name}
		}
		byName[name].Items = append(byName[name].Items, item)
		return byName[name]
	}
	for _, r := range observed.Resources {
		if r.Type != "volume" || r.Instance == "" {
			continue
		}
		var left *RemovedAgent
		switch {
		case r.Name == homeVolume(project, r.Instance):
			left = add(r.Instance, AgentData{Kind: DataHome, Name: r.Name})
		case r.Kind == kindWorkspace:
			left = add(r.Instance, AgentData{Kind: DataWorktree, Workspace: r.Workspace, Name: r.Name})
		}
		if left != nil && left.Actor == "" {
			left.Template, left.Actor = r.Service, r.Actor
		}
	}
	for _, file := range sortedKeys(contents.Images) {
		if name, ok := diskImageInstance(project, file); ok {
			bytes := contents.Images[file]
			add(name, AgentData{Kind: DataDisk, Name: file, Bytes: &bytes})
		}
	}
	for _, workspace := range sortedKeys(contents.Branches) {
		for _, branch := range contents.Branches[workspace] {
			add(strings.TrimPrefix(branch.Name, gitprep.Branch("")), AgentData{Kind: DataBranch, Workspace: workspace, Name: branch.Name,
				Unpushed: branch.Unpushed, Committed: branch.Committed})
		}
	}
	all := make([]RemovedAgent, 0, len(byName))
	for _, left := range byName {
		all = append(all, *left)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all
}

// diskImageInstance is the instance whose home a file of the disks volume is the image of.
func diskImageInstance(project, file string) (string, bool) {
	name, ok := strings.CutPrefix(file, project+"_")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(name, "-home.img")
}

// WriteRemoved prints removed agents, a line per item of their data.
func WriteRemoved(all []RemovedAgent, now time.Time, out io.Writer) {
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tTEMPLATE\tACTOR\tKIND\tWORKSPACE\tITEM\tSIZE\tUNPUSHED\tLAST COMMIT")
	for _, left := range all {
		for _, item := range left.Items {
			size, unpushed, committed := "", "", ""
			if item.Kind == DataBranch {
				unpushed, committed = "unknown", "unknown"
			}
			if item.Bytes != nil {
				size = units.BytesSize(float64(*item.Bytes))
			}
			if item.Unpushed != nil {
				unpushed = fmt.Sprint(*item.Unpushed)
			}
			if item.Committed != nil {
				committed = Age(now.Sub(*item.Committed))
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				left.Name, left.Template, left.Actor, item.Kind, item.Workspace, item.Name, size, unpushed, committed)
		}
	}
	_ = table.Flush() // the output: nowhere else to report it
}
