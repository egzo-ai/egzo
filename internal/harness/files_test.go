// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"strings"
	"testing"
)

func flag(value bool) *bool { return &value }

func TestEveryAgentIsToldItsHomeMemoryAndWhereAPersonCanLeaveFiles(t *testing.T) {
	const oneGiB = int64(1 << 30)
	notes := Workspace{Name: "notes", Kind: "directory", Path: "/home/agent/workspace/notes", Mode: "rw"}

	withHub := filesInstructions(Files{Home: flag(true), Hub: flag(true)}, oneGiB, []Workspace{notes})
	for _, needed := range []string{
		"Your files:",
		"/home/agent is your disk. It survives a restart of this sandbox and is deleted with you.",
		"/tmp and /var/tmp are memory, up to 1 GiB each. They count toward your memory limit, if you have one, and are emptied on a restart. Put large builds and anything you need later in your home.",
		"The places where you can leave a file for a person (they open them in the hub's Files page):",
		"- /home/agent/workspace/notes (the directory workspace \"notes\")",
		"Outside these places, people cannot open your home or /tmp.",
		"To give a person a file, put it in one of the places above and name the workspace and the path inside it",
		"Your workspaces are fixed by the project's configuration: a directory you make next to them is not a workspace, and nobody else sees it.",
	} {
		if !strings.Contains(withHub, needed) {
			t.Errorf("an agent with a writable directory workspace is not told %q:\n%s", needed, withHub)
		}
	}
	if strings.Contains(withHub, "scratch") || strings.Contains(withHub, "secret-other") {
		t.Errorf("the section names a workspace the agent does not have:\n%s", withHub)
	}

	withoutHub := filesInstructions(Files{Home: flag(true), Hub: flag(false)}, oneGiB, []Workspace{notes})
	if !strings.Contains(withoutHub, "The places where you can leave a file for a person (they open them on the machine that runs this project, with the engine's tools):") {
		t.Errorf("without a hub, the agent is not told a person opens files on the engine's machine:\n%s", withoutHub)
	}
	if strings.Contains(withoutHub, "Files page") {
		t.Errorf("without a hub, the agent is promised a hub Files page:\n%s", withoutHub)
	}
	if !strings.Contains(withoutHub, "/home/agent/workspace/notes (the directory workspace \"notes\")") {
		t.Errorf("without a hub, the writable workspace is not a place a person can open:\n%s", withoutHub)
	}

	unknownHub := filesInstructions(Files{Home: flag(true)}, oneGiB, []Workspace{notes})
	if !strings.Contains(unknownHub, "The places where you can leave a file for a person:") {
		t.Errorf("with an unknown hub, the agent is not given neutral wording:\n%s", unknownHub)
	}
	if strings.Contains(unknownHub, "Files page") || strings.Contains(unknownHub, "machine that runs this project") {
		t.Errorf("with an unknown hub, the agent is told which way people open files:\n%s", unknownHub)
	}

	unknownAll := filesInstructions(Files{}, oneGiB, []Workspace{notes})
	if strings.Contains(unknownAll, "/home/agent is your disk") || strings.Contains(unknownAll, "no home volume") || strings.Contains(unknownAll, "in your home") {
		t.Errorf("with missing file facts, the agent is told whether it has a home volume:\n%s", unknownAll)
	}
	if !strings.Contains(unknownAll, "The places where you can leave a file for a person:") {
		t.Errorf("with missing file facts, the agent is not given neutral wording:\n%s", unknownAll)
	}

	if got := filesInstructions(Files{Home: flag(true)}, 512<<20, nil); !strings.Contains(got, "up to 512 MiB each") {
		t.Errorf("a tmpfs size is not shown in readable units:\n%s", got)
	}
}

func TestAPersonCanOpenWritableDirectoriesAndWorktreesButNotReadOnlyOrClones(t *testing.T) {
	readOnly := Workspace{Name: "readonly", Kind: "directory", Path: "/home/agent/workspace/readonly", Mode: "ro"}
	roOnly := filesInstructions(Files{Home: flag(true)}, 0, []Workspace{readOnly})
	if !strings.Contains(roOnly, "People cannot open any file you write: you have no workspace a person can open where you can write.") {
		t.Errorf("with only a :ro workspace, the agent is not told it has nowhere to leave a file:\n%s", roOnly)
	}
	if strings.Contains(roOnly, readOnly.Path) {
		t.Errorf("a :ro workspace is listed as a place to leave a file:\n%s", roOnly)
	}

	readWrite := Workspace{Name: "shared", Kind: "directory", Path: "/home/agent/workspace/shared", Mode: "rw"}
	withReadOnly := filesInstructions(Files{Home: flag(true), Hub: flag(true)}, 0, []Workspace{readWrite, readOnly})
	if !strings.Contains(withReadOnly, readWrite.Path) || strings.Contains(withReadOnly, readOnly.Path) {
		t.Errorf("a :ro workspace beside a writable one is listed, or the writable one is missing:\n%s", withReadOnly)
	}
	if strings.Contains(withReadOnly, "cannot open any other path of yours") {
		t.Errorf("the section claims a person cannot open a :ro workspace:\n%s", withReadOnly)
	}

	worktree := Workspace{Name: "repo", Kind: "git", Path: "/home/agent/workspace/repo/coder-1", Mode: "rw", Branch: "egzo/coder-1"}
	clone := Workspace{Name: "own", Kind: "git", Path: "/home/agent/workspace/own", Mode: "rw", Layout: LayoutClone, Origin: "https://example.com/own.git"}
	withWorktree := filesInstructions(Files{Home: flag(true)}, 0, []Workspace{worktree})
	if !strings.Contains(withWorktree, "- /home/agent/workspace/repo/coder-1 (your worktree of the git workspace \"repo\")") {
		t.Errorf("the agent's worktree is not a place a person can open:\n%s", withWorktree)
	}
	if strings.Contains(withWorktree, "your git clones") {
		t.Errorf("an agent without a clone is told about clones:\n%s", withWorktree)
	}
	withBoth := filesInstructions(Files{Home: flag(true)}, 0, []Workspace{worktree, clone})
	if !strings.Contains(withBoth, "or your git clones") {
		t.Errorf("an agent with a clone is not told people cannot open its clones:\n%s", withBoth)
	}
	if strings.Contains(withBoth, clone.Path) {
		t.Errorf("a clone is listed as a place a person can open:\n%s", withBoth)
	}
	cloneOnly := filesInstructions(Files{Home: flag(true)}, 0, []Workspace{clone})
	if !strings.Contains(cloneOnly, "People cannot open any file you write") || strings.Contains(cloneOnly, "worktree") {
		t.Errorf("an agent with only a clone is not told it has nowhere to leave a file:\n%s", cloneOnly)
	}

	none := filesInstructions(Files{Home: flag(true)}, 0, nil)
	if !strings.Contains(none, "People cannot open any file you write: you have no workspace a person can open where you can write.") {
		t.Errorf("an agent without workspaces is not told a person cannot open a file:\n%s", none)
	}
	for _, name := range []string{"notes", "scratch"} {
		if strings.Contains(none, name) {
			t.Errorf("an agent without workspaces is told about the workspace %q:\n%s", name, none)
		}
	}
	for _, wanted := range []string{"your message", "git remote"} {
		if !strings.Contains(none, wanted) {
			t.Errorf("an agent with nowhere to leave a file is not told %q:\n%s", wanted, none)
		}
	}
}

func TestACustomImageWithoutWorkspacesIsNotPromisedAHomeVolume(t *testing.T) {
	text := filesInstructions(Files{Home: flag(false)}, 1<<30, nil)
	if strings.Contains(text, "/home/agent") || strings.Contains(text, "in your home") {
		t.Errorf("a custom image with no home volume is told it has one:\n%s", text)
	}
	if !strings.Contains(text, "You have no home volume. Files outside /tmp and /var/tmp are in the container's layer and are gone when the container is replaced.") {
		t.Errorf("a custom image with no home volume is not told where its files are:\n%s", text)
	}
	if !strings.Contains(text, "up to 1 GiB each. They count toward your memory limit, if you have one, and are emptied on a restart.") {
		t.Errorf("a custom image with no home volume is not told its tmpfs size:\n%s", text)
	}
}

func TestAFilesSectionIsAddedToEveryAgentsInstructions(t *testing.T) {
	with := string(InstructionsFor(Options{
		Files: Files{Home: flag(true), Hub: flag(true)}, TmpfsBytes: 1 << 30,
		WorkspaceInfo: []Workspace{{Name: "notes", Kind: "directory", Path: "/home/agent/workspace/notes", Mode: "rw"}},
	}))
	if !strings.Contains(with, "\nYour files:\n") || !strings.Contains(with, "the hub's Files page") {
		t.Errorf("the instructions lack the Your files section:\n%s", with)
	}
	bare := string(InstructionsFor(Options{}))
	if !strings.Contains(bare, "\nYour files:\n") || !strings.Contains(bare, "People cannot open any file you write") {
		t.Errorf("an agent with no file facts is not told about its files:\n%s", bare)
	}
	for _, claimed := range []string{"/home/agent", "Files page", "machine that runs this project"} {
		if strings.Contains(bare, claimed) {
			t.Errorf("an agent with no file facts is told %q:\n%s", claimed, bare)
		}
	}
}

func TestParseFiles(t *testing.T) {
	none, err := ParseFiles("")
	if err != nil || none.Home != nil || none.Hub != nil {
		t.Errorf("empty value = %+v, %v", none, err)
	}
	files, err := ParseFiles(`{"home":true,"hub":true}`)
	if err != nil || files.Home == nil || !*files.Home || files.Hub == nil || !*files.Hub {
		t.Errorf("files = %+v, %v", files, err)
	}
	off, err := ParseFiles(`{"home":false,"hub":false}`)
	if err != nil || off.Home == nil || *off.Home || off.Hub == nil || *off.Hub {
		t.Errorf("explicit false = %+v, %v", off, err)
	}
	if _, err := ParseFiles("{"); err == nil {
		t.Error("a value that is not JSON was taken")
	}
}

func TestAnAgentIsToldThatPeopleOpenADirectoryOfTheHostDirectly(t *testing.T) {
	host := Workspace{Name: "todo", Kind: "directory", Path: "/home/agent/workspace/todo", Mode: "rw", Host: true}
	notes := Workspace{Name: "notes", Kind: "directory", Path: "/home/agent/workspace/notes", Mode: "rw"}
	text := filesInstructions(Files{Home: flag(true), Hub: flag(true)}, 0, []Workspace{host, notes})
	for _, needed := range []string{
		"- /home/agent/workspace/todo (the directory workspace \"todo\", a directory of the machine that runs this project: people there open it directly, as any of their files)\n",
		"- /home/agent/workspace/notes (the directory workspace \"notes\")\n",
	} {
		if !strings.Contains(text, needed) {
			t.Errorf("the agent is not told %q:\n%s", needed, text)
		}
	}
	host.Mode = "ro"
	if text := filesInstructions(Files{Home: flag(true), Hub: flag(true)}, 0, []Workspace{host}); strings.Contains(text, "todo") {
		t.Errorf("a read-only directory of the host is given as a place to leave a file:\n%s", text)
	}
}
