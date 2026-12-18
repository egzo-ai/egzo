// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"strings"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/names"
)

// A job is an agent asking a person to run one bundle of files once (#362, #364). Its states and limits are defined here, once,
// for control (jobs.json, the link API and the event data), the link and the hub.

// The states of a job.
const (
	JobPending   = "pending"   // waiting for a person
	JobApproving = "approving" // a person approved; the link is minting the credential, before the decision stands
	JobApproved  = "approved"  // a person approved it and the mint succeeded; the link runs it
	JobRunning   = "running"
	JobDone      = "done"
	JobDenied    = "denied"    // a person refused it, or the proxy refused the mint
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
	MaxJobReason      = 2 << 10  // a description, a denial reason, or a kill's or failed run's reason
	MaxJobOutputBytes = 8 << 10  // each stream kept for the hub, as for the agent's message
	MaxJobOutputTotal = 16 << 10 // both streams together, at most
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
	// Bundle is the request's files and their contents, carried by job.request (#463). Later events leave it empty.
	Bundle   map[string]string `json:"bundle,omitempty"`
	Secrets  []string          `json:"secrets,omitempty"`
	Services []string          `json:"services,omitempty"`
	State    string            `json:"state,omitempty"`
	// Description is the agent's description of what the job does and why, on every event (#463).
	Description string `json:"description,omitempty"`
	// DeniedReason is the approver's (or egzo's) reason when a request is denied (#463).
	DeniedReason string `json:"denied_reason,omitempty"`
	// Reason is the non-denial end or state reason: why a killed run stopped (timeout or killer), or why a done job did not run.
	Reason string `json:"reason,omitempty"`
	// KilledBy is who or what stopped a killed run: timeout, or user:<id> (#367).
	KilledBy string `json:"killed_by,omitempty"`
	// Exit and OutputHash are the end of a run: the command's exit code, and sha256 of the output it wrote (#366).
	Exit int `json:"exit,omitempty"`
	// Output is the clipped output the link kept for people in the hub: the first MaxJobOutputBytes of each stream in the order
	// the engine gave them, with Stdout and Stderr as the two streams separately. OutputClipped says a stream was cut past its
	// limit; when it is false the hub checks the output against OutputHash. A job's output can hold a secret it printed.
	Stdout        string `json:"stdout,omitempty"`
	Stderr        string `json:"stderr,omitempty"`
	Output        string `json:"output,omitempty"`
	OutputClipped bool   `json:"output_clipped,omitempty"`
	OutputHash    string `json:"output_hash,omitempty"`
}

// JobEventOf is the part of a job request its template's container decides (config.ResolvedContainer, as `up` published it with
// its image pinned): the image at its digest, the egress profile, the runtime, and the limits with their defaults resolved
// (Resources.Effective), so the approval covers what the container applies. Container gives it back: what the approved job's
// container is made from. A field of the core that neither carries would reach no job, and none can reach one unapproved: the job
// hash tests check every field of the core.
func JobEventOf(c config.ResolvedContainer) JobEvent {
	_, digest, _ := strings.Cut(c.Image, "@")
	e := JobEvent{Image: c.Image, Digest: digest, Reference: c.Image, Egress: c.Egress, Resources: c.Resources.Effective()}
	if c.Runtime != nil {
		e.Runtime = c.Runtime.Name
	}
	return e
}

// Container is the container an approved job runs, as its request carries it (see JobEventOf).
func (e JobEvent) Container() config.ResolvedContainer {
	c := config.ResolvedContainer{Image: e.Reference, Egress: e.Egress, Resources: e.Resources}
	if e.Runtime != "" {
		c.Runtime = &config.Runtime{Name: e.Runtime}
	}
	return c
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
	Output    string `json:"output,omitempty"`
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
