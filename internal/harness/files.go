// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package harness

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/docker/go-units"
)

// FilesEnv is the variable that tells an agent whether it has a home volume and whether the project names a hub.
const FilesEnv = "EGZO_FILES_INFO"

// Files is what the agent is told about its own file system: whether /home/agent is a volume that lasts, and whether the
// project names a hub whose Files page a person can open. A custom image without workspaces has no egzo home volume; a
// workspace in clone mode is never a place a person can open.
type Files struct {
	Home bool `json:"home"`
	Hub  bool `json:"hub"`
}

// ParseFiles reads the value of EGZO_FILES_INFO. An empty one has neither a home volume nor a hub.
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
	if files.Home {
		lines = append(lines, "- /home/agent is your disk. It survives a restart of this sandbox and is deleted with you.")
	} else {
		lines = append(lines, "- You have no home volume. Files outside /tmp and /var/tmp are in the container's layer and are gone when the container is replaced.")
	}
	memory := "- /tmp and /var/tmp are memory"
	if tmpfsBytes > 0 {
		memory += ", up to " + humanBytes(tmpfsBytes) + " each"
	}
	memory += ", counted toward your memory limit and emptied on a restart."
	if files.Home {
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
		places = append(places, fmt.Sprintf("- %s (the directory workspace %q)", workspace.Path, workspace.Name))
	}
	if len(places) == 0 {
		lines = append(lines, "People cannot open any file you write: you have no workspace a person can open where you can write. "+
			"Put what they need in your message, or push it to a git remote if you have been given a way to. If a file is the only way, say so to the person: "+
			"a workspace is added in the project's configuration, not by you.")
	} else {
		if files.Hub {
			lines = append(lines, "People can open files in the hub's Files page only in these places:")
		} else {
			lines = append(lines, "A person at the machine that runs this project can open files only in these places, with the engine's tools:")
		}
		lines = append(lines, places...)
		lines = append(lines, "")
		cannot := "They cannot open any other path of yours"
		if clones {
			cannot += ", your git clones and /tmp included."
		} else {
			cannot += ", /tmp included."
		}
		lines = append(lines, cannot+" To give a person a file, put it in one of the places above and name the workspace and the path inside it, "+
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
