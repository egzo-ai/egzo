// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The features of the protocol (docs/reference/hub-link.md, "Features"). Each side announces the ones it supports, and a feature is used
// only when both have it: one that a side lacks is off, with a reason, and nothing else is. core is the one every connection needs. A
// breaking change to a feature is a new version of that feature only (messages_v2), an extension someone may want off is a feature of its
// own (files-write), and a field that is harmless when ignored needs none.
const (
	// FeatureCore is what every connection needs: the project feed and the verbs project, published, spec, logs, spawn (with its task,
	// whether it is unattended and its starter's name), start, stop and remove; the status feed; the audit feed; the events verb and feed.
	// A hub and a link with no version of core in common refuse each other.
	FeatureCore = "core"
	// FeatureMessages is send, resolve and undelivered, and people.
	FeatureMessages = "messages"
	// FeatureMessagesArchive is archive: a hub user archiving an agent's message to them without sending a resolution; the agent still
	// lists it, marked archived. It is an extension of messages, so a link without it keeps messages.
	FeatureMessagesArchive = "messages-archive"
	// FeatureFiles is workspaces and files.
	FeatureFiles = "files"
	// FeatureTerminal is attach.
	FeatureTerminal = "terminal"
	// FeaturePreviews is forward, and the preview address in the verdict.
	FeaturePreviews = "previews"
	// FeatureAHPPreview is ahp, a spawn's AHP, and Published.AHP. It is experimental, with no promise between releases; AHP's own version
	// is agreed inside AHP's initialize, and is not in this name.
	FeatureAHPPreview = "ahp-preview"
	// FeatureResources is resources: each agent's runtime, its memory and CPU limits, and what it uses.
	FeatureResources = "resources"
	// FeatureJobs is jobs: approve_job, deny_job and kill_job, the hub's decisions on the job requests agents make (#362, #364,
	// #366, #367). A pending request reaches the hub as job.* events on the events feed, which is core: job.request carries the
	// description and bundle, and job.done/killed carry the clipped output (#463).
	FeatureJobs = "jobs"
	// FeatureGitIdentity is a spawn's GitName, GitEmail and GitCoAuthor: the commit identity a hub user gives an agent whose template
	// has a git workspace.
	FeatureGitIdentity = "git-identity"
)

// Features is what this egzo supports, sorted: what a link says in its Hello (less what the project turned off) and a hub in the verdict
// that approves a project.
var Features = []string{FeatureAHPPreview, FeatureCore, FeatureFiles, FeatureGitIdentity, FeatureJobs, FeatureMessages, FeatureMessagesArchive, FeaturePreviews, FeatureResources, FeatureTerminal}

// A peer's list of features is untrusted: so many names of so many bytes are taken, and what is not a name is dropped.
const (
	maxFeatures    = 64
	maxFeatureName = 32
)

// A feature's name is lower case, with an optional _vN for the Nth version of the feature (messages_v2); the plain name is version 1.
var featureName = regexp.MustCompile(`^[a-z][a-z0-9-]*(_v[0-9]{1,4})?$`)

// CleanFeatures is a peer's list of features as it is kept: names only, at most maxFeatures of them, sorted, each once.
func CleanFeatures(said []string) []string {
	var kept []string
	for _, name := range said {
		if len(name) <= maxFeatureName && featureName.MatchString(name) && !slices.Contains(kept, name) {
			kept = append(kept, name)
			if len(kept) == maxFeatures {
				break
			}
		}
	}
	slices.Sort(kept)
	return kept
}

// splitFeature is a feature's name without its version, and its version: messages_v2 is messages, 2; messages is messages, 1.
func splitFeature(name string) (string, int) {
	if i := strings.LastIndex(name, "_v"); i > 0 {
		if n, err := strconv.Atoi(name[i+2:]); err == nil && n > 0 {
			return name[:i], n
		}
	}
	return name, 1
}

// Common is the features both sides have: the ones in use.
func Common(ours, theirs []string) []string {
	var common []string
	for _, name := range CleanFeatures(theirs) {
		if slices.Contains(ours, name) {
			common = append(common, name)
		}
	}
	return common
}

// FeatureVersion is the newest version of a feature in a list: 0 when it has none. A connection speaks the newest version both have.
func FeatureVersion(features []string, feature string) int {
	newest := 0
	for _, name := range features {
		if base, version := splitFeature(name); base == feature && version > newest {
			newest = version
		}
	}
	return newest
}

// HasFeature says whether a list has some version of a feature (a plain name), or that very version (a name with _vN).
func HasFeature(features []string, feature string) bool {
	if base, version := splitFeature(feature); version > 1 || base != feature {
		return slices.Contains(features, feature)
	}
	return FeatureVersion(features, feature) > 0
}

// Who a feature that is off is off for: the side that lacks it, or the project that turned it off.
const (
	SideHub     = "hub"
	SideLink    = "link"
	SideProject = "project"
)

// FeatureOff is a feature one side has and the other lacks, and what to do about it.
type FeatureOff struct {
	Feature string
	Side    string // the side that lacks it: hub or link; project when the project turned it off
	Reason  string
}

// Off is what is off between a hub with the features hub and a link with link, which the project turned off the ones in turnedOff: what
// one has and the other lacks, sorted by name. A version of a feature that one side lacks is not off while both have another version of
// it (core_v2 is covered by the core both have).
func Off(hub, link, turnedOff []string) []FeatureOff {
	hub, link = CleanFeatures(hub), CleanFeatures(link)
	common := Common(hub, link)
	var off []FeatureOff
	for _, name := range hub {
		if slices.Contains(link, name) || covered(name, common) {
			continue
		}
		if TurnedOff(turnedOff, name) {
			off = append(off, FeatureOff{Feature: name, Side: SideProject, Reason: Lacks(name, SideProject)})
		} else {
			off = append(off, FeatureOff{Feature: name, Side: SideLink, Reason: Lacks(name, SideLink)})
		}
	}
	for _, name := range link {
		if !slices.Contains(hub, name) && !covered(name, common) {
			off = append(off, FeatureOff{Feature: name, Side: SideHub, Reason: Lacks(name, SideHub)})
		}
	}
	slices.SortFunc(off, func(a, b FeatureOff) int { return strings.Compare(a.Feature, b.Feature) })
	return off
}

// TurnedOff says whether a project that turned off these features turned off this one: by its name, whatever the version (turning off
// messages turns off messages_v2). messages-archive is an extension of messages, so turning off messages turns it off too.
func TurnedOff(turnedOff []string, feature string) bool {
	base, _ := splitFeature(feature)
	if slices.ContainsFunc(turnedOff, func(off string) bool { b, _ := splitFeature(off); return b == base }) {
		return true
	}
	return base == FeatureMessagesArchive && TurnedOff(turnedOff, FeatureMessages)
}

// covered says whether another version of a feature is in use.
func covered(name string, common []string) bool {
	base, _ := splitFeature(name)
	return FeatureVersion(common, base) > 0
}

// Lacks says that a side lacks a feature, and which to upgrade; or that the project turned it off, which is nothing to upgrade.
func Lacks(feature, side string) string {
	switch side {
	case SideHub:
		return fmt.Sprintf("the hub does not have %s: upgrade the hub", feature)
	case SideProject:
		return fmt.Sprintf("%s is turned off by this project (features.off in its egzo.yaml)", feature)
	}
	return fmt.Sprintf("the project's link does not have %s: upgrade the project (a newer egzo, then `egzo project up`)", feature)
}

// NoCore is why a hub and a link that have no version of core in common do not talk, and which side to upgrade: the one whose newest core
// is the older.
func NoCore(hub, link []string) string {
	ours, theirs := FeatureVersion(hub, FeatureCore), FeatureVersion(link, FeatureCore)
	side := "the hub"
	if theirs < ours {
		side = "the project (a newer egzo, then `egzo project up`)"
	}
	return fmt.Sprintf("the hub has %s and the link %s, and they have no core in common: upgrade %s", coreNames(hub), coreNames(link), side)
}

func coreNames(features []string) string {
	var names []string
	for _, name := range features {
		if base, _ := splitFeature(name); base == FeatureCore {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "no core"
	}
	return strings.Join(names, " and ")
}

// Unsupported is a verb of a feature that is not in use: one side lacks it, or the project turned it off, and the hub does not ask.
type Unsupported struct {
	Feature string
	Side    string // the side that lacks it, or project
}

func (e *Unsupported) Error() string { return Lacks(e.Feature, e.Side) }

// VerbFeature is the feature a verb belongs to; "" for what is no verb of a feature.
func VerbFeature(verb string) string {
	switch verb {
	case VerbProject, VerbPublished, VerbSpec, VerbLogs, VerbSpawn, VerbStart, VerbStop, VerbRemove, VerbEvents, VerbServices:
		return FeatureCore
	case VerbAttach:
		return FeatureTerminal
	case VerbForward:
		return FeaturePreviews
	case VerbWorkspaces, VerbFiles:
		return FeatureFiles
	case VerbSend, VerbResolve, VerbUndelivered, VerbPeople:
		return FeatureMessages
	case VerbArchive:
		return FeatureMessagesArchive
	case VerbAHP:
		return FeatureAHPPreview
	case VerbResources:
		return FeatureResources
	case VerbApproveJob, VerbDenyJob, VerbKillJob:
		return FeatureJobs
	}
	return ""
}

// SpawnNeeds is what a spawn needs beyond core: ahp-preview for AHP mode, git-identity for a commit identity.
func SpawnNeeds(s SpawnRequest) []string {
	var needs []string
	if s.AHP {
		needs = append(needs, FeatureAHPPreview)
	}
	if s.GitName != "" || s.GitEmail != "" {
		needs = append(needs, FeatureGitIdentity)
	}
	return needs
}
