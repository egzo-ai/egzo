// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/docker/go-units"
)

// FilesEnv is the variable that tells an agent whether it has a home volume and whether the hub's Files page can open its files.
const FilesEnv = "EGZO_FILES_INFO"

// Files is what the agent is told about its own file system: whether /home/agent is a volume that lasts, and whether the
// hub's Files page can open files (the project names a hub and has not turned the files feature off). A nil field means
// its value is unknown, as when a newer harness image starts in an older agent container: it is left out instead of
// claimed. A custom image without workspaces has no egzo home volume; a workspace in clone mode is never a place a person
// can open.
type Files struct {
	Home *bool `json:"home,omitempty"`
	Hub  *bool `json:"hub,omitempty"`
}

// ParseFiles reads the value of EGZO_FILES_INFO. An empty one leaves both facts unknown.
func ParseFiles(value string) (Files, error) {
	if value == "" {
		return Files{}, nil
	}
	var files Files
	if err := json.Unmarshal([]byte(value), &files); err != nil {
		return Files{}, fmt.Errorf("%s is not readable: %w", FilesEnv, err)
	}
	return files, nil
}

// filesInstructions is the section for every agent: what lasts, what is memory, and the real places a person can open a
// file. It is generated from the agent's own configuration and names no workspace the agent does not have.
func filesInstructions(files Files, tmpfsBytes int64, workspaces []Workspace) string {
	lines := []string{"Your files:"}
	if files.Home != nil {
		if *files.Home {
			lines = append(lines, "- /home/agent is your disk. It survives a restart of this sandbox and is deleted with you.")
		} else {
			lines = append(lines, "- You have no home volume. Files outside /tmp and /var/tmp are in the container's layer and are gone when the container is replaced.")
		}
	}
	memory := "- /tmp and /var/tmp are memory"
	if tmpfsBytes > 0 {
		memory += ", up to " + humanBytes(tmpfsBytes) + " each."
	} else {
		memory += "."
	}
	memory += " They count toward your memory limit, if you have one, and are emptied on a restart."
	if files.Home != nil && *files.Home {
		memory += " Put large builds and anything you need later in your home."
	}
	lines = append(lines, memory, "")

	var places []string
	clones := false
	for _, workspace := range workspaces {
		if workspace.Kind == "git" {
			if workspace.Layout == LayoutClone {
				clones = true
				continue
			}
			places = append(places, fmt.Sprintf("- %s (your worktree of the git workspace %q)", workspace.Path, workspace.Name))
			continue
		}
		if workspace.Mode == "ro" {
			continue
		}
		if workspace.Host {
			places = append(places, fmt.Sprintf("- %s (the directory workspace %q, a directory of the machine that runs this project: people there open it directly, as any of their files)",
				workspace.Path, workspace.Name))
			continue
		}
		places = append(places, fmt.Sprintf("- %s (the directory workspace %q)", workspace.Path, workspace.Name))
	}
	if len(places) == 0 {
		lines = append(lines, "People cannot open any file you write: you have no workspace a person can open where you can write. "+
			"Put what they need in your message, or push it to a git remote if you have been given a way to. If a file is the only way, say so to the person: "+
			"a workspace is added in the project's configuration, not by you.")
	} else {
		switch {
		case files.Hub != nil && *files.Hub:
			lines = append(lines, "The places where you can leave a file for a person (they open them in the hub's Files page):")
		case files.Hub != nil && !*files.Hub:
			lines = append(lines, "The places where you can leave a file for a person (they open them on the machine that runs this project, with the engine's tools):")
		default:
			lines = append(lines, "The places where you can leave a file for a person:")
		}
		lines = append(lines, places...)
		lines = append(lines, "")
		other := "Outside these places, people cannot open your home or /tmp"
		if clones {
			other += ", or your git clones"
		}
		lines = append(lines, other+". To give a person a file, put it in one of the places above and name the workspace and the path inside it, "+
			"even if your harness suggests another place. Your workspaces are fixed by the project's configuration: "+
			"a directory you make next to them is not a workspace, and nobody else sees it.")
	}
	return strings.Join(lines, "\n") + "\n\n"
}

// humanBytes formats a size in the binary units the agent's formats use, with a space before the unit.
func humanBytes(n int64) string {
	size := units.BytesSize(float64(n))
	cut := 0
	for cut < len(size) && ((size[cut] >= '0' && size[cut] <= '9') || size[cut] == '.') {
		cut++
	}
	if cut == 0 || cut == len(size) {
		return size
	}
	return size[:cut] + " " + size[cut:]
}
