// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	LeftoverHome     = "home"
	LeftoverDisk     = "disk"
	LeftoverWorktree = "worktree"
	LeftoverBranch   = "branch"
)

// Leftovers is what instances of one name left: what the project still holds under a name no instance has.
type Leftovers struct {
	Name string `json:"name"`
	// Template and Actor are those of the instance that made the home or the worktree. A branch or a disk alone does not say.
	Template string     `json:"template,omitempty"`
	Actor    string     `json:"actor,omitempty"`
	Items    []Leftover `json:"items"`
}

// Leftover is one thing an instance left.
type Leftover struct {
	Kind string `json:"kind"`
	// Workspace is the git workspace of a worktree or a branch.
	Workspace string `json:"workspace,omitempty"`
	// Name is the volume of a home or a worktree, the branch, or the file of a disk image in the project's disks volume.
	Name string `json:"name"`
	// Bytes is what a disk image takes on the host, which is less than its size: it is sparse.
	Bytes *int64 `json:"bytes,omitempty"`
	// Unpushed and Committed are a branch's (gitprep.BranchInfo).
	Unpushed  *int       `json:"unpushed,omitempty"`
	Committed *time.Time `json:"committed,omitempty"`
}

// LeftoverBases is where the leftovers helper (`egzo prep leftovers`) finds the base clones, a directory per workspace. The disk images
// are at DiskImages.
const LeftoverBases = "/bases"

// VolumeContents is what the leftovers helper reads in volumes: what no label says.
type VolumeContents struct {
	Branches map[string][]gitprep.BranchInfo `json:"branches"` // by workspace
	Images   map[string]int64                `json:"images"`   // the bytes each disk image takes, by file name
}

// FindLeftovers lists what instances that are gone left in the project, by name. What is shared is never in it: directory workspaces, base
// clones, existing engine volumes. It changes nothing, and needs env.Image to be of this release, which has the helper.
func FindLeftovers(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string) ([]Leftovers, error) {
	contents, err := readVolumeContents(ctx, c, env, observed, project, dir)
	if err != nil {
		return nil, err
	}
	return leftoversOf(observed, project, contents), nil
}

// readVolumeContents looks in the base clones and the disks volume, in one container with no network that mounts them read-only.
func readVolumeContents(ctx context.Context, c *engine.Client, env PrepEnv, observed Observed, project, dir string) (VolumeContents, error) {
	var contents VolumeContents
	cmd := []string{"/egzo", "prep", "leftovers"}
	var mounts []MountSpec
	for _, workspace := range baseWorkspaces(observed) {
		cmd = append(cmd, workspace)
		mounts = append(mounts, MountSpec{Source: BaseVolume(project, workspace), Target: LeftoverBases + "/" + workspace, ReadOnly: true})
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

// leftoversOf puts together what the labels and the volumes say, sorted by name.
func leftoversOf(observed Observed, project string, contents VolumeContents) []Leftovers {
	taken := map[string]bool{}
	for _, name := range observed.InstanceNames() {
		taken[name] = true
	}
	byName := map[string]*Leftovers{}
	add := func(name string, item Leftover) *Leftovers {
		if taken[name] || !names.Instance(name) {
			return nil // an instance's own, or nothing a spawn could clash with
		}
		if byName[name] == nil {
			byName[name] = &Leftovers{Name: name}
		}
		byName[name].Items = append(byName[name].Items, item)
		return byName[name]
	}
	for _, r := range observed.Resources {
		if r.Type != "volume" || r.Instance == "" {
			continue
		}
		var left *Leftovers
		switch {
		case r.Name == homeVolume(project, r.Instance):
			left = add(r.Instance, Leftover{Kind: LeftoverHome, Name: r.Name})
		case r.Kind == kindWorkspace:
			left = add(r.Instance, Leftover{Kind: LeftoverWorktree, Workspace: r.Workspace, Name: r.Name})
		}
		if left != nil && left.Actor == "" {
			left.Template, left.Actor = r.Service, r.Actor
		}
	}
	for _, file := range sortedKeys(contents.Images) {
		if name, ok := diskImageInstance(project, file); ok {
			bytes := contents.Images[file]
			add(name, Leftover{Kind: LeftoverDisk, Name: file, Bytes: &bytes})
		}
	}
	for _, workspace := range sortedKeys(contents.Branches) {
		for _, branch := range contents.Branches[workspace] {
			add(strings.TrimPrefix(branch.Name, gitprep.Branch("")), Leftover{Kind: LeftoverBranch, Workspace: workspace, Name: branch.Name,
				Unpushed: &branch.Unpushed, Committed: &branch.Committed})
		}
	}
	all := make([]Leftovers, 0, len(byName))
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

// WriteLeftovers prints leftovers, a line per item.
func WriteLeftovers(all []Leftovers, now time.Time, out io.Writer) {
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tTEMPLATE\tACTOR\tKIND\tWORKSPACE\tITEM\tSIZE\tUNPUSHED\tLAST COMMIT")
	for _, left := range all {
		for _, item := range left.Items {
			size, unpushed, committed := "", "", ""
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
