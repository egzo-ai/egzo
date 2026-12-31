// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"errors"
	"io"
	"sort"
	"time"

	"github.com/egzo-ai/egzo/internal/proxy"
)

// ErrNoProject is returned for a project the engine does not have (any more).
type ErrNoProject struct{ Name string }

func (e ErrNoProject) Error() string { return "no project " + e.Name }

// Project is what discovery learns about one project from its labels and its control sidecar.
type Project struct {
	Name string
	// Dir is where the project file was, as the labels say; informational.
	Dir string
	// Up says the control sidecar and the proxy are running, which is what spawning needs.
	Up        bool
	Services  []Service
	Agents    []Agent
	Templates []string
	CreatedBy string
	// AHP is the templates that have an AHP mode, as Published says: the hub fills it in from what the link pushed with the project.
	AHP map[string]AHPMode `json:",omitempty"`
	// Spec is the hash of the spec snapshot, as Published says: the hub fills it in from what the link pushed with the project.
	Spec string `json:",omitempty"`
	// Ignored is what carries the project's label with labels egzo never writes (engine.IdentityOf): not the project's, and not
	// shown as part of it. Each says what and why.
	Ignored []string `json:",omitempty"`
}

// Published is what a project's control sidecar holds of its templates: the names, and a hash of each, which an instance
// carries from when it was spawned. An instance whose template hash differs, or whose template is gone, is stale.
type Published struct {
	Templates map[string]string // name -> hash
	// AHP is the templates whose harness has an AHP mode, and what that mode keeps: a spawn may ask for it (Request.AHP) for these only.
	AHP map[string]AHPMode `json:",omitempty"`
	// Spec is the hash of the spec snapshot `egzo project up` stored with the templates: it changes with any change to the project, so
	// what is shown from the snapshot (what each template gives an agent) is read again. Empty from a link that does not say.
	Spec string `json:",omitempty"`
}

// AHPMode is what a template's AHP mode keeps of the agent.
type AHPMode struct {
	// Terminal says the agent's terminal is still there in AHP mode, so attach works as well as the chat.
	Terminal bool
}

// Names lists the templates, sorted.
func (p Published) Names() []string {
	names := make([]string, 0, len(p.Templates))
	for name := range p.Templates {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Service is a sidecar: control or proxy.
type Service struct {
	Name, State, Health string
	// ID is the container's id: a sidecar that was made again is another container.
	ID string
	// What the control sidecar says of itself (GET /v1/about), as the link asked it: its egzo release and the version of its core. Asked
	// says the link asked, and Told that it answered: one that does not is of a release from before it said so, and the hub then knows it
	// is older. Nothing is said of a sidecar that could not be asked.
	Asked   bool   `json:",omitempty"`
	Told    bool   `json:",omitempty"`
	Release string `json:",omitempty"`
	Core    int    `json:",omitempty"`
}

// Agent is one instance.
type Agent struct {
	Name     string // the instance, what every command takes
	ID       string // the instance's id: a name can come back, an id does not
	Template string
	State    string // running, exited, created...
	Health   string
	// Activity is what the agent reports: preparing, starting, idle, working, blocked; stopped when its container is not running. It
	// is empty in what an Engine returns for a running agent (the hub fills it from the status feed).
	Activity string
	Status   string
	Open     int
	Waiting  bool
	// BackgroundTasks is what an idle agent left running, which the hub fills from the status feed, as Activity.
	BackgroundTasks []BackgroundTask `json:",omitempty"`
	// Actor is the `actor` label: who spawned it, an address: agent:<instance id>, user:<id> or operator. The actor of an agent's
	// child is its parent's instance id.
	Actor string
	// Principal is who it works for in the end (the label ai.egzo.principal): its actor, or for an agent's child its parent's principal.
	Principal string `json:",omitempty"`
	// GitName, GitEmail and GitCoAuthor are the commit identity fixed at spawn for a template with a git workspace, and whether its
	// instructions may add a Co-authored-by: trailer (labels ai.egzo.agent.git.*).
	GitName     string `json:",omitempty"`
	GitEmail    string `json:",omitempty"`
	GitCoAuthor bool   `json:",omitempty"`
	Stale       bool
	Created     time.Time
	// TemplateHash is the hash of the template the instance was spawned from (a label), to compare with Published.
	TemplateHash string
	// AHP says the agent was spawned in AHP mode: the verb ahp reaches the chat of its main session.
	AHP bool `json:",omitempty"`
	// ImageRelease is the egzo release that built the agent's image, when the image says (the label ai.egzo.release): a hint that it is
	// not the project's.
	ImageRelease string `json:",omitempty"`
}

// Owner is who the agent belongs to, as permissions see it: its principal, or its actor when it says none.
func (a Agent) Owner() string {
	if a.Principal != "" {
		return a.Principal
	}
	return a.Actor
}

// Operation is what an agent asks of the agents of its project (#302), as the control sidecar hands it to the link on GET /v1/operations:
// spawn one (Agent is the name asked for, empty for the template's next; Subject and Task its task), or start, stop or rm one it spawned.
type Operation struct {
	ID   string `json:",omitempty"`
	Verb string `json:",omitempty"`
	// ParentID is the instance id of the agent that asked.
	ParentID string `json:",omitempty"`
	// AgentID is the target agent's instance id for start, stop and rm.
	AgentID string `json:",omitempty"`
	// Name is the new agent's name for spawn: a typed name, not a stored reference; empty lets the project choose.
	Name     string `json:",omitempty"`
	Template string `json:",omitempty"`
	Subject  string `json:",omitempty"`
	Task     string `json:",omitempty"`
}

// Running reports whether the agent's container is running.
func (a Agent) Running() bool { return a.State == "running" }

// AuditEvent is one event of a proxy's audit trail: a step of one connection and what the proxy decided (see
// docs/sandboxing.md, "See what happened").
type AuditEvent = proxy.Event

// AuditBacklog is how many lines of a proxy's log FollowAudit reads first when it has no time to start from.
const AuditBacklog = 2000

// StatusLine is one status line of the control sidecar's log: what every agent of the project was doing at Time.
type StatusLine struct {
	Time   time.Time
	Reason string // start, change or heartbeat
	// Interval is how often the sidecar writes a heartbeat; a reader that has heard nothing for a few of them has lost it.
	Interval time.Duration
	Agents   []AgentStatus
}

// AgentStatus is what the control sidecar knows of one agent.
type AgentStatus struct {
	ID       string // the instance id: the reference everything keys on
	Name     string // the instance's name, for display only
	Status   string
	Activity string // preparing, starting, idle, working or blocked
	Open     int
	Waiting  bool
	Updated  time.Time
	Exposed  []Exposure
	// BackgroundTasks is what an idle agent left running, where its harness reports it. Only shown: a side that does not know it ignores it.
	BackgroundTasks []BackgroundTask `json:",omitempty"`
}

// What a declared port speaks. A hub serves `http` as a preview; `tcp` and `udp` are local only.
const (
	ProtocolHTTP = "http"
	ProtocolTCP  = "tcp"
	ProtocolUDP  = "udp"
)

// Where an exposed port is open. A hub serves only the ones open for `hub`: a port open for `local` is on the machine of the project.
const (
	WhereHub   = "hub"
	WhereLocal = "local"
)

// MaxExposures is how many ports one agent declares, and so how many it can have open: they go out in every status line.
const MaxExposures = 32

// Exposure is a port an agent has open. The protocol says what is behind it, and Where for whom.
type Exposure struct {
	Port     int
	Name     string
	Protocol string
	Where    string
	ID       string // made by the control sidecar for a port open for the hub, the same each time this instance exposes this port
	Address  string // where the port is reached: the hub makes its own for a port open for the hub, and shows this one for a port open for `local`
}

// Event is one entry of the control sidecar's event stream, as the web UI shows it and as the events feed carries it. A message
// (Type "message") says who it went from (Actor) and to, its kind and what it is about; in the events feed it also has its Subject,
// Text and Choices, whoever sent it: the hub keeps every message of the project as its record of who asked what.
type Event struct {
	Seq       int
	Time      time.Time
	Type      string
	AgentID   string
	AgentName string `json:",omitempty"` // the agent's name when the event happened, for display only
	Actor     string // an address: agent:<instance id>, user:<id>, operator, egzo
	Text      string
	// A message's, and the message an event is about (fetched, resolved).
	ID      string   `json:",omitempty"`
	To      string   `json:",omitempty"`
	Kind    string   `json:",omitempty"` // request, question, resolution, update
	Subject string   `json:",omitempty"`
	Re      string   `json:",omitempty"`
	Outcome string   `json:",omitempty"`
	Choices []string `json:",omitempty"`
	// Job is what a job.* event says of the request (#362, #364): what a person approves or refuses. It carries names and the
	// hash, never the bundle's contents or a secret value.
	Job *JobEvent `json:",omitempty"`
}

// The kinds of a workspace.
const (
	WorkspaceDirectory = "directory"
	WorkspaceGit       = "git"
)

// The states of a worktree's instance.
const (
	WorktreeRunning = "running"
	WorktreeStopped = "stopped"
	WorktreeRemoved = "removed" // the instance is gone, and its worktree was kept
)

// Workspace is a workspace volume of a project, as the verb workspaces lists it. A directory's files open; a git workspace's base clone has
// none checked out, and its worktrees open.
type Workspace struct {
	Name      string
	Kind      string // directory or git
	Worktrees []Worktree
	// Remote and Branch are where a git workspace clones from, as the project was last brought up: an https URL with no credential, query
	// or fragment, and the branch, "" for the remote's default. Both are "" when the link cannot tell.
	Remote string `json:",omitempty"`
	Branch string `json:",omitempty"`
}

// Resources is what an agent may use, and while it runs what it uses, as the verb resources says it.
type Resources struct {
	AgentID   string
	AgentName string `json:",omitempty"`
	// Runtime is the engine and the OCI runtime the container runs under, docker/runc or docker/kata: the container's, or the engine's
	// default when it names none. Podman's Docker API says "oci" for every container: there it is the runtime the agent's template names
	// in the spec snapshot (the default when none), and the engine alone when the snapshot cannot be read.
	Runtime string
	Memory  int64   `json:",omitempty"` // the memory limit, in bytes: 0 is none
	CPUs    float64 `json:",omitempty"` // the CPU limit, in CPUs: 0 is none
	Usage   *Usage  `json:",omitempty"` // what it uses now: nil when it does not run, or the engine did not say in time
}

// Usage is what a running agent uses, from one reading of the engine's stats, counted as `docker stats` counts it. Under a microVM runtime
// (Kata) it is the container's inside the guest, not the VM's on the host.
type Usage struct {
	Memory int64    // bytes in use, less the page cache the kernel can take back (inactive files)
	CPUs   *float64 `json:",omitempty"` // CPUs in use, between the reading and the one before it: nil when the engine sent no earlier one (Podman)
}

// Worktree is the worktree of one instance in a git workspace, or in clone mode its clone.
type Worktree struct {
	InstanceID string
	Name       string `json:",omitempty"` // the instance's name, for display only
	State      string // running, stopped or removed
	Actor      string // who spawned the instance, from the volume's labels
	// Clone says it is the instance's own clone, in a workspace in clone mode: it belongs to its agent, and egzo does not read it.
	Clone bool `json:",omitempty"`
}

// Size is a terminal's size.
type Size struct{ Cols, Rows uint }

// Terminal is the client side of an attach: what the user types, where the output goes, and the size.
type Terminal struct {
	In     io.Reader
	Out    io.Writer
	Size   Size
	Resize <-chan Size
}

// ErrStreamEnded is returned when a stream ended without being asked to: the container stopped, or the connection dropped.
var ErrStreamEnded = errors.New("the stream ended")

// Services is what a project gives its agents to reach services with: each service of its egress profiles, the credential it uses and the
// state of its sign-in, and by template the services of its profile and the one its harness uses for the model. It holds names and states,
// never a secret's value. The services verb answers it.
type Services struct {
	// Services is sorted by name. A name that two profiles define differently is there once per definition, each with its profiles.
	Services []ServiceInfo
	// Templates is, by template, its profile's services and its model credential.
	Templates map[string]TemplateServices
	// SignInError says why the proxy could not tell the state of the sign-ins: no SignIn is set then.
	SignInError string `json:",omitempty"`
}

// The kinds of credential a service uses.
const (
	CredentialOAuth       = "oauth"       // a sign-in the proxy keeps: agents hold stand-ins
	CredentialPlaceholder = "placeholder" // a vault secret the proxy swaps for the stand-in an agent sends
	CredentialNone        = "none"        // no credential: an allow entry
)

// ServiceInfo is one service of the project's egress profiles.
type ServiceInfo struct {
	Name  string
	Hosts []string
	Paths []string `json:",omitempty"`
	// Kind is one of the Credential* kinds.
	Kind string
	// Secret is the vault secret's reference, <vault>/<name>: its name, never its value.
	Secret string `json:",omitempty"`
	// Placeholder is the variable that holds each agent's stand-in, which the proxy swaps.
	Placeholder string `json:",omitempty"`
	// Profiles are the egress profiles that have it, sorted.
	Profiles []string
	// SignIn is an OAuth service's sign-in, as the proxy keeps it: one per service and project, shared by every agent that uses it.
	SignIn *SignInStatus `json:",omitempty"`
}

// SignInStatus is a sign-in's state: none, live (until Expires, which the proxy renews) or ended (Ended says why).
type SignInStatus = proxy.SignInStatus

// TemplateServices is what a template reaches services with.
type TemplateServices struct {
	Profile  string
	Services []string // the services of its profile, sorted
	// Model is the service its harness uses for the model (stack.ModelServices): the sign-in it signs in to, or the service that holds
	// its key. None for a harness egzo knows nothing of, or a profile that has no such service.
	Model []string `json:",omitempty"`
}

// The kinds of what an agent leaves.
const (
	DataHome     = "home"
	DataDisk     = "disk"
	DataWorktree = "worktree"
	DataBranch   = "branch"
)

// RemovedAgent is an agent that is gone and left data: what the project still holds under a name no agent has.
type RemovedAgent struct {
	Name string
	// Template and Actor are the gone agent's, when its data says them: a branch or a disk image alone does not.
	Template string `json:",omitempty"`
	Actor    string `json:",omitempty"`
	Items    []AgentData
}

// AgentData is one thing an agent left.
type AgentData struct {
	Kind      string // DataHome and the others
	Workspace string `json:",omitempty"` // the git workspace of a worktree or a branch
	Name      string // the volume of a home or a worktree, the branch, or the file of a disk image
	// Bytes is what a disk image takes on the host.
	Bytes *int64 `json:",omitempty"`
	// Unpushed counts the commits of a branch that are on no branch of the remote; Committed is when its last one was made.
	Unpushed  *int       `json:",omitempty"`
	Committed *time.Time `json:",omitempty"`
}
