// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package engine talks to Docker or Podman through the Docker Engine API. The engine is the
// source of truth: egzo keeps no state of its own, only labels on what it creates.
package engine

import "github.com/egzo-ai/egzo/internal/version"

// Label keys follow the DNS convention under egzo.ai. They are the public contract with every
// tool that reads the engine, so they are versioned by SpecVersion.
const (
	LabelPrefix      = "ai.egzo."
	LabelProject     = LabelPrefix + "project"
	LabelService     = LabelPrefix + "service"
	LabelKind        = LabelPrefix + "kind"
	LabelConfigHash  = LabelPrefix + "config-hash"
	LabelSpecVersion = LabelPrefix + "spec-version"
	LabelProjectDir  = LabelPrefix + "project-dir"
	LabelCreatedBy   = LabelPrefix + "created-by"

	// Labels of an instance (an agent spawned from a template). LabelService holds the template's key.
	LabelInstance     = LabelPrefix + "instance"
	LabelActor        = LabelPrefix + "actor"
	LabelTemplateHash = LabelPrefix + "template-hash"
	// LabelInstanceID is the id spawn made for the instance, never reused: a name can come back, an id does not. It is on the
	// instance's container and network only; a volume can outlive the instance and be taken up by the next of the name.
	LabelInstanceID = LabelPrefix + "instance-id"

	// Labels of a workspace volume (LabelKind is "workspace"): the workspace's name, on the volumes of its base clone
	// and its worktrees too. A worktree volume also carries the instance labels above.
	LabelWorkspace = LabelPrefix + "workspace"

	// Labels of the lease that is a project's lock (LabelKind is "lock"): who holds it, until when (Unix seconds),
	// and the machine-readable identity that lets a command on the same boot and pid namespace tell its process is gone:
	// the kernel boot id, the pid-namespace inode, the pid, and the process start time (field 22 of /proc/<pid>/stat).
	LabelLockHolder  = LabelPrefix + "lock-holder"
	LabelLockExpires = LabelPrefix + "lock-expires"
	LabelLockBootID  = LabelPrefix + "lock-boot-id"
	LabelLockPIDNS   = LabelPrefix + "lock-pid-ns"
	LabelLockPID     = LabelPrefix + "lock-pid"
	LabelLockStart   = LabelPrefix + "lock-start"

	// Semantic labels that let a tool show an agent card without parsing a spec.
	LabelAgentHarness = LabelPrefix + "agent.harness"
	// LabelAgentAHP is "1" on the container of an agent spawned in AHP mode.
	LabelAgentAHP        = LabelPrefix + "agent.ahp"
	LabelAgentWorkspaces = LabelPrefix + "agent.workspaces"
	// LabelAgentGitName, LabelAgentGitEmail and LabelAgentGitCoAuthor are an agent's commit identity and whether its instructions may
	// add a Co-authored-by: trailer ("1" when yes). They are on the container only, fixed at spawn. On an agent with no
	// git workspace they are only what it gives the agents it spawns.
	LabelAgentGitName     = LabelPrefix + "agent.git.name"
	LabelAgentGitEmail    = LabelPrefix + "agent.git.email"
	LabelAgentGitCoAuthor = LabelPrefix + "agent.git.coauthor"
	// LabelPrincipal is on an instance's container: who it works for in the end, operator or user:<id>. An instance an agent spawned
	// has its parent's, copied down the tree; any other has its actor.
	LabelPrincipal = LabelPrefix + "principal"

	// LabelRelease is on an image egzo's build made (the egzo image, the harness images, and what is FROM them): the egzo release that
	// built it. An agent whose image another release built is pointed out, as a hint.
	LabelRelease = LabelPrefix + "release"

	// SpecVersion is the version of the label contract.
	SpecVersion = "1"
)

// Identity says which project and service a resource belongs to.
type Identity struct {
	Project    string
	Service    string
	Kind       string
	ProjectDir string
	ConfigHash string
	// Instance, Actor and TemplateHash are set on what belongs to an instance: its container, network
	// and home volume.
	Instance     string
	Actor        string
	TemplateHash string
	// InstanceID is set on the container and the network of an instance.
	InstanceID string
	// Workspace names the workspace a volume belongs to.
	Workspace string
	// CreatedBy is the egzo that made the resource ("egzo/<version>"), as IdentityOf reads it; Labels always writes this one.
	CreatedBy string
	// Extra holds additional ai.egzo.* labels, such as the agent's harness.
	Extra map[string]string
}

// Labels returns the labels every resource egzo creates carries.
func (i Identity) Labels() map[string]string {
	labels := map[string]string{
		LabelProject:     i.Project,
		LabelService:     i.Service,
		LabelKind:        i.Kind,
		LabelConfigHash:  i.ConfigHash,
		LabelSpecVersion: SpecVersion,
		LabelProjectDir:  i.ProjectDir,
		LabelCreatedBy:   "egzo/" + version.Version,
	}
	if i.Instance != "" {
		labels[LabelInstance] = i.Instance
		labels[LabelActor] = i.Actor
		labels[LabelTemplateHash] = i.TemplateHash
	}
	if i.InstanceID != "" {
		labels[LabelInstanceID] = i.InstanceID
	}
	if i.Workspace != "" {
		labels[LabelWorkspace] = i.Workspace
	}
	for key, value := range i.Extra {
		labels[key] = value
	}
	return labels
}
