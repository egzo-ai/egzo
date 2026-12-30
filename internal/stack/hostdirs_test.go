// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/engine"
)

var localEngine = &engine.Client{Host: "unix:///var/run/docker.sock"}

func TestMissingHostDirectoriesAreMadeAndTheOthersLeftAlone(t *testing.T) {
	dir := t.TempDir()
	there, missing := filepath.Join(dir, "there"), filepath.Join(dir, "a", "missing")
	if err := os.Mkdir(there, 0o700); err != nil {
		t.Fatal(err)
	}
	workspaces := map[string]config.ResolvedWorkspace{"a": {Volume: missing}, "b": {Volume: missing}, "c": {Volume: there}, "d": {Volume: "name"}, "e": {}}
	found, err := missingHostDirectories(localEngine, workspaces)
	if err != nil || !slices.Equal(found, []hostDirectory{{"a", missing}}) {
		t.Fatalf("missing = %v, %v", found, err)
	}
	var out strings.Builder
	if err := makeHostDirectories(found, "1000:1000", true, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(missing); err == nil || out.String() != "create directory "+missing+"\n" {
		t.Errorf("a dry run made the directory, or did not say it would: %q", out.String())
	}
	if err := makeHostDirectories(found, "1000:1000", false, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(missing); err != nil || !info.IsDir() {
		t.Errorf("not made: %v", err)
	}
	if info, err := os.Stat(there); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory that was there changed: %v, %v", info.Mode(), err)
	}
	if found, err := missingHostDirectories(localEngine, workspaces); err != nil || len(found) != 0 {
		t.Errorf("still missing: %v, %v", found, err)
	}
}

func TestAHostPathThatIsNotADirectoryIsRefusedOnlyWithALocalEngine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, filepath.Join(file, "under")} {
		workspaces := map[string]config.ResolvedWorkspace{"notes": {Volume: path}}
		if _, err := missingHostDirectories(localEngine, workspaces); err == nil || !strings.Contains(err.Error(), `workspace "notes"`) || !strings.Contains(err.Error(), "not a directory") {
			t.Errorf("%s: err = %v", path, err)
		}
		if found, err := missingHostDirectories(&engine.Client{Host: "tcp://10.0.0.1:2376"}, workspaces); err != nil || len(found) != 0 {
			t.Errorf("a remote engine's path was looked up here: %v, %v", found, err)
		}
	}
}

func TestADirectoryThisUserMayNotMakeIsLeftToTheEngineWithAWarning(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may make any directory")
	}
	closed := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	var out, warnings strings.Builder
	if err := makeHostDirectories([]hostDirectory{{"notes", filepath.Join(closed, "x")}}, "1000:1000", false, &out, &warnings); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || !strings.Contains(warnings.String(), `workspace "notes"`) {
		t.Errorf("out %q, warnings %q", out.String(), warnings.String())
	}
}

func TestAHostDirectoryIsMountedByItsPathInAnInstanceSpawnedFromThePublishedTemplate(t *testing.T) {
	project := gitProject()
	project.Workspaces["notes"] = config.ResolvedWorkspace{Volume: "/home/me/notes"}
	project.Agents["viewer"] = config.ResolvedAgent{
		Harness: "custom", Image: "x", Workdir: config.WorkspaceRoot + "/notes",
		Workspaces: []config.Mount{{Name: "notes", Mount: config.WorkspaceRoot + "/notes", Mode: "ro"}},
	}
	published, err := Publish(project, "/p", "egzo:test", "", "1000:1000")
	if err != nil {
		t.Fatal(err)
	}
	data, err := published.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if published, err = ParsePublished(data); err != nil {
		t.Fatal(err)
	}
	view := published.View(map[string]string{"viewer-1": "viewer"})
	agent := view.Agents["viewer-1"]
	spec, err := agentContainer(view, "/p", "viewer-1", agent, "n", Inputs{}, engine.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	want := MountSpec{Bind: true, Create: true, Source: "/home/me/notes", Target: config.WorkspaceRoot + "/notes", ReadOnly: true}
	if !slices.Contains(spec.Mounts, want) {
		t.Errorf("mounts = %+v, want %+v", spec.Mounts, want)
	}
	if slices.Contains(spec.OwnedVolumes, "/home/me/notes") {
		t.Errorf("owned volumes = %v: a host directory is never chowned", spec.OwnedVolumes)
	}
	if got := describeWorkspaces(view, agent, "viewer-1"); len(got) != 1 || got[0].Kind != "directory" || !got[0].Host || got[0].Mode != "ro" {
		t.Errorf("described = %+v, want a read-only directory of the host", got)
	}
	if got := DirectoryWorkspacesOf(view, agent); len(got) != 0 {
		t.Errorf("directory workspaces = %v: egzo makes no volume for it", got)
	}
}

func TestTheFilesPageMountsAHostDirectoryUnderAHelperOfItsProject(t *testing.T) {
	c, fake := newHelperEngine(t)
	source := func(context.Context) (Published, error) {
		return Published{
			Image: "egzo:test", User: "1000:1000",
			Templates: map[string]Template{"writer": {Workspaces: map[string]config.ResolvedWorkspace{"notes": {Volume: "/home/me/notes"}}}},
		}, nil
	}
	names := map[string]bool{}
	for _, project := range []string{"p", "q", "p"} {
		id, err := FileHelper(context.Background(), c, source, project, FilesTarget{Workspace: "notes"})
		if err != nil {
			t.Fatal(err)
		}
		helper := fake.containers[id]
		if !slices.Equal(helper.volumes, []string{"/home/me/notes"}) || !strings.HasPrefix(helper.name, "files-dir."+project+".") {
			t.Errorf("helper = %+v", helper)
		}
		names[helper.name] = true
	}
	if len(names) != 2 {
		t.Errorf("helpers = %v, want one for each project", names)
	}
	if _, err := FileHelper(context.Background(), c, source, "p", FilesTarget{Workspace: "notes", Instance: "x"}); err == nil {
		t.Error("a host directory has no instance")
	}
}
