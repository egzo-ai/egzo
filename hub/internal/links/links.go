// Package links is the seam between the hub and the projects that linked to it. The hub's own logic (registrations, the operators'
// access, RBAC, a project going offline) is written against Engine and Conn and tested with a fake; a real link is core's hublink.Peer.
package links

import (
	"context"
	"net"

	"github.com/egzo-ai/egzo/internal/hublink"
)

// Engine is what the hub asks of one linked project. It is the project's own verbs, and nothing else: the hub holds no way to run a
// container, mount a path or exec a command of its choosing.
type Engine interface {
	// Project reads the project from its containers. It runs no command in the control sidecar. ErrNoProject when it is gone.
	Project(ctx context.Context) (Project, error)
	// Published reads the templates the project's control sidecar holds, which a command in the sidecar answers.
	Published(ctx context.Context) (Published, error)
	// Spawn makes an instance of a template; Actor is the `actor` label it gets ("user:<id>"), who the agent is told started it, with
	// their name, the task it starts on, and whether it is unattended (hublink.SpawnRequest). It calls progress with each step it takes
	// ("create container ..."), as `egzo spawn` prints them.
	Spawn(ctx context.Context, s SpawnRequest, progress func(step string)) (agent string, err error)
	// People tells the project what the hub knows now of the users who started its agents, all of them: their names.
	People(ctx context.Context, people map[string]Person) error
	Start(ctx context.Context, agent string) error
	Stop(ctx context.Context, agent string) error
	// Remove removes an instance and all it has, with keepData not its data, calling progress with each step, as `egzo agent rm` prints them.
	Remove(ctx context.Context, agent string, keepData bool, progress func(step string)) error
	// Removed lists the agents that are gone and left data, by name.
	Removed(ctx context.Context) ([]RemovedAgent, error)
	// Prune deletes what the agent that had this name left. A name an agent has now is refused.
	Prune(ctx context.Context, name string, progress func(step string)) error
	// Attach connects a terminal to an agent's session until it ends or ctx is cancelled.
	Attach(ctx context.Context, agent string, term Terminal) error
	// DialPort connects to a port an agent exposed. ctx covers the dial and nothing after it, as with a net.Dialer: the connection lasts until
	// it is closed or the link goes.
	DialPort(ctx context.Context, agent string, port int) (net.Conn, error)
	// Logs returns the end of an agent's, or a sidecar's, container log.
	Logs(ctx context.Context, container string, tail int) (string, error)
	// Spec returns the project's published templates as indented JSON, without any secret value.
	Spec(ctx context.Context) ([]byte, error)
	// Services lists the project's services, the credential each uses and the state of each sign-in, and by template the services of its
	// profile and its model credential: names and states, never a secret's value.
	Services(ctx context.Context) (Services, error)
	// Workspaces lists the project's workspace volumes: directories, and git workspaces with the worktrees of their instances.
	Workspaces(ctx context.Context) ([]Workspace, error)
	// Resources says, for each of the project's agents, its runtime, its memory and CPU limits, and while it runs what it uses.
	Resources(ctx context.Context) ([]Resources, error)
	// DialFiles connects to the read-only file server of a directory workspace, or of the worktree of instance in a git workspace. It
	// speaks HTTP, GET only. ctx covers the dial, as with DialPort.
	DialFiles(ctx context.Context, workspace, instance string) (net.Conn, error)
	// DialAHP connects to the chat of an agent spawned in AHP mode: a line of JSON per message both ways, AHP's JSON-RPC (hublink.VerbAHP).
	// The link lets through only the chat of the agent's main session, and with readOnly nothing that acts in it. ctx covers the dial, as
	// with DialPort.
	DialAHP(ctx context.Context, agent string, readOnly bool) (net.Conn, error)
	// SendMessage is what one of the hub's users said to an agent: actor is "user:<id>", and key the chat platform's id for the message,
	// which makes it idempotent.
	SendMessage(ctx context.Context, agent, actor, subject, text, key string, interrupt bool) (Sent, error)
	// Resolve answers a question, or closes a request, addressed to one of the hub's users. outcome "" is done. key, the chat platform's
	// id for the answer, makes it idempotent as for SendMessage. Resolved.Already says the user had answered before: nothing changed.
	Resolve(ctx context.Context, message, actor, text, outcome, key string) (Resolved, error)
	// Undelivered tells the agent that its message to one of the hub's users did not reach them, and why, in words for the agent.
	Undelivered(ctx context.Context, message, reason string) error
	// Archive marks a message an agent sent one of the hub's users as archived, without sending a resolution or notifying the agent.
	Archive(ctx context.Context, message, actor string) error
	// ApproveJob is one of the hub's users approving a job request: the job's id, the hash of the request they saw, and their actor.
	ApproveJob(ctx context.Context, job, request, actor string) error
	// DenyJob is one of the hub's users denying a job request, with an optional reason that reaches the agent.
	DenyJob(ctx context.Context, job, request, actor, reason string) error
	// KillJob is one of the hub's users stopping a running job: the job's id, the hash they approved, and their actor.
	KillJob(ctx context.Context, job, request, actor string) error
}

// Conn is a link that has proved its key: the project's verbs, and the connection they travel on.
type Conn interface {
	Engine
	// Send tells the link where its registration stands.
	Send(Verdict) error
	// Run takes what the link pushes until the connection ends.
	Run(ctx context.Context, handlers Handlers) error
	// Closed is closed when the connection has ended.
	Closed() <-chan struct{}
	Close() error
	// Finish ends the connection after its last verdict: it lets the link hang up, and closes it if it does not.
	Finish() error
	// Features is what the connection uses: the features both the hub and the link have. A verb of another fails with
	// *hublink.Unsupported and asks the link nothing.
	Features() []string
	// FeaturesOff is what one side has and the other lacks, with the side to upgrade.
	FeaturesOff() []hublink.FeatureOff
}

// What a link says: the same types, in core.
type (
	ErrNoProject     = hublink.ErrNoProject
	Project          = hublink.Project
	ProjectUpdate    = hublink.ProjectUpdate
	Published        = hublink.Published
	AHPMode          = hublink.AHPMode
	Service          = hublink.Service
	Agent            = hublink.Agent
	AuditEvent       = hublink.AuditEvent
	StatusLine       = hublink.StatusLine
	AgentStatus      = hublink.AgentStatus
	Exposure         = hublink.Exposure
	BackgroundTask   = hublink.BackgroundTask
	Event            = hublink.Event
	Workspace        = hublink.Workspace
	Worktree         = hublink.Worktree
	Resources        = hublink.Resources
	Usage            = hublink.Usage
	RemovedAgent     = hublink.RemovedAgent
	AgentData        = hublink.AgentData
	Size             = hublink.Size
	Terminal         = hublink.Terminal
	Hello            = hublink.Hello
	Verdict          = hublink.Verdict
	Handlers         = hublink.Handlers
	Sent             = hublink.Sent
	Resolved         = hublink.Resolved
	SpawnRequest     = hublink.SpawnRequest
	Person           = hublink.Person
	Services         = hublink.Services
	ServiceInfo      = hublink.ServiceInfo
	SignInStatus     = hublink.SignInStatus
	TemplateServices = hublink.TemplateServices
)

// AuditBacklog is how many lines of a proxy's log a link reads first when the hub has no time to start from.
const AuditBacklog = hublink.AuditBacklog

var _ Conn = (*hublink.Peer)(nil)
