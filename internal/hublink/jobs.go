// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/names"
)

// A job is an agent asking a person to run one bundle of files once (#362, #364). Its states and limits are defined here, once,
// for control (jobs.json, the link API and the event data), the link and the hub.

// The states of a job.
const (
	JobPending   = "pending"   // waiting for the image's digest and then for a person
	JobApproving = "approving" // a person approved; the link is minting the credential, before the decision stands
	JobApproved  = "approved"  // a person approved it and the mint succeeded; the link runs it
	JobRunning   = "running"
	JobDone      = "done"
	JobDenied    = "denied"    // a person refused it, or the image could not be resolved or the proxy refused the mint
	JobCancelled = "cancelled" // the agent withdrew it
	JobKilled    = "killed"    // a person or the timeout stopped it
)

// JobFinished reports whether a job will never run again: its bundle is no longer needed.
func JobFinished(state string) bool {
	switch state {
	case JobDenied, JobCancelled, JobDone, JobKilled:
		return true
	}
	return false
}

// JobPastApproving reports whether an approval stood and its record moved on: nothing may revoke its credential on a retry.
func JobPastApproving(state string) bool {
	switch state {
	case JobApproved, JobRunning, JobDone, JobKilled:
		return true
	}
	return false
}

// Limits of a request. They keep a bundle small enough for one review, and keep a request from becoming a script smuggled through
// a command line. The agent port's 64 KB body is the hard limit: a bundle that escapes that far is refused where it is read.
const (
	MaxJobFiles       = 16
	MaxJobFileBytes   = 16 << 10 // one file
	MaxJobBundleBytes = 32 << 10 // all files together
	MaxJobPath        = names.MaxBundlePath
	MaxJobCommandArgs = 32
	MaxJobArgBytes    = 4 << 10
	MaxJobAllowList   = 32
	MaxJobReason      = 1024
)

// JobEvent is a job request as a job.* event carries it to the hub (#367): the names and the hash a person decides on, never the
// bundle's contents or a secret value.
type JobEvent struct {
	Template  string           `json:"template,omitempty"`
	Image     string           `json:"image,omitempty"`
	Digest    string           `json:"digest,omitempty"`
	Reference string           `json:"reference,omitempty"`
	Request   string           `json:"request,omitempty"`
	Egress    string           `json:"egress,omitempty"`
	Timeout   string           `json:"timeout,omitempty"`
	Resources config.Resources `json:"resources,omitempty"`
	Runtime   string           `json:"runtime,omitempty"`
	Command   []string         `json:"command,omitempty"`
	Files     []string         `json:"files,omitempty"`
	Secrets   []string         `json:"secrets,omitempty"`
	Services  []string         `json:"services,omitempty"`
	State     string           `json:"state,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	// KilledBy is who or what stopped a killed run: timeout, or user:<id> (#367).
	KilledBy string `json:"killed_by,omitempty"`
	// Exit and OutputHash are the end of a run: the command's exit code, and sha256 of the output it wrote (#366).
	Exit       int    `json:"exit,omitempty"`
	OutputHash string `json:"output_hash,omitempty"`
}

// JobRun is an approved job as control hands it to the link (#366): what the approval covers, and the bundle it read before the
// job ended. Files is the bundle's contents; JobEvent.Files holds its paths, as in every job event.
type JobRun struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	JobEvent
	Files map[string]string `json:"files"`
}

// JobEnd is how the link reports a job's end to control: done or killed, the command's exit code, and what it wrote. The output
// is truncated to what a message carries; Hash covers all of it, and the event keeps the hash, never the output.
type JobEnd struct {
	State     string `json:"state"` // done or killed
	Exit      int    `json:"exit"`
	Stdout    string `json:"stdout,omitempty"`
	Stderr    string `json:"stderr,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Error is why the job did not run at all, when it could not (the image, the container, the proxy).
	Error  string `json:"error,omitempty"`
	Reason string `json:"reason,omitempty"` // the timeout, or who killed it
	// KilledBy is timeout or user:<id>.
	KilledBy string `json:"killed_by,omitempty"`
}

// JobMint is what control answers the approve verb with, and what the link sends the proxy's POST /jobs at approval (#422):
// never a secret value, only names.
type JobMint struct {
	Job      string   `json:"job"`
	Template string   `json:"template"`
	Request  string   `json:"request"`
	Secrets  []string `json:"secrets,omitempty"`
	Services []string `json:"services,omitempty"`
	// Committed is true when a same-actor retry reached a job already approved or past approving: the decision stands, and
	// the link has nothing to mint or commit.
	Committed bool `json:"committed,omitempty"`
}

// ApprovingJob is one record whose approval is in flight: what the link needs to re-drive its mint and commit on startup.
type ApprovingJob struct {
	Job     string `json:"job"`
	Request string `json:"request"`
	Actor   string `json:"actor"`
}

// JobState is one record's state and actor, as a link checks whether its approval already stood before revoking a credential.
type JobState struct {
	State string `json:"state"`
	Actor string `json:"actor,omitempty"`
}

// JobImage is one line of control's stream of jobs to prepare: the request and the image whose digest the link resolves.
type JobImage struct {
	Job   string `json:"job"`
	Image string `json:"image"`
}

// JobBundle is the files of a pending job request, as the hub reads them for its approval view (#367). Request is the hash the
// files are covered by: the same hash the person approves or denies.
type JobBundle struct {
	ID      string            `json:"id,omitempty"`
	Request string            `json:"request,omitempty"`
	Files   map[string]string `json:"files"`
}
