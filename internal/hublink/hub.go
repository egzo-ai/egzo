// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hublink

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// Peer is a link, seen from the hub, once it has proved its key. It is the hub's way to everything on the project: its verbs are
// what the hub's Engine seam calls.
type Peer struct {
	Hello Hello
	// Code is the link code the link presented, verified as signed by its key. It is a secret, and says nothing until the hub looks it up.
	Code string
	// Protocol is the version of the handshake this connection spoke: the hub's and the link's, which are the same.
	Protocol int
	// features is what this connection uses: the features both the hub and the link have (Common). A verb of another fails at once
	// with *Unsupported, and nothing is asked of the link. off is what one side has and the other lacks, and why.
	features []string
	off      []FeatureOff
	session  *yamux.Session
	control  *Lines

	mu sync.Mutex // one writer on the control stream
}

// Refusal ends a handshake that one side refused: the hub, a link of a protocol it does not support (HubRefuses), or the link, a hub
// it does not support (Proof.Refused). Proved says the link proved its key, after the refusal: Hello is then whose it is, and the hub can
// tell its operator which project it is. Reason is what the refusing side said; a link's is untrusted.
type Refusal struct {
	Hello  Hello
	Reason string
	ByLink bool
	Proved bool
}

func (r *Refusal) Error() string {
	if r.ByLink {
		return "the link refused this hub: " + r.Reason
	}
	return r.Reason
}

// Greeter is the hub's side of the handshake, and what the hub says of itself in it.
type Greeter struct {
	Hub string // the address links name for this hub
	// Protocol is the version the hub says it speaks, and Supports the versions it takes: zero and nil are Version and Supported, and a
	// Protocol alone takes only itself. Only a test, or the specs' fake hub, sets them, to play a hub of another version.
	Protocol int
	Supports func(int) bool
	// Features is what the hub supports: nil is Features. Only a test, or the specs' fake hub, sets it.
	Features []string
}

// Handshake takes the control stream of a session and checks the link's key. Hub is the address links name for this hub. A link
// of another protocol version is told which side to upgrade, and the error says so too. The deadline of ctx is how long it gets: reads on
// a stream know no context.
func Handshake(ctx context.Context, session *yamux.Session, hub string) (*Peer, error) {
	return Greeter{Hub: hub}.Handshake(ctx, session)
}

// Handshake takes the control stream of a session and checks the link's key. A link of a protocol the hub does not support, or with no
// version of core in common with it, is told why and which side to upgrade, and challenged all the same: the error is a *Refusal, which says whose key it is when the link proves it. A
// link that refuses the hub says so in its proof, and the error is a *Refusal too.
func (g Greeter) Handshake(ctx context.Context, session *yamux.Session) (*Peer, error) {
	protocol, supports := g.Protocol, g.Supports
	switch {
	case protocol == 0 && supports == nil:
		protocol, supports = Version, Supported
	case protocol == 0:
		protocol = Version
	case supports == nil:
		supports = func(p int) bool { return p == protocol }
	}
	stream, err := session.AcceptStreamWithContext(ctx)
	if err != nil {
		return nil, err
	}
	deadline, limited := ctx.Deadline()
	if !limited {
		deadline = time.Now().Add(30 * time.Second)
	}
	_ = stream.SetDeadline(deadline) // fails only once closed, which the next read or write reports
	control := NewLines(stream)
	control.limit = maxHello
	var hello Hello
	if err := control.Read(&hello); err != nil {
		return nil, err
	}
	features := g.Features
	if features == nil {
		features = Features
	}
	refused := ""
	switch {
	case !supports(hello.Protocol):
		refused = HubRefuses(protocol, hello.Protocol)
	case FeatureVersion(Common(features, hello.Features), FeatureCore) == 0:
		refused = NoCore(features, CleanFeatures(hello.Features))
	}
	if len(hello.Key) != ed25519.PublicKeySize {
		if refused != "" {
			_ = control.Write(Greeting{Protocol: protocol, Refused: refused})
			return nil, &Refusal{Hello: hello, Reason: refused}
		}
		return nil, errors.New("the link's key is not an Ed25519 public key")
	}
	nonce := make([]byte, 32)
	rand.Read(nonce)
	if err := control.Write(Greeting{Protocol: protocol, Nonce: nonce, Refused: refused}); err != nil {
		return nil, err
	}
	var proof Proof
	readErr := control.Read(&proof)
	proved := readErr == nil && ed25519.Verify(hello.Key, Signed(g.Hub, nonce, hello.Key, proof.Code), proof.Signature)
	switch {
	case refused != "": // a link of an older egzo hangs up at the refusal, and proves nothing
		return nil, &Refusal{Hello: hello, Reason: refused, Proved: proved}
	case readErr != nil:
		return nil, readErr
	case !proved:
		return nil, errors.New("the link's signature does not verify")
	case proof.Refused != "":
		return nil, &Refusal{Hello: hello, Reason: proof.Refused, ByLink: true, Proved: true}
	}
	_ = stream.SetDeadline(time.Time{}) // fails only once closed, which the next read or write reports
	control.limit = maxControl
	return &Peer{Hello: hello, Code: proof.Code, Protocol: hello.Protocol, features: Common(features, hello.Features),
		off: Off(features, hello.Features, CleanFeatures(hello.Off)), session: session, control: control}, nil
}

// Features is what this connection uses: the features both the hub and the link have. The hub decides by these, and by nothing else.
func (p *Peer) Features() []string { return p.features }

// FeaturesOff is what one side has and the other lacks, with the side to upgrade.
func (p *Peer) FeaturesOff() []FeatureOff { return p.off }

// Send tells the link where its registration stands.
func (p *Peer) Send(verdict Verdict) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.control.Write(verdict)
}

// Close ends the connection.
func (p *Peer) Close() error { return p.session.Close() }

// finishGrace is how long a link gets to hang up once it heard its last verdict.
var finishGrace = 2 * time.Second

// Finish ends a connection after its last verdict. The link hangs up when it hears one. Closing first would reset a connection with what the
// link pushed still on its way, and the verdict can go with it, so what it sends goes on being read until then. One that does not hang up
// is closed all the same.
func (p *Peer) Finish() error { return p.FinishWithin(finishGrace) }

// FinishWithin is Finish, giving the link at most grace to hang up.
func (p *Peer) FinishWithin(grace time.Duration) error {
	select {
	case <-p.session.CloseChan():
	case <-time.After(grace):
	}
	return p.session.Close()
}

// Closed is closed when the connection has ended, for whatever reason: what a verb or a terminal failed of can be told from what it
// was refused.
func (p *Peer) Closed() <-chan struct{} { return p.session.CloseChan() }

// Handlers is what a hub does with what a link pushes. They are called from the feed's own goroutine; what a link says is
// untrusted: names, status lines and audit events are data.
type Handlers struct {
	// Since says where the audit feed begins.
	Since func() time.Time
	// After says where the events feed begins: the sequence number of the last event the hub has, or -1 when it never read the feed,
	// for only the events to come. An error ends the feed, which the link opens again: answering a guess could skip events.
	After   func() (int, error)
	Project func(ProjectUpdate)
	Status  func(StatusLine)
	Audit   func(AuditEvent)
	Events  func(Event)
	// Unlink is the link asking to be forgotten; the verdict it returns goes back to the link, and is the last thing on the connection.
	Unlink func() Verdict
	// Pace is called with the bytes read from a feed, before they are looked at, and holds the feed back for as long as it should wait:
	// what is not read stays on the link's side, by yamux's flow control. nil paces nothing.
	Pace func(bytes int)
}

// maxFeeds is how many streams a link may hold open towards the hub: one per feed, and as many again for feeds that are being opened
// again. What a link does is untrusted, and each stream is a goroutine of the hub.
const maxFeeds = 8

// Run takes what the link sends until the connection ends.
func (p *Peer) Run(ctx context.Context, h Handlers) error {
	go p.readControl(h)
	slots := make(chan struct{}, maxFeeds)
	for {
		stream, err := p.session.AcceptStreamWithContext(ctx)
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = stream.Close() // best effort: a failed close changes nothing
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer func() { _ = stream.Close() }() // done with it: a failed close changes nothing
			if err := p.feed(stream, h); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, yamux.ErrStreamClosed) && !errors.Is(err, yamux.ErrSessionShutdown) {
				_ = stream.Close()
			}
		}()
	}
}

// controlPause is how long the hub waits between two messages of the control stream. A link has one thing to say on it, once.
var controlPause = 100 * time.Millisecond

// readControl reads the control stream, for as long as the connection is worth keeping: the stream ending, a line over its limit, and
// the answer to an Unlink all end the connection. The answer goes first: closing inside h.Unlink would lose it.
func (p *Peer) readControl(h Handlers) {
	defer func() { _ = p.Close() }() // done with it: a failed close changes nothing
	for {
		var message Unlink
		if err := p.control.Read(&message); err != nil {
			return
		}
		if message.Unlink && h.Unlink != nil {
			_ = p.Send(h.Unlink())
			_ = p.Finish()
			return
		}
		time.Sleep(controlPause)
	}
}

// paced reads a stream and holds its reader back: it counts bytes as they arrive, before anything decodes them.
type paced struct {
	net.Conn
	pace func(int)
}

func (r paced) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	if n > 0 {
		r.pace(n)
	}
	return n, err
}

func (p *Peer) feed(stream net.Conn, h Handlers) error {
	if h.Pace != nil {
		stream = paced{Conn: stream, pace: h.Pace}
	}
	lines := NewLines(stream)
	var open FeedOpen
	if err := lines.Read(&open); err != nil {
		return err
	}
	start := FeedStart{}
	if open.Feed == FeedAudit && h.Since != nil {
		start.Since = h.Since()
	}
	if open.Feed == FeedEvents {
		start.After = -1
		if h.After != nil {
			after, err := h.After()
			if err != nil {
				return err
			}
			start.After = after
		}
	}
	if err := lines.Write(start); err != nil {
		return err
	}
	switch open.Feed {
	case FeedProject:
		return follow(lines, h.Project)
	case FeedStatus:
		return follow(lines, h.Status)
	case FeedAudit:
		return follow(lines, h.Audit)
	case FeedEvents:
		return follow(lines, h.Events)
	}
	return fmt.Errorf("no feed %q", open.Feed)
}

func follow[T any](lines *Lines, on func(T)) error {
	for {
		var item T
		if err := lines.Read(&item); err != nil {
			return err
		}
		if on != nil {
			on(item)
		}
	}
}

// Needs is what a request needs: its verb's feature, and a spawn's own (SpawnNeeds).
func Needs(request Request) []string {
	var needs []string
	if feature := VerbFeature(request.Verb); feature != "" {
		needs = append(needs, feature)
	}
	if request.Verb == VerbSpawn {
		needs = append(needs, SpawnNeeds(SpawnRequest{Task: request.Task, Unattended: request.Unattended, AHP: request.AHP,
			GitName: request.GitName, GitEmail: request.GitEmail, GitCoAuthor: request.GitCoAuthor, Reuse: request.Reuse})...)
	}
	if request.Verb == VerbRemove && request.KeepData {
		needs = append(needs, FeatureAgentData) // a link without it would delete the data
	}
	return needs
}

// unsupported says why a request is not asked: a feature it needs is not in use. Which side lacks it is what Off says; a feature neither
// side has is the hub's to have.
func (p *Peer) unsupported(request Request) error {
	for _, feature := range Needs(request) {
		if HasFeature(p.features, feature) {
			continue
		}
		side := SideHub
		for _, off := range p.off {
			if off.Feature == feature {
				side = off.Side
			}
		}
		return &Unsupported{Feature: feature, Side: side}
	}
	return nil
}

// call opens a stream for one verb and reads the replies up to the one that is done. The stream stays open: attach goes on on it.
func (p *Peer) call(ctx context.Context, request Request, progress func(string), result any) (*yamux.Stream, *Lines, func(), error) {
	if err := p.unsupported(request); err != nil {
		return nil, nil, nil, err
	}
	return p.exchange(ctx, request, progress, result)
}

// exchange is call, whatever the features in use.
func (p *Peer) exchange(ctx context.Context, request Request, progress func(string), result any) (*yamux.Stream, *Lines, func(), error) {
	stream, err := p.openStream(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	finished := make(chan struct{})
	var once sync.Once
	end := func() {
		once.Do(func() { close(finished) })
		_ = stream.Close() // best effort: a failed close changes nothing
	}
	// Reads and writes on a stream know no context: a past deadline ends them.
	go func() {
		select {
		case <-ctx.Done():
			_ = stream.SetDeadline(time.Now()) // fails only once closed, which the next read or write reports
		case <-finished:
		}
	}()
	lines := NewLines(stream)
	if err := lines.Write(request); err != nil {
		end()
		return nil, nil, nil, err
	}
	for {
		var reply Reply
		if err := lines.Read(&reply); err != nil {
			end()
			if ctx.Err() != nil {
				return nil, nil, nil, ctx.Err()
			}
			return nil, nil, nil, err
		}
		if reply.Progress != "" && progress != nil {
			progress(reply.Progress)
		}
		if !reply.Done {
			continue
		}
		if reply.Gone {
			end()
			return nil, nil, nil, ErrNoProject{Name: p.Hello.Project}
		}
		if reply.Error != "" {
			end()
			return nil, nil, nil, errors.New(reply.Error)
		}
		if result != nil {
			if err := json.Unmarshal(reply.Result, result); err != nil {
				end()
				return nil, nil, nil, err
			}
		}
		return stream, lines, end, nil
	}
}

func (p *Peer) ask(ctx context.Context, request Request, progress func(string), result any) error {
	_, _, end, err := p.call(ctx, request, progress, result)
	if err == nil {
		end()
	}
	return err
}

// Ask sends a verb by its name, without a result, whatever the features in use. It is the hook of tests and of the specs' fake hub
// (specs/fixtures/fakehub), to see a link refuse what is not one of its verbs or what it does not offer; the hub never calls it.
func (p *Peer) Ask(ctx context.Context, verb string) error {
	_, _, end, err := p.exchange(ctx, Request{Verb: verb}, nil, nil)
	if err == nil {
		end()
	}
	return err
}

// Project reads the project.
func (p *Peer) Project(ctx context.Context) (Project, error) {
	var project Project
	return project, p.ask(ctx, Request{Verb: VerbProject}, nil, &project)
}

// Published reads the project's templates.
func (p *Peer) Published(ctx context.Context) (Published, error) {
	var published Published
	return published, p.ask(ctx, Request{Verb: VerbPublished}, nil, &published)
}

// Spawn makes an instance of a template and returns its name.
func (p *Peer) Spawn(ctx context.Context, s SpawnRequest, progress func(string)) (string, error) {
	var agent string
	return agent, p.ask(ctx, Request{Verb: VerbSpawn, Template: s.Template, Name: s.Name, Actor: s.Actor, StarterName: s.StarterName, Task: s.Task,
		Unattended: s.Unattended, AHP: s.AHP, GitName: s.GitName, GitEmail: s.GitEmail, GitCoAuthor: s.GitCoAuthor, Reuse: s.Reuse}, progress, &agent)
}

// People tells the project what the hub knows now of the users who started its agents, all of them.
func (p *Peer) People(ctx context.Context, people map[string]Person) error {
	return p.ask(ctx, Request{Verb: VerbPeople, People: people}, nil, nil)
}

// SendMessage sends what one of the hub's users said to an agent. actor is user:<id>; key is the platform's id of the message, and the
// same key is the same message.
func (p *Peer) SendMessage(ctx context.Context, agent, actor, subject, text, key string, interrupt bool) (Sent, error) {
	var sent Sent
	return sent, p.ask(ctx, Request{Verb: VerbSend, AgentID: agent, Actor: actor, Subject: subject, Text: text, Key: key, Interrupt: interrupt}, nil, &sent)
}

// Resolve answers a question, or closes a request, addressed to one of the hub's users. outcome "" is done. key, the platform's id of the
// answer, makes it idempotent.
func (p *Peer) Resolve(ctx context.Context, message, actor, text, outcome, key string) (Resolved, error) {
	var resolved Resolved
	return resolved, p.ask(ctx, Request{Verb: VerbResolve, Message: message, Actor: actor, Text: text, Outcome: outcome, Key: key}, nil, &resolved)
}

// Undelivered tells the agent that its message to one of the hub's users did not reach them, and why.
func (p *Peer) Undelivered(ctx context.Context, message, reason string) error {
	return p.ask(ctx, Request{Verb: VerbUndelivered, Message: message, Text: reason}, nil, nil)
}

// Archive marks a message an agent sent one of the hub's users as archived, without sending a resolution or notifying the agent.
func (p *Peer) Archive(ctx context.Context, message, actor string) error {
	return p.ask(ctx, Request{Verb: VerbArchive, Message: message, Actor: actor}, nil, nil)
}

// Start starts an instance.
func (p *Peer) Start(ctx context.Context, agent string) error {
	return p.ask(ctx, Request{Verb: VerbStart, AgentID: agent}, nil, nil)
}

// Stop stops an instance.
func (p *Peer) Stop(ctx context.Context, agent string) error {
	return p.ask(ctx, Request{Verb: VerbStop, AgentID: agent}, nil, nil)
}

// Remove removes an instance and all it has; with keepData, not its data.
func (p *Peer) Remove(ctx context.Context, agent string, keepData bool, progress func(string)) error {
	return p.ask(ctx, Request{Verb: VerbRemove, AgentID: agent, KeepData: keepData}, progress, nil)
}

// Removed lists the agents that are gone and left data.
func (p *Peer) Removed(ctx context.Context) ([]RemovedAgent, error) {
	var removed []RemovedAgent
	return removed, p.ask(ctx, Request{Verb: VerbRemoved}, nil, &removed)
}

// Prune deletes what the agent that had this name left.
func (p *Peer) Prune(ctx context.Context, name string, progress func(string)) error {
	return p.ask(ctx, Request{Verb: VerbPrune, Name: name}, progress, nil)
}

// Events returns the latest events of the project's control sidecar, oldest first.
func (p *Peer) Events(ctx context.Context, agent string, limit int) ([]Event, error) {
	var events []Event
	return events, p.ask(ctx, Request{Verb: VerbEvents, AgentID: agent, Limit: limit}, nil, &events)
}

// Logs returns the end of a container's log.
func (p *Peer) Logs(ctx context.Context, container string, tail int) (string, error) {
	var logs string
	return logs, p.ask(ctx, Request{Verb: VerbLogs, Container: container, Tail: tail}, nil, &logs)
}

// Spec returns the project's published templates, without any secret value.
func (p *Peer) Spec(ctx context.Context) ([]byte, error) {
	var spec []byte
	return spec, p.ask(ctx, Request{Verb: VerbSpec}, nil, &spec)
}

// Services lists the project's services, the credential each uses and whether its sign-in is live, without any secret value.
func (p *Peer) Services(ctx context.Context) (Services, error) {
	var services Services
	return services, p.ask(ctx, Request{Verb: VerbServices}, nil, &services)
}

// Resources says, for each of the project's agents, its runtime, its limits and, while it runs, what it uses.
func (p *Peer) Resources(ctx context.Context) ([]Resources, error) {
	var list []Resources
	return list, p.ask(ctx, Request{Verb: VerbResources}, nil, &list)
}

// DialPort connects to a port an agent exposed. As with a net.Dialer, ctx covers the dial and nothing after it: the connection lasts until it
// is closed or the link goes.
func (p *Peer) DialPort(ctx context.Context, agent string, port int) (net.Conn, error) {
	return p.dial(ctx, Request{Verb: VerbForward, AgentID: agent, Port: port})
}

// Workspaces lists the project's workspace volumes.
func (p *Peer) Workspaces(ctx context.Context) ([]Workspace, error) {
	var list []Workspace
	err := p.ask(ctx, Request{Verb: VerbWorkspaces}, nil, &list)
	return list, err
}

// DialFiles connects to the file server of a workspace: a directory, or with instance the worktree of that instance. It speaks HTTP, GET
// only. ctx covers the dial, as for DialPort.
func (p *Peer) DialFiles(ctx context.Context, workspace, instance string) (net.Conn, error) {
	return p.dial(ctx, Request{Verb: VerbFiles, Workspace: workspace, InstanceID: instance})
}

// DialAHP connects to the chat of an agent spawned in AHP mode: lines of JSON both ways (see VerbAHP). readOnly keeps the client from acting
// in the chat. ctx covers the dial, as for DialPort.
func (p *Peer) DialAHP(ctx context.Context, agent string, readOnly bool) (net.Conn, error) {
	return p.dial(ctx, Request{Verb: VerbAHP, AgentID: agent, ReadOnly: readOnly})
}

// dial asks a verb that becomes a byte stream once its Done comes without an error.
func (p *Peer) dial(ctx context.Context, request Request) (net.Conn, error) {
	if err := p.unsupported(request); err != nil {
		return nil, err
	}
	stream, err := p.openStream(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.SetDeadline(time.Now()) }) // reads and writes on a stream know no context
	lines := NewLines(stream)
	failed := func(err error) (net.Conn, error) {
		stop()
		_ = stream.Close() // best effort: a failed close changes nothing
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if err := lines.Write(request); err != nil {
		return failed(err)
	}
	for {
		var reply Reply
		if err := lines.Read(&reply); err != nil {
			return failed(err)
		}
		if !reply.Done {
			continue
		}
		if reply.Gone {
			return failed(ErrNoProject{Name: p.Hello.Project})
		}
		if reply.Error != "" {
			return failed(errors.New(reply.Error))
		}
		if !stop() {
			return failed(context.Canceled)
		}
		return &portConn{Stream: stream, reader: lines.Rest()}, nil
	}
}

// openStream opens a stream within ctx. OpenStream knows no context, and waits while the far side leaves too many streams unanswered: past
// ctx it goes on waiting on its own, until the session ends, and closes what it gets.
func (p *Peer) openStream(ctx context.Context) (*yamux.Stream, error) {
	type opened struct {
		stream *yamux.Stream
		err    error
	}
	done := make(chan opened, 1)
	go func() {
		stream, err := p.session.OpenStream()
		done <- opened{stream, err}
	}()
	select {
	case o := <-done:
		return o.stream, o.err
	case <-ctx.Done():
		go func() {
			if o := <-done; o.err == nil {
				_ = o.stream.Close() // best effort: a failed close changes nothing
			}
		}()
		return nil, ctx.Err()
	}
}

// portConn is the stream of a forward: what was read past the reply comes first.
type portConn struct {
	*yamux.Stream
	reader io.Reader
}

func (c *portConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

// CloseWrite ends what this side sends, and leaves the way back open: a stream's Close is a half close.
func (c *portConn) CloseWrite() error { return c.Stream.Close() }

// Close ends both ways here. The far side hears the end of its input, and goes by what the exposure's protocol says about that.
func (c *portConn) Close() error {
	err := c.Stream.Close()
	_ = c.Stream.SetDeadline(time.Now()) // fails only once closed, which the next read or write reports
	return err
}

// Attach connects a terminal to an agent's session until it ends or ctx is cancelled.
func (p *Peer) Attach(ctx context.Context, agent string, term Terminal) error {
	stream, lines, end, err := p.call(ctx, Request{Verb: VerbAttach, AgentID: agent, Size: term.Size}, nil, nil)
	if err != nil {
		return err
	}
	defer end()
	var mu sync.Mutex // input and resizes share the stream
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		buffer := make([]byte, maxFrame)
		for {
			n, err := term.In.Read(buffer)
			if n > 0 {
				mu.Lock()
				werr := WriteInput(stream, buffer[:n])
				mu.Unlock()
				if werr != nil {
					return
				}
			}
			if err != nil {
				_ = stream.Close() // the end of input is the end of the stream's writing side
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case size, ok := <-term.Resize:
				if !ok {
					return
				}
				mu.Lock()
				err := WriteResize(stream, size)
				mu.Unlock()
				if err != nil {
					return
				}
			case <-stop:
				return
			}
		}
	}()
	_, err = io.Copy(term.Out, lines.Rest())
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// ApproveJob is one of the hub's users approving a job request: the job's id, the hash of the request they saw, and their actor
// (user:<id>). The link checks the hash with the project before minting the job's credential.
func (p *Peer) ApproveJob(ctx context.Context, job, request, actor string) error {
	return p.ask(ctx, Request{Verb: VerbApproveJob, Job: job, Request: request, Actor: actor}, nil, nil)
}

// DenyJob is one of the hub's users denying a job request, with an optional reason that goes back to the agent.
func (p *Peer) DenyJob(ctx context.Context, job, request, actor, reason string) error {
	return p.ask(ctx, Request{Verb: VerbDenyJob, Job: job, Request: request, Actor: actor, DeniedReason: reason}, nil, nil)
}

// KillJob is one of the hub's users stopping a running job: the job's id, the hash of the request they approved, and their actor.
// The link checks with the project that it is running, kills its container, and the agent is told.
func (p *Peer) KillJob(ctx context.Context, job, request, actor string) error {
	return p.ask(ctx, Request{Verb: VerbKillJob, Job: job, Request: request, Actor: actor}, nil, nil)
}
