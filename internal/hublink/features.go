// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The features of the protocol (docs/reference/hub-link.md, "Features"). Each side announces the ones it supports, and a feature is used
// only when both have it: one that a side lacks is off, with a reason, and nothing else is. A new verb, feed or state, or a field an older
// peer would ignore and so do the wrong thing, is a new feature; a feature whose meaning changes gets a new name (files.2), and both are
// announced for as long as both are kept. Version is only for what every feature stands on.
const (
	// FeatureAgents is the project feed and the verbs project, published, spec, logs, spawn, start, stop and remove.
	FeatureAgents = "agents"
	// FeatureTerminal is attach.
	FeatureTerminal = "terminal"
	// FeatureStatus is the status feed.
	FeatureStatus = "status"
	// FeatureNetwork is the audit feed: the proxy's audit trail.
	FeatureNetwork = "network"
	// FeatureEvents is the events verb and the events feed.
	FeatureEvents = "events"
	// FeaturePreviews is forward, and the preview address in the verdict.
	FeaturePreviews = "previews"
	// FeatureFiles is workspaces and files.
	FeatureFiles = "files"
	// FeatureMessages is send, resolve and undelivered.
	FeatureMessages = "messages"
	// FeaturePeople is people.
	FeaturePeople = "people"
	// FeatureTasks is a spawn's Task and Unattended: a link without it would spawn without the task. StarterName rides along with agents:
	// a link that ignores it only tells the agent less.
	FeatureTasks = "tasks"
	// FeatureAHP is ahp, a spawn's AHP, and Published.AHP.
	FeatureAHP = "ahp"
)

// Features is what this egzo supports, sorted: what a link says in its Hello and a hub in the verdict that approves a project.
var Features = []string{FeatureAgents, FeatureAHP, FeatureEvents, FeatureFiles, FeatureMessages, FeatureNetwork, FeaturePeople,
	FeaturePreviews, FeatureStatus, FeatureTasks, FeatureTerminal}

// A peer's list of features is untrusted: so many names of so many bytes are taken, and what is not a name is dropped.
const (
	maxFeatures    = 64
	maxFeatureName = 32
)

var featureName = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[0-9]+)?$`)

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

// Which side lacks a feature that is off.
const (
	SideHub  = "hub"
	SideLink = "link"
)

// FeatureOff is a feature one side has and the other lacks, and what to do about it.
type FeatureOff struct {
	Feature string
	Side    string // the side that lacks it: hub or link
	Reason  string
}

// Off is what is off between a hub with the features hub and a link with link: what one has and the other lacks, sorted by name. A
// newer version of a feature (files.2) that one side lacks is not off when both still have a version of it (files): that one is used,
// and nothing is missing.
func Off(hub, link []string) []FeatureOff {
	hub, link = CleanFeatures(hub), CleanFeatures(link)
	common := Common(hub, link)
	var off []FeatureOff
	for _, name := range hub {
		if !slices.Contains(link, name) && !covered(name, common) {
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

// covered says whether another version of a feature is in use: files.2 is covered by files, or by files.3.
func covered(name string, common []string) bool {
	base, _, _ := strings.Cut(name, ".")
	for _, other := range common {
		if o, _, _ := strings.Cut(other, "."); o == base {
			return true
		}
	}
	return false
}

// Lacks says that a side lacks a feature, and which to upgrade.
func Lacks(feature, side string) string {
	if side == SideHub {
		return fmt.Sprintf("the hub does not have %s: upgrade the hub", feature)
	}
	return fmt.Sprintf("the project's link does not have %s: upgrade the project (a newer egzo, then `egzo project up`)", feature)
}

// Unsupported is a verb of a feature that is not in use: one side lacks it, and the hub does not ask.
type Unsupported struct {
	Feature string
	Side    string // the side that lacks it
}

func (e *Unsupported) Error() string { return Lacks(e.Feature, e.Side) }

// VerbFeature is the feature a verb belongs to; "" for what is no verb of a feature.
func VerbFeature(verb string) string {
	switch verb {
	case VerbProject, VerbPublished, VerbSpec, VerbLogs, VerbSpawn, VerbStart, VerbStop, VerbRemove:
		return FeatureAgents
	case VerbAttach:
		return FeatureTerminal
	case VerbEvents:
		return FeatureEvents
	case VerbForward:
		return FeaturePreviews
	case VerbWorkspaces, VerbFiles:
		return FeatureFiles
	case VerbSend, VerbResolve, VerbUndelivered:
		return FeatureMessages
	case VerbPeople:
		return FeaturePeople
	case VerbAHP:
		return FeatureAHP
	}
	return ""
}

// SpawnNeeds is what a spawn needs beyond agents: tasks for a task or an unattended agent, ahp for AHP mode.
func SpawnNeeds(s SpawnRequest) []string {
	var needs []string
	if s.Task != "" || s.Unattended {
		needs = append(needs, FeatureTasks)
	}
	if s.AHP {
		needs = append(needs, FeatureAHP)
	}
	return needs
}

// HasFeature says whether a list of features has this one.
func HasFeature(features []string, feature string) bool { return slices.Contains(features, feature) }
