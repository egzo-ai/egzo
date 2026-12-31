// Package fake is an in-memory links.Conn: one linked project, the seam of the hub's tests and of the browser tests' server. What a real
// link pushes on its feeds it pushes too, and before the call that changed the project returns, so a test needs no waiting.
package fake

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

// ErrDropped is what a verb fails with on a connection that has ended.
var ErrDropped = errors.New("session shutdown")

// Engine is a fake linked project, and its connection to the hub. Its fields are guarded by mu; use the methods to change it from a test.
type Engine struct {
	mu         sync.Mutex
	key        ed25519.PublicKey
	host       string
	project    links.Project
	published  *links.Published
	calls      []string
	attached   map[string]int
	gate       chan struct{} // while not nil, a spawn, start, stop or removal waits for it to close: Hold, Release
	failNext   error         // the next spawn, start, stop or removal fails with it: FailNext
	projectN   int
	feedEvery  time.Duration
	feedSilent bool                          // it follows nothing: a control sidecar that logs no status
	signIns    map[string]links.SignInStatus // the proxy's sign-ins, by service: Services says them
	audit      []links.AuditEvent
	auditSince []time.Time // the since of every connection that was served
	exposed    map[string][]links.Exposure
	servers    map[string]*server // what listens in an agent, by "agent:port"
	workspaces []links.Workspace
	resources  []links.Resources
	removed    []links.RemovedAgent                          // what agents that are gone left: SetRemoved, Remove with keepData
	files      map[string]*server                            // the file server of a workspace, by "workspace/instance"
	jobs       map[string]*fakeJob                           // job requests seeded by a test or the e2e server, by job id
	ahps       map[string]func(conn net.Conn, readOnly bool) // the AHP server of an agent: ServeAHP
	keys       map[string]string                             // the messages sent, and the answers, by actor and key
	answers    map[string][2]string                          // message -> who answered it and their answer's id
	lose       int                                           // how many sends and answers to come are made and their reply lost: LoseReplies
	archiveErr map[string]error                              // what Archive fails with for a message id: FailArchive
	spawns     []links.SpawnRequest                          // every spawn asked, in order: Spawns
	people     []map[string]links.Person                     // what the hub said of the project's starters, each time: PeopleSaid
	seq        int                                           // the last event's sequence number
	afters     []int                                         // the after of every events feed that was opened

	// the connection
	current  *Connection
	handlers *links.Handlers
	serving  bool
	sent     int // how far the audit trail was pushed
	pushed   bool
	verdicts []links.Verdict
	release  string   // what the link says it runs; "" is "dev"
	features []string // what the link says it supports; nil is this egzo's
	off      []string // what the project turned off
}

// New returns a project of that name, on a machine called host, that publishes the templates, with a key of its own.
func New(name, host string, templates ...string) *Engine {
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(err)
	}
	e := &Engine{key: public, host: host, attached: map[string]int{}, feedEvery: 30 * time.Second, exposed: map[string][]links.Exposure{}, servers: map[string]*server{}, files: map[string]*server{}, jobs: map[string]*fakeJob{}, ahps: map[string]func(net.Conn, bool){},
		project: links.Project{Name: name, Up: true, Templates: templates, Services: []links.Service{{Name: "control", State: "running", ID: "control-1"}, {Name: "proxy", State: "running", ID: "proxy-1"}}}}
	e.current = &Connection{Engine: e, closed: make(chan struct{})}
	close(e.current.closed)
	return e
}

// Hello is what the link says first.
func (e *Engine) Hello() links.Hello {
	e.mu.Lock()
	defer e.mu.Unlock()
	release := e.release
	if release == "" {
		release = "dev"
	}
	features := e.features
	if features == nil {
		features = hublink.Features
	}
	return links.Hello{Protocol: hublink.Version, Project: e.project.Name, Host: e.host, Release: release, Key: e.key, Templates: append([]string(nil), e.project.Templates...),
		Features: slices.DeleteFunc(slices.Clone(features), func(f string) bool { return hublink.TurnedOff(e.off, f) }), Off: slices.Clone(e.off)}
}

// Features is what the connection uses: what both the link and this egzo's hub have.
func (c *Connection) Features() []string { return hublink.Common(hublink.Features, c.Hello().Features) }

// FeaturesOff is what one side has and the other lacks.
func (c *Connection) FeaturesOff() []hublink.FeatureOff {
	hello := c.Hello()
	return hublink.Off(hublink.Features, hello.Features, hello.Off)
}

// unsupported is what a real connection answers for a verb of a feature it does not use: the fake honours features as hublink.Peer does.
func (e *Engine) unsupported(features ...string) error {
	hello := e.Hello()
	inUse := hublink.Common(hublink.Features, hello.Features)
	for _, feature := range features {
		if feature != "" && !hublink.HasFeature(inUse, feature) {
			side := hublink.SideHub
			switch {
			case hublink.TurnedOff(hello.Off, feature):
				side = hublink.SideProject
			case hublink.HasFeature(hublink.Features, feature):
				side = hublink.SideLink
			}
			return &hublink.Unsupported{Feature: feature, Side: side}
		}
	}
	return nil
}

// SetFeaturesOff is what the project turned off (features.off), from the link's next connection.
func (e *Engine) SetFeaturesOff(off []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.off = off
}

// SetFeatures is what the link says it supports from its next connection: this egzo's until then.
func (e *Engine) SetFeatures(features []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.features = features
}

// SetRelease is the egzo the link says it runs from its next connection: "dev" until then.
func (e *Engine) SetRelease(release string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.release = release
}

// Connection is one connection of the project to the hub: a links.Conn. The verbs are the project's, and work on the newest connection.
type Connection struct {
	*Engine
	closed chan struct{}
}

// Connect begins a new connection, which is the one that counts until the next.
func (e *Engine) Connect() *Connection {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.current = &Connection{Engine: e, closed: make(chan struct{})}
	e.handlers, e.serving, e.sent, e.pushed = nil, false, 0, false
	return e.current
}

// Drop ends the newest connection, as a link that went away does: whatever runs over it fails, and Run returns.
func (e *Engine) Drop() {
	e.mu.Lock()
	c := e.current
	e.mu.Unlock()
	_ = c.Close() // best effort: a failed close changes nothing
}

// Closed is closed when the connection has ended.
func (c *Connection) Closed() <-chan struct{} { return c.closed }

// Close ends the connection.
func (c *Connection) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	if c.current == c {
		c.serving = false
	}
	return nil
}

// Finish ends the connection after its last verdict, which a link hangs up on.
func (c *Connection) Finish() error { return c.Close() }

// Closed is closed when the newest connection has ended.
func (e *Engine) Closed() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.current.closed
}

// Send takes a verdict as a link does: what an approval starts, anything else stops.
func (c *Connection) Send(v links.Verdict) error {
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return ErrDropped
	default:
	}
	c.verdicts = append(c.verdicts, v)
	serving := v.State == hublink.StateApproved
	begins := serving && !c.serving
	c.serving = serving
	c.mu.Unlock()
	if begins {
		c.startFeeds()
	}
	return nil
}

// Verdicts lists what the hub told the link.
func (e *Engine) Verdicts() []links.Verdict {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]links.Verdict(nil), e.verdicts...)
}

// Run waits for the end of the connection. The hub asks once it was told to serve: a real link pushes nothing before that.
func (c *Connection) Run(ctx context.Context, h links.Handlers) error {
	c.mu.Lock()
	c.handlers = &h
	serving := c.serving
	c.mu.Unlock()
	if serving {
		c.startFeeds()
	}
	select {
	case <-c.closed:
	case <-ctx.Done():
	}
	return ErrDropped
}

// Running says the hub took the connection: Run has begun.
func (e *Engine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.handlers != nil
}

// Served says the hub approved the connection, and heard the first push.
func (e *Engine) Served() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.serving && e.pushed
}

// Unlink is the link asking to be forgotten: it returns what the hub answers, which is the last thing on the connection.
func (e *Engine) Unlink() links.Verdict {
	e.mu.Lock()
	h, c := e.handlers, e.current
	e.mu.Unlock()
	v := h.Unlink()
	_ = c.Send(v)
	_ = c.Close()
	return v
}

// startFeeds pushes what a link pushes when its feeds open. A second call of a connection changes nothing: Send and Run both may come
// first.
func (e *Engine) startFeeds() {
	e.mu.Lock()
	h := e.handlers
	if h == nil || e.sent < 0 {
		e.mu.Unlock()
		return
	}
	e.sent = -1 // nothing is pushed until since is known
	e.mu.Unlock()
	since := h.Since()
	e.mu.Lock()
	e.auditSince = append(e.auditSince, since)
	e.sent = 0
	if since.IsZero() {
		e.sent = max(0, len(e.audit)-links.AuditBacklog)
	} else {
		for e.sent < len(e.audit) && !e.audit[e.sent].Time.After(since) {
			e.sent++
		}
	}
	e.mu.Unlock()
	if h.After != nil {
		if after, err := h.After(); err == nil {
			e.mu.Lock()
			e.afters = append(e.afters, after)
			e.mu.Unlock()
		}
	}
	e.push("start")
	e.mu.Lock()
	e.pushed = true
	e.mu.Unlock()
}

// EventsAfters lists where each connection's events feed began, in order.
func (e *Engine) EventsAfters() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]int(nil), e.afters...)
}

// PushEvent pushes an event of the control sidecar, numbered after the last one.
func (e *Engine) PushEvent(event links.Event) {
	e.mu.Lock()
	h, serving := e.handlers, e.serving
	e.seq++
	event.Seq = e.seq
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	e.mu.Unlock()
	if h != nil && serving && h.Events != nil {
		h.Events(event)
	}
}

// SendMessage is a message from one of the hub's users; the same actor and key are the same message. The message is pushed on the events
// feed, as control would.
func (e *Engine) SendMessage(ctx context.Context, agent, actor, subject, text, key string, interrupt bool) (links.Sent, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbSend)); err != nil {
		return links.Sent{}, err
	}
	e.mu.Lock()
	if err := e.dropped(); err != nil {
		e.mu.Unlock()
		return links.Sent{}, err
	}
	if _, err := e.agent(agent); err != nil {
		e.mu.Unlock()
		return links.Sent{}, err
	}
	if !strings.HasPrefix(actor, "user:") || key == "" {
		e.mu.Unlock()
		return links.Sent{}, fmt.Errorf("the hub sends as user:<id>, with a key")
	}
	if e.keys == nil {
		e.keys = map[string]string{}
	}
	if id, ok := e.keys[actor+" "+key]; ok {
		e.mu.Unlock()
		return links.Sent{ID: id}, nil
	}
	id := fmt.Sprintf("m%032d", len(e.keys)+1)
	e.keys[actor+" "+key] = id
	e.record("send %s %s %s", e.agentNameOf(agent), actor, key)
	lost := e.lost()
	e.mu.Unlock()
	e.PushEvent(links.Event{Type: "message", AgentID: e.agentIDOf(agent), AgentName: e.agentNameOf(agent), Actor: actor, ID: id, To: "agent:" + e.agentIDOf(agent), Kind: "request", Text: text})
	if lost != nil {
		return links.Sent{}, lost
	}
	return links.Sent{ID: id}, nil
}

// LoseReplies makes the next n sends and answers happen, and then fail as a call the hub gave up waiting on: what a project that answers
// too late looks like.
func (e *Engine) LoseReplies(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lose = n
}

func (e *Engine) lost() error {
	if e.lose == 0 {
		return nil
	}
	e.lose--
	return fmt.Errorf("the project did not answer: %w", context.DeadlineExceeded)
}

// Spawns lists what every spawn asked, in order.
func (e *Engine) Spawns() []links.SpawnRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.spawns)
}

// People records what the hub says of the project's starters.
func (e *Engine) People(ctx context.Context, people map[string]links.Person) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbPeople)); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return err
	}
	e.people = append(e.people, maps.Clone(people))
	return nil
}

// PeopleSaid lists what the hub said of the project's starters, each time it did.
func (e *Engine) PeopleSaid() []map[string]links.Person {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.people)
}

// Resolve is one of the hub's users answering a message. As control: the same actor and key are the same answer, and a second answer
// of the same actor is already.
func (e *Engine) Resolve(ctx context.Context, message, actor, text, outcome, key string) (links.Resolved, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbResolve)); err != nil {
		return links.Resolved{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return links.Resolved{}, err
	}
	if e.keys == nil {
		e.keys = map[string]string{}
	}
	if e.answers == nil {
		e.answers = map[string][2]string{}
	}
	if id, ok := e.keys[actor+" "+key]; ok && key != "" {
		return links.Resolved{ID: id}, nil
	}
	if first, ok := e.answers[message]; ok {
		if first[0] != actor {
			return links.Resolved{}, fmt.Errorf("message %s is already resolved", message)
		}
		return links.Resolved{ID: first[1], Already: true}, nil
	}
	id := fmt.Sprintf("r%032d", len(e.answers)+1)
	e.answers[message] = [2]string{actor, id}
	if key != "" {
		e.keys[actor+" "+key] = id
	}
	e.record("resolve %s %s %s %s", message, actor, text, key)
	if err := e.lost(); err != nil {
		return links.Resolved{}, err
	}
	return links.Resolved{ID: id}, nil
}

// Undelivered is the hub telling an agent that its message did not reach a person.
func (e *Engine) Undelivered(ctx context.Context, message, reason string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbUndelivered)); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return err
	}
	e.record("undelivered %s %s", message, reason)
	return nil
}

// Archive is one of the hub's users archiving a message an agent sent them, without sending a resolution or notifying the agent.
func (e *Engine) Archive(ctx context.Context, message, actor string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbArchive)); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return err
	}
	if !strings.HasPrefix(actor, "user:") {
		return fmt.Errorf("the hub archives as user:<id>, not as %q", actor)
	}
	if err := e.archiveErr[message]; err != nil {
		return err
	}
	e.record("archive %s %s", message, actor)
	return nil
}

// FailArchive makes Archive fail for one message id, as a control sidecar refusing it does; nil clears it.
func (e *Engine) FailArchive(message string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.archiveErr == nil {
		e.archiveErr = map[string]error{}
	}
	if err == nil {
		delete(e.archiveErr, message)
	} else {
		e.archiveErr[message] = err
	}
}

// AuditFollows lists the since of every connection, in order.
func (e *Engine) AuditFollows() []time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]time.Time(nil), e.auditSince...)
}

// push sends what changed to the hub. It runs without the lock: what it calls is the hub's.
func (e *Engine) push(reason string) {
	e.mu.Lock()
	h, serving := e.handlers, e.serving
	if h == nil || !serving || e.sent < 0 {
		e.mu.Unlock()
		return
	}
	update := links.ProjectUpdate{Project: e.copyOf(), Published: e.publishedNow()}
	line, silent := e.statusLine(reason), e.feedSilent
	trail := append([]links.AuditEvent(nil), e.audit[e.sent:]...)
	e.sent = len(e.audit)
	e.mu.Unlock()
	h.Project(update)
	if !silent {
		h.Status(line)
	}
	for _, event := range trail {
		h.Audit(event)
	}
}

// pushAudit sends the end of the trail, and nothing else: an event of the proxy is no change of the project.
func (e *Engine) pushAudit() {
	e.mu.Lock()
	h, serving := e.handlers, e.serving
	if h == nil || !serving || e.sent < 0 {
		e.mu.Unlock()
		return
	}
	trail := append([]links.AuditEvent(nil), e.audit[e.sent:]...)
	e.sent = len(e.audit)
	e.mu.Unlock()
	for _, event := range trail {
		h.Audit(event)
	}
}

// Again is the same project on another machine's memory: the same key, for a second connection that has its own fate.
func (e *Engine) Again() *Engine {
	other := New(e.project.Name, e.host, e.project.Templates...)
	other.key = e.key
	return other
}

// Touch says nothing changed, as a heartbeat of the control sidecar does.
func (e *Engine) Touch() { e.push("heartbeat") }

// PushProject pushes an update that is not what the project holds: what a link that lies says.
func (e *Engine) PushProject(update links.ProjectUpdate) {
	e.mu.Lock()
	h := e.handlers
	e.mu.Unlock()
	h.Project(update)
}

// PushStatus pushes a status line that is not what the project holds.
func (e *Engine) PushStatus(line links.StatusLine) {
	e.mu.Lock()
	h := e.handlers
	e.mu.Unlock()
	h.Status(line)
}

func (e *Engine) copyOf() links.Project {
	c := e.project
	c.Agents = append([]links.Agent(nil), e.project.Agents...)
	c.Services = append([]links.Service(nil), e.project.Services...)
	c.Templates = append([]string(nil), e.project.Templates...)
	return c
}

// IDOf is the id SetAgent gives an agent that has none: tests know it from the name. It has the form of an instance id (a ULID), which
// the hub checks what a link says against. A spawn makes a new id each time, as core does.
func IDOf(name string) string {
	const letters = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	sum := sha256.Sum256([]byte(name))
	id := make([]byte, 26)
	for i := range id {
		id[i] = letters[int(sum[i])%len(letters)]
	}
	return string(id)
}

// SetAgent adds or replaces an agent, by name. One with no id gets IDOf its name.
func (e *Engine) SetAgent(a links.Agent) {
	if a.ID == "" {
		a.ID = IDOf(a.Name)
	}
	e.mu.Lock()
	replaced := false
	for i := range e.project.Agents {
		if e.project.Agents[i].Name == a.Name {
			e.project.Agents[i], replaced = a, true
		}
	}
	if !replaced {
		e.project.Agents = append(e.project.Agents, a)
	}
	e.mu.Unlock()
	e.push("change")
}

// RemoveAgent takes an agent away, as `egzo agent rm` would, and pushes the project.
func (e *Engine) RemoveAgent(name string) {
	e.mu.Lock()
	kept := e.project.Agents[:0]
	for _, a := range e.project.Agents {
		if a.Name != name {
			kept = append(kept, a)
		}
	}
	e.project.Agents = kept
	e.mu.Unlock()
	e.push("change")
}

// SetServices replaces the sidecars, as one that stopped or came back does.
func (e *Engine) SetServices(services ...links.Service) {
	e.mu.Lock()
	e.project.Services = services
	e.mu.Unlock()
	e.push("change")
}

// Calls lists what was done to the project, as "verb agent actor".
func (e *Engine) Calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

func (e *Engine) record(format string, args ...any) {
	e.calls = append(e.calls, fmt.Sprintf(format, args...))
}

// dropped says the connection has ended; it runs under the lock.
func (e *Engine) dropped() error {
	select {
	case <-e.current.closed:
		return ErrDropped
	default:
		return nil
	}
}

// ProjectReads says how many times the project was read.
func (e *Engine) ProjectReads() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.projectN
}

// Project reads the project.
func (e *Engine) Project(ctx context.Context) (links.Project, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbProject)); err != nil {
		return links.Project{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.projectN++
	if err := e.dropped(); err != nil {
		return links.Project{}, err
	}
	return e.copyOf(), nil
}

// Agents is what the project holds now, whether or not a connection is up: for a test.
func (e *Engine) Agents() []links.Agent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]links.Agent(nil), e.project.Agents...)
}

func (e *Engine) agentIDOf(name string) string {
	for _, a := range e.project.Agents {
		if a.Name == name || a.ID == name {
			return a.ID
		}
	}
	return name
}

func (e *Engine) agentNameOf(id string) string {
	for _, a := range e.project.Agents {
		if a.Name == id || a.ID == id {
			return a.Name
		}
	}
	return id
}

// agent finds an agent by its id, as every verb of the link takes it; a test's helpers give its name, which finds it too.
func (e *Engine) agent(name string) (*links.Agent, error) {
	if err := e.dropped(); err != nil {
		return nil, err
	}
	for i := range e.project.Agents {
		if a := e.project.Agents[i]; a.ID == name || a.Name == name {
			return &e.project.Agents[i], nil
		}
	}
	return nil, fmt.Errorf("no agent %q in project %q", name, e.project.Name)
}

// Hold makes every spawn, start, stop and removal wait, from now until Release, as one that takes long does.
func (e *Engine) Hold() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.gate == nil {
		e.gate = make(chan struct{})
	}
}

// Release lets what waits go on.
func (e *Engine) Release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.gate != nil {
		close(e.gate)
		e.gate = nil
	}
}

// FailNext makes the next spawn, start, stop or removal fail with why, once it is no longer held.
func (e *Engine) FailNext(why string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failNext = errors.New(why)
}

// wait waits while the project is held, then fails as FailNext said. A connection that ends ends it too.
func (e *Engine) wait(ctx context.Context) error {
	e.mu.Lock()
	gate, closed := e.gate, e.current.closed
	e.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-closed:
			return ErrDropped
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.failNext
	e.failNext = nil
	return err
}

// newInstanceID makes an id of the form instances have: core's is a ULID.
func newInstanceID() string {
	const letters = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	raw := make([]byte, 26)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	for i, b := range raw {
		raw[i] = letters[int(b)%len(letters)]
	}
	return string(raw)
}

// Spawn says it creates the network, waits while the project is held, then makes the agent.
func (e *Engine) Spawn(ctx context.Context, s links.SpawnRequest, progress func(string)) (string, error) {
	if err := e.unsupported(append([]string{hublink.FeatureCore}, hublink.SpawnNeeds(s)...)...); err != nil {
		return "", err
	}
	template, name, actor := s.Template, s.Name, s.Actor
	project := e.project.Name
	progress(fmt.Sprintf("create network %s-%s", project, name))
	if err := e.wait(ctx); err != nil {
		return "", err
	}
	progress(fmt.Sprintf("create container %s-%s-1", project, name))
	e.mu.Lock()
	defer func() { e.push("change") }()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return "", err
	}
	found := false
	for _, t := range e.project.Templates {
		found = found || t == template
	}
	if !found {
		return "", fmt.Errorf("no template %q is published", template)
	}
	if name == "" {
		for n := 1; ; n++ {
			name = fmt.Sprintf("%s-%d", template, n)
			if _, err := e.agent(name); err != nil {
				break
			}
		}
	} else if _, err := e.agent(name); err == nil {
		return "", fmt.Errorf("instance %q already exists", name)
	}
	if left := e.leftUnder(name); left >= 0 {
		if !s.Reuse {
			return "", fmt.Errorf("an earlier instance %q left data", name)
		}
		e.removed = slices.Delete(e.removed, left, left+1)
	}
	e.record("spawn %s %s", name, actor)
	e.spawns = append(e.spawns, s)
	e.project.Agents = append(e.project.Agents, links.Agent{Name: name, ID: newInstanceID(), Template: template, State: "running", Activity: "idle", Actor: actor,
		Created: time.Now(), AHP: s.AHP, GitName: s.GitName, GitEmail: s.GitEmail, GitCoAuthor: s.GitCoAuthor})
	return name, nil
}

// Start starts an agent.
func (e *Engine) Start(ctx context.Context, agent string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbStart)); err != nil {
		return err
	}
	if err := e.wait(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	defer func() { e.push("change") }()
	defer e.mu.Unlock()
	a, err := e.agent(agent)
	if err != nil {
		return err
	}
	e.record("start %s", a.Name)
	a.State, a.Activity = "running", "idle"
	return nil
}

// Stop stops an agent.
func (e *Engine) Stop(ctx context.Context, agent string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbStop)); err != nil {
		return err
	}
	if err := e.wait(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	defer func() { e.push("change") }()
	defer e.mu.Unlock()
	a, err := e.agent(agent)
	if err != nil {
		return err
	}
	e.record("stop %s", a.Name)
	a.State, a.Activity = "exited", "stopped"
	return nil
}

// Remove removes an agent.
func (e *Engine) Remove(ctx context.Context, agent string, keepData bool, progress func(string)) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbRemove)); err != nil {
		return err
	}
	if keepData {
		if err := e.unsupported(hublink.FeatureAgentData); err != nil {
			return err
		}
	}
	project := e.project.Name
	progress(fmt.Sprintf("remove container %s-%s-1", project, agent))
	if err := e.wait(ctx); err != nil {
		return err
	}
	progress(fmt.Sprintf("remove network %s-%s", project, agent))
	e.mu.Lock()
	defer func() { e.push("change") }()
	defer e.mu.Unlock()
	gone, err := e.agent(agent)
	if err != nil {
		return err
	}
	if keepData {
		e.record("rm %s keep-data", gone.Name)
		e.removed = append(e.removed, links.RemovedAgent{Name: gone.Name, Template: gone.Template, Actor: gone.Actor,
			Items: []links.AgentData{{Kind: hublink.DataHome, Name: project + "_" + gone.Name + "-home"}}})
	} else {
		e.record("rm %s", gone.Name)
	}
	for i := range e.project.Agents {
		if e.project.Agents[i].Name == agent || e.project.Agents[i].ID == agent {
			e.project.Agents = append(e.project.Agents[:i], e.project.Agents[i+1:]...)
			break
		}
	}
	return nil
}

// SetRemoved sets what agents that are gone left.
func (e *Engine) SetRemoved(list ...links.RemovedAgent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.removed = list
}

func (e *Engine) leftUnder(name string) int {
	return slices.IndexFunc(e.removed, func(left links.RemovedAgent) bool { return left.Name == name })
}

// Removed lists what agents that are gone left.
func (e *Engine) Removed(ctx context.Context) ([]links.RemovedAgent, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbRemoved)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return nil, err
	}
	return slices.Clone(e.removed), nil
}

// Prune deletes what an agent that is gone left.
func (e *Engine) Prune(ctx context.Context, name string, progress func(string)) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbPrune)); err != nil {
		return err
	}
	progress(fmt.Sprintf("remove volume %s_%s-home", e.project.Name, name))
	if err := e.wait(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return err
	}
	left := e.leftUnder(name)
	if left < 0 {
		return fmt.Errorf("no instance %q in this project, and none that left data", name)
	}
	e.record("prune %s", name)
	e.removed = slices.Delete(e.removed, left, left+1)
	return nil
}

// Attach is a tiny shell: it greets, echoes what is typed line by line, and ends on "exit".
func (e *Engine) Attach(ctx context.Context, agent string, term links.Terminal) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbAttach)); err != nil {
		return err
	}
	e.mu.Lock()
	project := e.project.Name
	a, err := e.agent(agent)
	if err == nil && a.State != "running" {
		err = fmt.Errorf("agent %q is %s", agent, a.State)
	}
	if err == nil {
		e.record("attach %s", e.agentNameOf(agent))
		e.attached[agent]++
	}
	closed := e.current.closed
	e.mu.Unlock()
	if err != nil {
		return err
	}
	fmt.Fprintf(term.Out, "attached to %s/%s (%dx%d)\r\n$ ", project, e.agentNameOf(agent), term.Size.Cols, term.Size.Rows)
	if term.Resize != nil {
		go func() {
			for s := range term.Resize {
				fmt.Fprintf(term.Out, "\r\n[resized to %dx%d]\r\n$ ", s.Cols, s.Rows)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := bufio.NewReader(term.In)
		line := ""
		for {
			b, err := reader.ReadByte()
			if err != nil {
				return
			}
			switch b {
			case '\r', '\n':
				if strings.TrimSpace(line) == "exit" {
					return
				}
				fmt.Fprintf(term.Out, "\r\nyou said: %s\r\n$ ", line)
				line = ""
			default:
				line += string(b)
				_, _ = term.Out.Write([]byte{b}) // the terminal went away: nothing to tell it
			}
		}
	}()
	select {
	case <-ctx.Done():
	case <-done:
	case <-closed:
		return ErrDropped
	}
	return nil
}

// fakeJob is a job request a test or the e2e server seeded: the fake project's job verbs act on it and tell the hub, as control
// would.
type fakeJob struct {
	agent string
	job   hublink.JobEvent
}

// SetJob records a job request the fake project holds: what its job.request event says (ID is the job's id).
func (e *Engine) SetJob(agent, id string, job hublink.JobEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.jobs == nil {
		e.jobs = map[string]*fakeJob{}
	}
	kept := job
	kept.Command, kept.Files, kept.Secrets, kept.Services = slices.Clone(job.Command), slices.Clone(job.Files), slices.Clone(job.Secrets), slices.Clone(job.Services)
	kept.Bundle = maps.Clone(job.Bundle)
	e.jobs[id] = &fakeJob{agent: agent, job: kept}
}

// pushJobEvent updates a seeded job and pushes its job.* event to the hub.
func (e *Engine) pushJobEvent(id, kind, actor, reason string, exit int, hasExit bool) {
	e.mu.Lock()
	f := e.jobs[id]
	if f == nil {
		e.mu.Unlock()
		return
	}
	f.job.State = strings.TrimPrefix(kind, "job.")
	if kind == "job.denied" {
		f.job.DeniedReason, f.job.Reason = reason, ""
	} else if reason != "" {
		f.job.Reason = reason
	}
	if hasExit {
		f.job.Exit = exit
	}
	job, agent := f.job, f.agent
	e.mu.Unlock()
	e.PushEvent(links.Event{Type: kind, ID: id, AgentID: e.agentIDOf(agent), AgentName: agent, Actor: actor, Text: job.Template, Job: &job})
}

// ApproveJob is one of the hub's users approving a job request.
func (e *Engine) ApproveJob(ctx context.Context, job, request, actor string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbApproveJob)); err != nil {
		return err
	}
	e.mu.Lock()
	if err := e.dropped(); err != nil {
		e.mu.Unlock()
		return err
	}
	e.record("approve_job %s %s %s", job, request, actor)
	f := e.jobs[job]
	if f != nil && f.job.Request != "" && f.job.Request != request {
		want := f.job.Request
		e.mu.Unlock()
		return fmt.Errorf("job %s was requested with another hash %s", job, want[:min(len(want), 8)])
	}
	shouldPush := f != nil && (f.job.State == "" || f.job.State == "pending" || f.job.State == "approving")
	if shouldPush {
		f.job.State = "approved"
	}
	e.mu.Unlock()
	if shouldPush {
		e.pushJobEvent(job, "job.approved", actor, "", 0, false)
	}
	return nil
}

// DenyJob is one of the hub's users denying a job request, with an optional reason.
func (e *Engine) DenyJob(ctx context.Context, job, request, actor, reason string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbDenyJob)); err != nil {
		return err
	}
	e.mu.Lock()
	if err := e.dropped(); err != nil {
		e.mu.Unlock()
		return err
	}
	e.record("deny_job %s %s %s %s", job, request, actor, reason)
	f := e.jobs[job]
	if f != nil && f.job.Request != "" && f.job.Request != request {
		e.mu.Unlock()
		return fmt.Errorf("job %s was requested with another hash", job)
	}
	shouldPush := f != nil && (f.job.State == "" || f.job.State == "pending" || f.job.State == "approving")
	if shouldPush {
		f.job.State = "denied"
	}
	e.mu.Unlock()
	if shouldPush {
		e.pushJobEvent(job, "job.denied", actor, reason, 0, false)
	}
	return nil
}

// KillJob is one of the hub's users stopping a running job.
func (e *Engine) KillJob(ctx context.Context, job, request, actor string) error {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbKillJob)); err != nil {
		return err
	}
	e.mu.Lock()
	if err := e.dropped(); err != nil {
		e.mu.Unlock()
		return err
	}
	e.record("kill_job %s %s %s", job, request, actor)
	f := e.jobs[job]
	if f != nil && f.job.Request != "" && f.job.Request != request {
		e.mu.Unlock()
		return fmt.Errorf("job %s was approved with another hash", job)
	}
	if f != nil && f.job.State != "" && f.job.State != "running" {
		state := f.job.State
		e.mu.Unlock()
		return fmt.Errorf("job %s is %s: only a running job can be killed", job, state)
	}
	shouldPush := f != nil
	if shouldPush {
		f.job.State = "killed"
		f.job.KilledBy = actor
	}
	e.mu.Unlock()
	if shouldPush {
		e.pushJobEvent(job, "job.killed", "egzo", "killed by "+actor, 0, false)
	}
	return nil
}

// Expose has an agent expose a port, as the status feed says it. Without an agent's exposures: Unexpose.
func (e *Engine) Expose(agent string, exposure links.Exposure) {
	e.mu.Lock()
	e.exposed[agent] = append(e.exposed[agent], exposure)
	e.mu.Unlock()
	e.push("change")
}

// Unexpose takes a port back.
func (e *Engine) Unexpose(agent string, port int) {
	e.mu.Lock()
	kept := []links.Exposure{}
	for _, exposure := range e.exposed[agent] {
		if exposure.Port != port {
			kept = append(kept, exposure)
		}
	}
	e.exposed[agent] = kept
	e.mu.Unlock()
	e.push("change")
}

// Listen starts a server in an agent. Nothing else in the fake listens: a port with no server is a port where nothing listens.
func (e *Engine) Listen(agent string, port int, handler http.Handler) {
	s := &server{conns: make(chan net.Conn), done: make(chan struct{})}
	e.mu.Lock()
	e.servers[fmt.Sprintf("%s:%d", agent, port)] = s
	e.mu.Unlock()
	go func() { _ = (&http.Server{Handler: handler}).Serve(s) }() // ends when the listener closes
}

// server takes the connections DialPort makes.
type server struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (s *server) Accept() (net.Conn, error) {
	select {
	case conn := <-s.conns:
		return conn, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}

func (s *server) Close() error   { s.once.Do(func() { close(s.done) }); return nil }
func (s *server) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// DialPort reaches a server of Listen, through a pipe.
func (e *Engine) DialPort(ctx context.Context, agent string, port int) (net.Conn, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbForward)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	a, err := e.agent(agent)
	if err == nil && a.State != "running" {
		err = fmt.Errorf("agent %q is %s", agent, a.State)
	}
	listening := e.servers[fmt.Sprintf("%s:%d", e.agentNameOf(agent), port)]
	closed := e.current.closed
	if err == nil {
		e.record("dial %s %d", e.agentNameOf(agent), port)
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if listening == nil {
		return nil, fmt.Errorf("nothing listens on port %d", port)
	}
	near, far := net.Pipe()
	select {
	case listening.conns <- far:
		go func() { <-closed; _ = near.Close() }() // best effort: a failed close changes nothing
		return near, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-closed:
		return nil, ErrDropped
	}
}

// SetWorkspaces sets what the project's workspace volumes are.
func (e *Engine) SetWorkspaces(list ...links.Workspace) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.workspaces = list
}

// SetResources sets what the project's agents use and may use.
func (e *Engine) SetResources(list ...links.Resources) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.resources = list
}

// Resources lists what SetResources set.
func (e *Engine) Resources(ctx context.Context) ([]links.Resources, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbResources)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return nil, err
	}
	return append([]links.Resources{}, e.resources...), nil
}

// ServeFiles makes handler the file server of a workspace, or of the worktree of instance in it.
func (e *Engine) ServeFiles(workspace, instance string, handler http.Handler) {
	s := &server{conns: make(chan net.Conn), done: make(chan struct{})}
	e.mu.Lock()
	e.files[workspace+"/"+instance] = s
	e.mu.Unlock()
	go func() { _ = (&http.Server{Handler: handler}).Serve(s) }() // ends when the listener closes
}

// Workspaces lists what SetWorkspaces set.
func (e *Engine) Workspaces(ctx context.Context) ([]links.Workspace, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbWorkspaces)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return nil, err
	}
	e.record("workspaces")
	return append([]links.Workspace(nil), e.workspaces...), nil
}

// ServeAHP makes serve the AHP server of an agent: it gets each connection DialAHP makes, and whether the client only watches.
func (e *Engine) ServeAHP(agent string, serve func(conn net.Conn, readOnly bool)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ahps[agent] = serve
}

// DialAHP reaches a server of ServeAHP, through a pipe.
func (e *Engine) DialAHP(ctx context.Context, agent string, readOnly bool) (net.Conn, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbAHP)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	err := e.dropped()
	serve := e.ahps[e.agentNameOf(agent)]
	closed := e.current.closed
	if err == nil {
		e.record("ahp %s read-only=%v", e.agentNameOf(agent), readOnly)
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if serve == nil {
		return nil, fmt.Errorf("agent %q was not spawned in AHP mode", agent)
	}
	near, far := net.Pipe()
	go serve(far, readOnly)
	go func() { <-closed; _ = near.Close() }() // best effort: a failed close changes nothing
	return near, nil
}

// DialFiles reaches a server of ServeFiles, through a pipe.
func (e *Engine) DialFiles(ctx context.Context, workspace, instance string) (net.Conn, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbFiles)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	err := e.dropped()
	serving := e.files[workspace+"/"+instance]
	closed := e.current.closed
	if err == nil {
		e.record("files %s/%s", workspace, instance)
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if serving == nil {
		return nil, fmt.Errorf("there is no volume for %s/%s", workspace, instance)
	}
	near, far := net.Pipe()
	select {
	case serving.conns <- far:
		go func() { <-closed; _ = near.Close() }() // best effort: a failed close changes nothing
		return near, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-closed:
		return nil, ErrDropped
	}
}

// Logs returns a log.
func (e *Engine) Logs(ctx context.Context, name string, tail int) (string, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbLogs)); err != nil {
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return "", err
	}
	return "log of " + e.agentNameOf(name) + "\nline 2\n", nil
}

// Spec returns the published templates.
func (e *Engine) Spec(ctx context.Context) ([]byte, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbSpec)); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return nil, err
	}
	// a spec snapshot as `egzo project up` stores it: the project's resolved config, marshaled by core's own snapshot type so its
	// shapes follow core instead of a hand-written YAML copy
	resolved := &config.Resolved{
		Name:   e.project.Name,
		Agents: map[string]config.ResolvedAgent{},
		// the repo's address carries a user and password, as an old or hand-written snapshot may: the hub never shows them
		Workspaces: map[string]config.ResolvedWorkspace{
			"repo": {Git: &config.Git{URL: "https://bot:s3cret@github.com/acme/shop.git", Branch: "main"}},
			"docs": {Git: &config.Git{URL: "https://github.com/acme/docs.git", Layout: config.LayoutClone}},
		},
		Egress: map[string]*config.ResolvedProfile{
			"default": {
				Allow: []string{"platform.claude.com", "github.com", "registry.npmjs.org"},
				Services: map[string]*config.ResolvedService{
					"claude": {},
					"github": {},
				},
			},
			"locked": {
				Allow:    []string{"platform.claude.com"},
				Services: map[string]*config.ResolvedService{"anthropic": {}},
			},
			"prod": {
				Allow:    []string{"db.example.com"},
				Services: map[string]*config.ResolvedService{"github": {Hosts: []string{"github.com", "api.github.com"}}},
				SSH: map[string]*config.ResolvedSSH{
					"prod": {Host: "prod.example.com", Port: 22, User: "deploy", Key: "main/PROD_SSH_KEY", HostKey: "SHA256:Fp3xAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
				},
			},
		},
		Jobs: map[string]config.ResolvedJob{
			"prod-deploy": {
				Image: "alpine:3", Timeout: "10m", Egress: "prod",
				Secrets: map[string]string{"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"}, Services: map[string]string{"db": "the production database"},
			},
		},
	}
	for i, t := range e.project.Templates {
		harness, model, egress := "claude-code", "claude-sonnet-5-5", "default"
		if i%2 == 1 {
			harness, model, egress = "opencode", "claude-haiku-5-5", "locked"
		}
		a := config.ResolvedAgent{
			Harness: harness, Workdir: "/workspace/repo", Egress: egress, Model: model,
			Workspaces: []config.Mount{{Name: "repo", Mount: "/workspace/repo", Mode: "rw"}, {Name: "docs", Mount: "/workspace/docs", Mode: "ro"}},
			Resources:  config.Resources{CPUs: 2, Memory: "4g"},
			Env:        map[string]string{"LOG_LEVEL": "debug"},
		}
		if i%2 == 0 {
			a.Ports = map[string]config.ResolvedPort{"web": {Port: 5173, Protocol: "http"}}
			a.Settings = map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"}, "skipDangerousModePermissionPrompt": true}
		} else {
			// as the resolved snapshot writes it, and as the fake's resources say of its agents
			a.Runtime = &config.Runtime{Name: "kata"}
			a.Image = "registry.example/team/reviewer:1"
		}
		if i == 2 {
			a.Build = &config.ResolvedBuild{Context: "./planner", Dockerfile: "Dockerfile"}
			a.Image = ""
		}
		resolved.Agents[t] = a
	}
	data, err := yaml.Marshal(stack.Snapshot{CreatedBy: "egzo/dev", SpecVersion: "1", ConfigHashes: map[string]string{}, Config: resolved})
	if err != nil {
		return nil, err
	}
	return data, nil
}

// Services lists the services of the profiles Spec gives the templates: `default` signs in to `claude` and has a GitHub token, `locked`
// has an Anthropic key. The sign-in is as SetSignIn last said, live until then.
func (e *Engine) Services(ctx context.Context) (links.Services, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return links.Services{}, err
	}
	signIn, ok := e.signIns["claude"]
	if !ok {
		signIn = links.SignInStatus{State: "live", Expires: time.Now().Add(6 * time.Hour).UTC()}
	}
	out := links.Services{Templates: map[string]links.TemplateServices{}, Services: []links.ServiceInfo{
		{Name: "anthropic", Hosts: []string{"api.anthropic.com"}, Kind: hublink.CredentialPlaceholder, Secret: "main/anthropic/api-key", Placeholder: "ANTHROPIC_API_KEY", Profiles: []string{"locked"}},
		{Name: "claude", Hosts: []string{"api.anthropic.com", "mcp-proxy.anthropic.com"}, Kind: hublink.CredentialOAuth, Profiles: []string{"default"}, SignIn: &signIn},
		{Name: "github", Hosts: []string{"github.com", "api.github.com"}, Kind: hublink.CredentialPlaceholder, Secret: "main/github/token", Placeholder: "GH_TOKEN", Profiles: []string{"default"}},
	}}
	for i, t := range e.project.Templates {
		if i%2 == 1 {
			out.Templates[t] = links.TemplateServices{Profile: "locked", Services: []string{"anthropic"}, Model: []string{"anthropic"}}
		} else {
			out.Templates[t] = links.TemplateServices{Profile: "default", Services: []string{"claude", "github"}, Model: []string{"claude"}}
		}
	}
	return out, nil
}

// SetSignIn sets the state of a sign-in, as the proxy would say it.
func (e *Engine) SetSignIn(service string, status links.SignInStatus) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.signIns == nil {
		e.signIns = map[string]links.SignInStatus{}
	}
	e.signIns[service] = status
}

// SetFeedSilent makes the status feed say nothing, as a control sidecar that logs no status does.
func (e *Engine) SetFeedSilent(silent bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.feedSilent = silent
}

// SetFeedInterval sets the heartbeat a status line says it keeps.
func (e *Engine) SetFeedInterval(every time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.feedEvery = every
}

// SetPublished sets the templates the control sidecar holds, by name and hash.
func (e *Engine) SetPublished(p links.Published) {
	e.mu.Lock()
	e.published = &p
	e.mu.Unlock()
	e.push("change")
}

func (e *Engine) publishedNow() links.Published {
	if e.published != nil {
		return *e.published
	}
	out := links.Published{Templates: map[string]string{}}
	for _, t := range e.project.Templates {
		out.Templates[t] = "hash-" + t
	}
	return out
}

// Published reads the templates.
func (e *Engine) Published(ctx context.Context) (links.Published, error) {
	if err := e.unsupported(hublink.VerbFeature(hublink.VerbPublished)); err != nil {
		return links.Published{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.dropped(); err != nil {
		return links.Published{}, err
	}
	return e.publishedNow(), nil
}

// statusLine is the state of the project, as a control sidecar would log it.
func (e *Engine) statusLine(reason string) links.StatusLine {
	line := links.StatusLine{Time: time.Now().UTC(), Reason: reason, Interval: e.feedEvery, Agents: []links.AgentStatus{}}
	for _, a := range e.project.Agents {
		line.Agents = append(line.Agents, links.AgentStatus{ID: a.ID, Name: a.Name, Status: a.Status, Activity: a.Activity, Open: a.Open, Waiting: a.Waiting, Updated: line.Time, Exposed: e.exposed[a.Name],
			BackgroundTasks: a.BackgroundTasks})
	}
	return line
}

// AddAudit appends events to the project's audit trail, as its proxy writes them; an event without a time gets the current one.
func (e *Engine) AddAudit(events ...links.AuditEvent) {
	e.mu.Lock()
	for _, event := range events {
		if event.Time.IsZero() {
			event.Time = time.Now().UTC()
		}
		e.audit = append(e.audit, event)
	}
	e.mu.Unlock()
	e.pushAudit()
}

var _ links.Conn = (*Connection)(nil)
