// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/harness"
)

func gitProject() *config.Resolved {
	mount := config.Mount{Name: "repo", Mount: config.WorkspaceRoot + "/repo", Mode: "rw"}
	return &config.Resolved{
		Name: "proj",
		Workspaces: map[string]config.ResolvedWorkspace{
			"repo": {Git: &config.Git{URL: "https://github.com/acme/shop.git", Branch: "main"}},
			"data": {},
		},
		Agents: map[string]config.ResolvedAgent{
			"coder":  {Harness: "custom", Image: "x", Workdir: config.WorkspaceRoot + "/repo", Workspaces: []config.Mount{mount}},
			"tester": {Harness: "custom", Image: "x", Workdir: config.WorkspaceRoot + "/repo", Workspaces: []config.Mount{mount}},
			"docs":   {Harness: "custom", Image: "x", Workdir: config.WorkspaceRoot, Workspaces: []config.Mount{{Name: "data", Mount: config.WorkspaceRoot + "/data", Mode: "rw"}}},
		},
	}
}

func TestWorkspaceVolumeNamesCannotCollideWithAnyOtherVolumeOfTheProject(t *testing.T) {
	if got := WorkspaceVolume("proj", "data"); got != "proj_ws.data" {
		t.Errorf("directory volume = %q", got)
	}
	if got := BaseVolume("proj", "repo"); got != "proj_ws.repo.base" {
		t.Errorf("base volume = %q", got)
	}
	if got := WorktreeVolume("proj", "repo", "coder-1"); got != "proj_ws.repo.wt.coder-1" {
		t.Errorf("worktree volume = %q", got)
	}
	// an instance named base, or a workspace named like an agent's home, cannot reach another volume's name
	if WorktreeVolume("proj", "repo", "base") == BaseVolume("proj", "repo") {
		t.Error("a worktree of an instance called base is the base")
	}
	for _, other := range []string{"proj_control", "proj_ca", "proj_ca-private", "proj_egress", "proj_coder-home", "proj_x-home"} {
		for _, ours := range []string{WorkspaceVolume("proj", "x-home"), WorkspaceVolume("proj", "control"), BaseVolume("proj", "ca"), WorktreeVolume("proj", "ca", "private")} {
			if other == ours {
				t.Errorf("%s collides", other)
			}
		}
	}
}

func TestEveryInstanceThatListsAGitWorkspaceGetsAWorktreeVolumeNamedAfterIt(t *testing.T) {
	project := gitProject()
	plan := PlanWorktrees(project, "coder")
	if len(plan) != 1 || plan[0].Volume != "proj_ws.repo.wt.coder" || plan[0].Base != "proj_ws.repo.base" ||
		plan[0].URL != "https://github.com/acme/shop.git" || plan[0].Branch != "main" || plan[0].Workspace != "repo" {
		t.Errorf("plan = %+v", plan)
	}
	if got := PlanWorktrees(project, "docs"); len(got) != 0 {
		t.Errorf("an instance with only a directory workspace needs no worktree: %+v", got)
	}
}

func TestAnInstanceMountsItsOwnWorktreeAndTheBaseAsSiblings(t *testing.T) {
	project := gitProject()
	spec, err := agentContainer(project, "/p", "coder", project.Agents["coder"], "proj_coder", Inputs{}, engine.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	want := []MountSpec{
		{Source: "proj_ws.repo.wt.coder", Target: config.WorkspaceRoot + "/repo/coder"},
		{Source: "proj_ws.repo.base", Target: config.WorkspaceRoot + "/repo/.base"},
	}
	var got []MountSpec
	for _, m := range spec.Mounts {
		if strings.HasPrefix(m.Target, config.WorkspaceRoot+"/") {
			got = append(got, m)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("mounts = %+v, want %+v", got, want)
	}
	if spec.WorkingDir != config.WorkspaceRoot+"/repo/coder" {
		t.Errorf("working directory = %q", spec.WorkingDir)
	}
	for _, m := range got {
		if strings.Contains(m.Source, "tester") || m.Bind {
			t.Errorf("another instance's worktree, or the host, is mounted: %+v", m)
		}
	}
	if !slices.Contains(spec.OwnedVolumes, "proj_ws.repo.wt.coder") || slices.Contains(spec.OwnedVolumes, "proj_ws.repo.base") {
		t.Errorf("owned volumes = %v: the worktree is handed to the agent user, the shared base is not walked at every spawn", spec.OwnedVolumes)
	}
}

func TestAnExistingEngineVolumeIsMountedDirectlyWithoutOwnershipOrCopy(t *testing.T) {
	project := gitProject()
	project.Workspaces["media"] = config.ResolvedWorkspace{Volume: "nas-media"}
	project.Agents["viewer"] = config.ResolvedAgent{
		Harness: "custom", Image: "x", Workdir: config.WorkspaceRoot + "/media",
		Workspaces: []config.Mount{{Name: "media", Mount: config.WorkspaceRoot + "/media", Mode: "rw"}},
	}
	agent := project.Agents["viewer"]
	spec, err := agentContainer(project, "/p", "viewer", agent, "proj_viewer", Inputs{}, engine.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	var found *MountSpec
	for i := range spec.Mounts {
		if spec.Mounts[i].Target == config.WorkspaceRoot+"/media" {
			found = &spec.Mounts[i]
		}
	}
	if found == nil || found.Source != "nas-media" || !found.NoCopy || found.Bind || found.ReadOnly {
		t.Fatalf("mount = %+v, want nas-media with no copy and writable", found)
	}
	if slices.Contains(spec.OwnedVolumes, "nas-media") {
		t.Errorf("owned volumes = %v: an existing engine volume is never handed over or chowned", spec.OwnedVolumes)
	}
	if got := DirectoryWorkspacesOf(project, agent); len(got) != 0 {
		t.Errorf("directory workspaces = %v: a volume: workspace is not one egzo makes", got)
	}
	if got := describeWorkspaces(project, agent, "viewer"); len(got) != 1 || got[0].Kind != "directory" || got[0].Path != config.WorkspaceRoot+"/media" {
		t.Errorf("described = %+v", got)
	}
}

func TestTheWorkingDirectoryMovesIntoTheWorktreeOnlyForGitWorkspaces(t *testing.T) {
	project := gitProject()
	agent := project.Agents["coder"]
	for workdir, want := range map[string]string{
		config.WorkspaceRoot + "/repo":       config.WorkspaceRoot + "/repo/coder",
		config.WorkspaceRoot + "/repo/src":   config.WorkspaceRoot + "/repo/coder/src",
		config.WorkspaceRoot:                 config.WorkspaceRoot,
		config.WorkspaceRoot + "/repository": config.WorkspaceRoot + "/repository",
	} {
		agent.Workdir = workdir
		if got := instanceWorkdir(project, agent, "coder"); got != want {
			t.Errorf("workdir %q became %q, want %q", workdir, got, want)
		}
	}
	docs := project.Agents["docs"]
	docs.Workdir = config.WorkspaceRoot + "/data"
	if got := instanceWorkdir(project, docs, "docs"); got != config.WorkspaceRoot+"/data" {
		t.Errorf("a directory workspace's working directory moved: %q", got)
	}
}

func TestDirectoryWorkspacesOfAnAgentAreTheOnesWithoutGit(t *testing.T) {
	project := gitProject()
	if got := DirectoryWorkspacesOf(project, project.Agents["docs"]); !slices.Equal(got, []string{"data"}) {
		t.Errorf("docs = %v", got)
	}
	if got := DirectoryWorkspacesOf(project, project.Agents["coder"]); len(got) != 0 {
		t.Errorf("coder = %v: a git workspace is not a directory", got)
	}
}

func TestOnlyBaseVolumesAreBasesAndDownKeepsEveryVolumeWithData(t *testing.T) {
	observed := Observed{Resources: []Resource{
		{Type: "volume", Name: "proj_ws.repo.base", Kind: kindWorkspace, Workspace: "repo"},
		{Type: "volume", Name: "proj_ws.data", Kind: kindWorkspace, Workspace: "data"},
		{Type: "volume", Name: "proj_ws.repo.wt.a", Kind: kindWorkspace, Workspace: "repo", Instance: "a"},
		{Type: "container", Name: "proj-a", Kind: kindAgent, Instance: "a", State: "running"},
		{Type: "volume", Name: "proj_ws.repo.wt.gone", Kind: kindWorkspace, Workspace: "repo", Instance: "gone"},
		{Type: "volume", Name: "proj_a-home", Kind: kindAgent, Instance: "a"},
		{Type: "volume", Name: "proj_control", Kind: kindControl},
	}}
	if got := baseWorkspaces(observed); !slices.Equal(got, []string{"repo"}) {
		t.Errorf("bases = %v", got)
	}
	kept := map[string]string{}
	for _, r := range observed.Resources {
		if what := dataVolume(r); what != "" {
			kept[r.Name] = what
		}
	}
	if want := map[string]string{
		"proj_ws.repo.base": "base clone of workspace repo", "proj_ws.data": "workspace data", "proj_ws.repo.wt.a": "worktree of a in workspace repo",
		"proj_ws.repo.wt.gone": "worktree of gone in workspace repo", "proj_a-home": "home of a",
	}; !maps.Equal(kept, want) {
		t.Errorf("down keeps %v, want %v", kept, want)
	}
}

func TestAnInstanceIsToldItsOwnWorkspacesAndNothingAboutOtherAgents(t *testing.T) {
	project := gitProject()
	agent := project.Agents["coder"]
	agent.Workspaces = append(agent.Workspaces, config.Mount{Name: "data", Mount: config.WorkspaceRoot + "/data", Mode: "ro"})
	got := describeWorkspaces(project, agent, "coder-2")
	want := []harness.Workspace{
		{Name: "repo", Kind: "git", Path: config.WorkspaceRoot + "/repo/coder-2", Mode: "rw", Branch: "egzo/coder-2", From: "main"},
		{Name: "data", Kind: "directory", Path: config.WorkspaceRoot + "/data", Mode: "ro"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("described %+v\nwant %+v", got, want)
	}
	if none := describeWorkspaces(project, config.ResolvedAgent{}, "x"); len(none) != 0 {
		t.Errorf("an agent without workspaces is told %+v", none)
	}
}
