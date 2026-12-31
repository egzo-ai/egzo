// Command server is the hub with fake projects linked to it and a test login provider, for the browser tests (hub/e2e). It is not shipped.
//
// It prints one JSON line with the addresses it listens on, then serves until killed:
//
//	hub      the hub's web UI
//	control  a small JSON API the tests use to change the world: POST /control {"op": ...}
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/hub/internal/auth"
	"github.com/egzo-ai/egzo/hub/internal/hub"
	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/oidctest"
	"github.com/egzo-ai/egzo/hub/internal/preview"
	"github.com/egzo-ai/egzo/hub/internal/publicurl"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/hub/internal/web"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/files"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/proxy"
	"github.com/egzo-ai/egzo/internal/stack"
	"github.com/egzo-ai/egzo/internal/version"
)

// hubRelease is the egzo the test hub says it runs: a release, so that a project of an older one is marked.
const hubRelease = "0.5.0"

func main() {
	scenario := flag.String("scenario", "multi", "multi (two machines), single, or empty (no project)")
	flag.Parse()
	if err := run(*scenario); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// serve serves on l until the process ends: the tests cannot go on without it.
func serve(l net.Listener, handler http.Handler) {
	err := http.Serve(l, handler)
	fmt.Fprintln(os.Stderr, "serve", l.Addr(), err)
	os.Exit(1)
}

func listen() net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	return l
}

func run(scenario string) error {
	version.Version = hubRelease
	dir, err := os.MkdirTemp("", "egzo-hub-e2e-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }() // best effort: it is in the temp dir
	db, err := store.Open(filepath.Join(dir, "hub.db"))
	if err != nil {
		return err
	}
	fakePushService, err := newFakePush()
	if err != nil {
		return err
	}
	defer fakePushService.server.Close()
	h := hub.New(db, nil, hub.FeedOptions{Silent: 5 * time.Second, VAPIDSubject: "https://hub.e2e.test", PushClient: fakePushService.server.Client()})
	ctx := context.Background()
	if err := h.RecoverTasks(ctx); err != nil {
		return err
	}

	hubListener, providerListener, controlListener, previewListener := listen(), listen(), listen(), listen()
	if a := os.Getenv("EGZO_E2E_HUB_ADDR"); a != "" { // preview experiment: serve the hub where a person can reach it
		_ = hubListener.Close() // best effort: a failed close changes nothing
		if hubListener, err = net.Listen("tcp", a); err != nil {
			return err
		}
	}
	issuer := "http://" + providerListener.Addr().String()
	provider := oidctest.New(issuer, "hub", "secret")
	// profiles the spawn-form tests use: one without an email, one with a malformed address; everyone else is the provider's default
	provider.Profile = func(user string) map[string]any {
		switch user {
		case "noemail":
			return map[string]any{"email": "", "email_verified": false, "name": "No Email", "preferred_username": "noemail"}
		case "badmail":
			return map[string]any{"email": "not-an-email", "email_verified": false, "name": "Bad Mail", "preferred_username": "badmail"}
		}
		return map[string]any{"email": user + "@example.com", "email_verified": true, "name": user, "preferred_username": user}
	}
	go serve(providerListener, provider.Handler())

	// the starter account signs in with this password; everyone else through the test provider
	if err := h.SetupSignIn(ctx, hub.SignInOptions{LocalLogin: true, AdminPassword: "e2e-admin-password", Issuer: issuer}); err != nil {
		return err
	}
	address := "http://" + hubListener.Addr().String()
	// the provider sends a browser back to the hub's own callback only (it is on loopback, so the preview experiment signs in with the
	// starter account's password)
	provider.RedirectURIs = []string{address + "/auth/callback"}
	urls, _ := publicurl.New(address, nil)
	if os.Getenv("EGZO_E2E_HUB_ADDR") != "" { // behind the preview proxy: the address comes from the request
		urls, _ = publicurl.New("", []string{"0.0.0.0/0", "::/0"})
	}
	// a browser takes every name under .localhost for this machine
	domain := fmt.Sprintf("preview.localhost:%d", previewListener.Addr().(*net.TCPAddr).Port)
	h.ServePreviews("http", domain)
	app, err := web.New(h, auth.New(auth.Config{Issuer: issuer, ClientID: "hub", ClientSecret: "secret"}), web.Options{SSOName: "Test login", LinkURL: address, PreviewDomain: domain, PreviewScheme: "http"}, urls, nil)
	if err != nil {
		return err
	}
	go serve(hubListener, app.Handler())
	go serve(previewListener, preview.New(h.Previews(), app.PreviewGate(), preview.Options{Domain: domain, Scheme: "http"}, nil))
	go h.Run(ctx)

	w := &world{hub: h, db: db, address: address, projects: map[string]*project{}, ahps: map[string]*scriptedAHP{}, push: fakePushService}
	machines := []string{"local"}
	switch scenario {
	case "multi":
		machines = append(machines, "lab")
	case "empty":
		machines = nil
	}
	for _, machine := range machines {
		if err := w.seed(machine); err != nil {
			return err
		}
	}
	go serve(controlListener, control(w, h, db))

	if err := json.NewEncoder(os.Stdout).Encode(map[string]string{
		"hub": address, "provider": issuer, "control": "http://" + controlListener.Addr().String(),
	}); err != nil {
		return err
	}
	select {}
}

// world holds the fake projects, by machine and name.
type world struct {
	hub      *hub.Hub
	db       *store.Store
	address  string
	projects map[string]*project
	ahps     map[string]*scriptedAHP // the AHP servers of agents in AHP mode, by machine/project/agent
	push     *fakePush               // the fake push service of the browser tests
}

// project is a fake project whose published spec can be adjusted for tests: templates with a directory workspace only, no git.
type project struct {
	*fake.Engine
	mu      sync.Mutex
	dirOnly map[string]bool
}

func (p *project) setDirectoryOnlyTemplates(names ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dirOnly == nil {
		p.dirOnly = map[string]bool{}
	}
	for _, n := range names {
		p.dirOnly[n] = true
	}
}

// projectConn is the link the hub sees: the fake connection, with the project's adjusted spec.
type projectConn struct {
	*fake.Connection
	p *project
}

func (c *projectConn) Spec(ctx context.Context) ([]byte, error) {
	data, err := c.Connection.Spec(ctx)
	if err != nil {
		return nil, err
	}
	return c.p.adjustSpec(data)
}

func (p *project) connect() *projectConn {
	return &projectConn{Connection: p.Engine.Connect(), p: p}
}

// Spec returns the fake project's snapshot, with the directory-only templates mounting just a directory workspace.
func (p *project) Spec(ctx context.Context) ([]byte, error) {
	data, err := p.Engine.Spec(ctx)
	if err != nil {
		return nil, err
	}
	return p.adjustSpec(data)
}

func (p *project) adjustSpec(data []byte) ([]byte, error) {
	p.mu.Lock()
	names := make([]string, 0, len(p.dirOnly))
	for n := range p.dirOnly {
		names = append(names, n)
	}
	p.mu.Unlock()
	if len(names) == 0 {
		return data, nil
	}
	var snap map[string]any
	if err := yaml.Unmarshal(data, &snap); err != nil {
		return nil, err
	}
	cfg, _ := snap["config"].(map[string]any)
	agents, _ := cfg["agents"].(map[string]any)
	for _, name := range names {
		a, ok := agents[name].(map[string]any)
		if !ok {
			continue
		}
		a["workdir"] = "/workspace/notes"
		a["workspaces"] = []any{map[string]any{"name": "notes", "mount": "/workspace/notes", "mode": "rw"}}
	}
	return yaml.Marshal(snap)
}

// dial is a project's link reaching the hub with a code, or with its key alone: it waits until the hub holds the connection or has told
// it to go.
func (w *world) dial(f *project, code string) {
	before := len(f.Verdicts())
	go func() { _ = w.hub.Link(context.Background(), f.Hello(), code, f.connect()) }() // the fake's verdicts say how it ended
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (len(f.Verdicts()) == before || f.Verdicts()[len(f.Verdicts())-1].State == hublink.StateApproved && !f.Served()) {
		time.Sleep(time.Millisecond)
	}
}

// add registers a project, with a code of the starter account.
func (w *world) add(machine, name string, prepare func(*project), templates ...string) (*project, error) {
	f := &project{Engine: fake.New(name, machine, templates...)}
	if prepare != nil {
		prepare(f)
	}
	w.projects[machine+"/"+name] = f
	ctx := context.Background()
	admin, err := w.db.UserByName(ctx, store.StarterUsername)
	if err != nil {
		return f, err
	}
	_, code, err := w.hub.CreateLinkCode(ctx, admin)
	if err != nil {
		return f, err
	}
	w.dial(f, code)
	return f, nil
}

func (w *world) seed(machine string) error {
	e, err := w.add(machine, "web", func(f *project) { f.setDirectoryOnlyTemplates("reviewer") }, "coder", "reviewer", "planner")
	if err != nil {
		return err
	}
	now := time.Now()
	coder, reviewer := newInstanceID(), newInstanceID()
	e.SetAgent(links.Agent{Name: "coder-1", ID: coder, Template: "coder", State: "running", Activity: "working", Actor: "operator",
		Status: "refactoring the parser on " + machine, Created: now})
	e.SetAgent(links.Agent{Name: "reviewer-1", ID: reviewer, Template: "reviewer", State: "exited", Activity: "stopped", Actor: "operator", Created: now})
	cpus := 0.4
	e.SetResources(
		links.Resources{AgentID: coder, AgentName: "coder-1", Runtime: "docker/runc", Memory: 4 << 30, CPUs: 2, Usage: &links.Usage{Memory: 312 << 20, CPUs: &cpus}},
		links.Resources{AgentID: reviewer, AgentName: "reviewer-1", Runtime: "docker/kata", CPUs: 1},
	)
	if err := seedFiles(e); err != nil {
		return err
	}
	other, template := "data", "analyst"
	if machine != "local" {
		other, template = "ml", "trainer"
	}
	_, err = w.add(machine, other, nil, template)
	return err
}

func (w *world) get(machine, project string) *project {
	if machine == "" {
		machine = "local"
	}
	return w.projects[machine+"/"+project]
}

type command struct {
	Op       string `json:"op"`
	Machine  string `json:"machine"` // "local" when empty
	Project  string `json:"project"`
	Agent    string `json:"agent"`
	User     string `json:"user"`
	FromUser string `json:"fromUser"` // op message-event: the user who sent it (c.User is the user it went to)
	Role     string `json:"role"`
	State    string `json:"state"`
	Text     string `json:"text"`
	Subject  string `json:"subject"`
	Kind     string `json:"kind"` // a message's (op message-event): request when empty
	// a message's (op message-event): what it is part of, and the answers it offers
	Re      string                 `json:"re"`
	Choices []string               `json:"choices"`
	Port    int                    `json:"port"`
	Waiting bool                   `json:"waiting"`
	Tasks   []links.BackgroundTask `json:"tasks"` // what an idle agent left running
	Actor   string                 `json:"actor"`
	// the template an agent is made from (op set-agent), "coder" when empty
	Template string `json:"template"`
	// an agent's commit identity (op set-agent), and whether its instructions may add a Co-authored-by: trailer
	GitName     string `json:"gitName"`
	GitEmail    string `json:"gitEmail"`
	GitCoAuthor bool   `json:"gitCoAuthor"`
	// an event of the proxy's audit trail (op audit): the agent's, to host, with a decision and a reason code
	Host     string `json:"host"`
	Decision string `json:"decision"`
	Code     string `json:"code"`
	Mode     string `json:"mode"`
	Service  string `json:"service"`
	// the requests of the connection, after its connect
	Requests []auditRequest `json:"requests"`
	// a job request (op job-request, job-event): its id, hash, fields, files and bundle
	Job           string            `json:"job"`
	Request       string            `json:"request"`
	Image         string            `json:"image"`
	Digest        string            `json:"digest"`
	Reference     string            `json:"reference"`
	Egress        string            `json:"egress"`
	Timeout       string            `json:"timeout"`
	Runtime       string            `json:"runtime"`
	Resources     config.Resources  `json:"resources"`
	Command       []string          `json:"command"`
	Files         []string          `json:"files"`
	Secrets       []string          `json:"secrets"`
	Services      []string          `json:"services"`
	Bundle        map[string]string `json:"bundle"`
	Description   string            `json:"description"`
	DeniedReason  string            `json:"denied_reason"`
	Exit          int               `json:"exit"`
	Stdout        string            `json:"stdout"`
	Stderr        string            `json:"stderr"`
	Output        string            `json:"output"`
	OutputClipped bool              `json:"output_clipped"`
	OutputHash    string            `json:"output_hash"`
	Reason        string            `json:"reason"`
	KilledBy      string            `json:"killed_by"`
	// the context window of the scripted AHP server's model (op rich-agent): on each usage report's _meta when non-zero; catalog is its
	// model catalog's maxContextWindow (200000 when omitted, 0 for none)
	Window  int  `json:"window"`
	Catalog *int `json:"catalog"`
}

// auditRequest is a request inside a terminated connection: whose credential went with it, or why none did.
type auditRequest struct {
	Path     string `json:"path"`
	Injected string `json:"injected"`
	Status   int    `json:"status"` // 200 when not given
	Code     string `json:"code"`
	Text     string `json:"text"`
}

func control(w *world, h *hub.Hub, db *store.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /control", func(rw http.ResponseWriter, r *http.Request) {
		var c command
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		ctx := r.Context()
		e := w.get(c.Machine, c.Project)
		idOf := func() string {
			reg, err := db.RegistrationByKey(ctx, e.Hello().Key)
			if err != nil {
				return ""
			}
			return reg.ID
		}
		switch c.Op {
		case "expose": // an agent starts a server and exposes it
			e.Listen(c.Agent, c.Port, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(rw, "<!doctype html><title>the demo</title><h1>the demo of %s at %s</h1>", html.EscapeString(c.Agent), html.EscapeString(r.URL.Path))
			}))
			e.Expose(c.Agent, links.Exposure{Port: c.Port, Name: c.Text, Protocol: hublink.ProtocolHTTP, Where: hublink.WhereHub, ID: "abcdefghijklmnop"})
		case "expose-local": // an agent opens a port on the project's machine
			e.Expose(c.Agent, links.Exposure{Port: c.Port, Name: c.Text, Protocol: hublink.ProtocolTCP, Where: hublink.WhereLocal, Address: "127.0.0.1:20417"})
		case "id":
			_ = json.NewEncoder(rw).Encode(idOf()) // the client went away: nothing to tell it
			return
		case "agent-id": // the id of the agent the project has now under the name c.Agent: what its page's address takes
			a, ok := agentOf(e, c.Agent)
			if !ok {
				http.Error(rw, "no agent "+c.Agent, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(rw).Encode(a.ID) // the client went away: nothing to tell it
			return
		case "down":
			e.Drop()
		case "up":
			w.dial(e, "")
		case "register": // `egzo project register`: a project that dials the hub for the first time, with the code a person gave it
			machine := orDefault(c.Machine, "local")
			f := &project{Engine: fake.New(c.Project, machine, "coder")}
			w.projects[machine+"/"+c.Project] = f
			w.dial(f, c.Code)
		case "egzo-release": // the project runs another egzo (c.Text), from its next connection: it connects again
			e.SetRelease(c.Text)
			e.Drop()
			w.dial(e, "")
		case "refuse": // the project's link dials with another protocol, and the hub refuses it (c.State "link": the link refuses the hub)
			e.Drop()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if reg, err := db.Registration(ctx, idOf()); err != nil || !reg.Online() {
					break
				}
				time.Sleep(time.Millisecond)
			}
			hello := e.Hello()
			hello.Protocol = hublink.Version + 2
			reason := hublink.HubRefuses(hublink.Version, hello.Protocol)
			if c.State == "link" {
				reason = hublink.LinkRefuses(0)
			}
			if err := w.hub.Refused(ctx, hello, reason, c.State == "link"); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
		case "verdict": // what the link was told last
			verdicts := e.Verdicts()
			_ = json.NewEncoder(rw).Encode(verdicts[len(verdicts)-1]) // the client went away: nothing to tell it
			return
		case "grant":
			users, _ := db.Users(ctx)
			granted := false
			for _, u := range users {
				if u.Username == c.User {
					if err := db.SetRole(ctx, idOf(), u.ID, rbac.Role(c.Role)); err != nil {
						http.Error(rw, err.Error(), http.StatusInternalServerError)
						return
					}
					granted = true
				}
			}
			if !granted {
				http.Error(rw, "nobody called "+c.User+" is on the hub yet", http.StatusNotFound)
				return
			}
		case "invite": // a code of an invite to the hub, as an operator would hand it over
			admin, err := db.UserByName(ctx, store.StarterUsername)
			if err != nil {
				http.Error(rw, err.Error(), http.StatusInternalServerError)
				return
			}
			_, code, err := w.hub.InviteToHub(ctx, admin, false, 0)
			if err != nil {
				http.Error(rw, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]string{"code": code}) // the client went away: nothing to tell it
			return
		case "set-agent":
			actor := addressOf(e, orDefault(c.Actor, "operator"))
			principal := ""
			if c.User != "" { // working for that user in the end: spawned by them, or by c.Actor, an agent working for them
				user, err := db.UserByName(ctx, c.User)
				if err != nil {
					http.Error(rw, err.Error(), http.StatusNotFound)
					return
				}
				principal = "user:" + user.ID
				actor = orDefault(addressOf(e, c.Actor), principal)
			}
			container := "running"
			if c.State == "stopped" {
				container = "exited"
			}
			id := newInstanceID() // the same agent keeps its id; a new one gets its own
			if a, ok := agentOf(e, c.Agent); ok {
				id = a.ID
			}
			e.SetAgent(links.Agent{Name: c.Agent, ID: id, Template: orDefault(c.Template, "coder"), State: container, Activity: orDefault(c.State, "idle"),
				Status: c.Text, Waiting: c.Waiting, BackgroundTasks: c.Tasks, Actor: actor, Principal: principal, GitName: c.GitName, GitEmail: c.GitEmail, GitCoAuthor: c.GitCoAuthor,
				Created: time.Now()})
		case "rm-agent": // the agent is removed, as `egzo agent rm` would: the hub keeps its history
			e.RemoveAgent(c.Agent)
		case "leave": // agents that are gone left data: one named c.Agent, which c.User made, with 2 commits it did not push, and nothing else
			user, err := db.UserByName(ctx, c.User)
			if err != nil {
				http.Error(rw, err.Error(), http.StatusNotFound)
				return
			}
			unpushed, committed := 2, time.Now().Add(-3*24*time.Hour)
			e.SetRemoved(links.RemovedAgent{Name: c.Agent, Template: "coder", Actor: "user:" + user.ID, Items: []links.AgentData{
				{Kind: hublink.DataHome, Name: c.Project + "_" + c.Agent + "-home"},
				{Kind: hublink.DataWorktree, Workspace: "repo", Name: c.Project + "_ws.repo.wt." + c.Agent},
				{Kind: hublink.DataBranch, Workspace: "repo", Name: "egzo/" + c.Agent, Unpushed: &unpushed, Committed: &committed}}})
		case "audit":
			a, ok := agentOf(e, c.Agent)
			if !ok {
				http.Error(rw, "no agent "+c.Agent, http.StatusNotFound)
				return
			}
			event := links.AuditEvent{Conn: connID(), Protocol: proxy.HTTPS, Kind: proxy.KindConnect, Decision: proxy.Outcome(c.Decision),
				Mode: proxy.Mode(c.Mode), AgentID: a.ID, Profile: "default", ClaimedAgentID: a.ID, Client: "10.89.3.2",
				UserAgent: "curl/8.11.1", Host: c.Host, Service: c.Service}
			if c.Code == string(proxy.CodeCredentials) { // only claimed: nothing proved who it was
				event.AgentID, event.Profile = "", ""
			}
			if c.Code != "" {
				event.Reason = &proxy.Reason{Code: proxy.Code(c.Code), Text: orDefault(c.Text, c.Code)}
			}
			event.Time = time.Now().UTC()
			events := []links.AuditEvent{event}
			for i, q := range c.Requests {
				request := event
				request.Time, request.Kind, request.Decision, request.Mode, request.Service = event.Time.Add(time.Duration(i+1)*time.Millisecond), proxy.KindRequest, proxy.OutcomeAllow, "", ""
				request.Method, request.Path, request.Status, request.Injected, request.Reason = "GET", q.Path, q.Status, q.Injected, nil
				if q.Status == 0 {
					request.Status = 200
				}
				if q.Code != "" {
					request.Reason = &proxy.Reason{Code: proxy.Code(q.Code), Text: q.Text}
				}
				events = append(events, request)
			}
			e.AddAudit(events...)
		case "sign-in": // the proxy's sign-in to a service is now in state (none, live, ended), ended for the reason text
			e.SetSignIn(c.Service, links.SignInStatus{State: c.State, Ended: c.Text})
		case "add-project":
			// state "silent": its control sidecar logs no status, as an old one does
			if _, err := w.add(orDefault(c.Machine, "local"), c.Project, func(f *project) { f.SetFeedSilent(c.State == "silent") }, "coder"); err != nil {
				http.Error(rw, err.Error(), http.StatusInternalServerError)
				return
			}
		case "unlink":
			e.Unlink()
		case "hold": // spawns, starts, stops and removals wait until release, as ones that take long do
			e.Hold()
		case "release":
			e.Release()
		case "fail-next": // the next spawn, start, stop or removal fails, saying c.State
			e.FailNext(c.State)
		case "rich-ui": // the templates of c.Text (comma separated) have an AHP mode: the spawn form offers the Rich UI for them
			published, _ := e.Published(ctx)
			published.AHP = map[string]links.AHPMode{}
			for _, t := range strings.Split(c.Text, ",") {
				published.AHP[strings.TrimSpace(t)] = links.AHPMode{Terminal: c.State != "no-terminal"}
			}
			e.SetPublished(published)
		case "rich-agent": // an agent spawned in AHP mode (a new one, or one the hub spawned), and its AHP server
			a, ok := agentOf(e, c.Agent)
			if !ok {
				a = links.Agent{Name: c.Agent, ID: newInstanceID(), Template: "coder", State: "running", Activity: "idle", Actor: addressOf(e, orDefault(c.Actor, "operator")), Created: time.Now()}
			}
			a.AHP = true
			e.SetAgent(a)
			catalog := 200000
			if c.Catalog != nil {
				catalog = *c.Catalog
			}
			server := newScriptedAHP("ses_"+c.Agent, c.Window, catalog)
			if c.State == "late" { // its server registers the main session a moment after egzo names it
				server.refuse = 2
			}
			w.ahps[orDefault(c.Machine, "local")+"/"+c.Project+"/"+c.Agent] = server
			e.ServeAHP(c.Agent, server.serve)
		case "ahp-say": // a prompt typed into the agent's terminal: its turn shows in the chat
			w.ahps[orDefault(c.Machine, "local")+"/"+c.Project+"/"+c.Agent].say(c.Text)
		case "ahp-reject": // the agent's AHP server rejects the next action a client dispatches, saying c.Text
			w.ahps[orDefault(c.Machine, "local")+"/"+c.Project+"/"+c.Agent].rejectNext(c.Text)
		case "ahp-drop": // the connections to the agent's AHP server drop, as a network that went away
			w.ahps[orDefault(c.Machine, "local")+"/"+c.Project+"/"+c.Agent].drop()
		case "ahp-message": // c.User (or c.Actor, another agent: agent:<name>) sends the agent a message (c.Subject, c.Text, id c.Code): the hub
			// hears of it from the events feed, and egzo types its line
			from, line := c.Actor, "egzo message "+c.Code+" from another agent is waiting: fetch it and decide whether it fits your work."
			if !strings.HasPrefix(from, "agent:") {
				user, err := db.UserByName(ctx, c.User)
				if err != nil {
					http.Error(rw, err.Error(), http.StatusNotFound)
					return
				}
				from, line = "user:"+user.ID, "check egzo message "+c.Code+" and handle the request for me."
			}
			e.PushEvent(links.Event{Type: "message", ID: c.Code, AgentID: idFor(e, c.Agent), AgentName: c.Agent, Actor: addressOf(e, from), To: "agent:" + idFor(e, c.Agent), Kind: "request", Subject: c.Subject, Text: c.Text})
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				if _, err := db.MessageOf(ctx, idOf(), c.Code); err == nil {
					break
				}
			}
			w.ahps[orDefault(c.Machine, "local")+"/"+c.Project+"/"+c.Agent].say(line)
		case "message-event": // the events feed carries a message (c.Code, of c.Kind) from c.Actor to c.Role (an address) or to the user c.User, with
			// c.Subject, c.Text, c.Re and c.Choices, or the resolution of one (c.State: its outcome)
			if c.State != "" {
				e.PushEvent(links.Event{Type: "resolved", ID: c.Code, AgentID: idFor(e, c.Agent), AgentName: c.Agent, Actor: addressOf(e, c.Actor), Outcome: c.State})
				break
			}
			to := addressOf(e, c.Role)
			if c.User != "" {
				user, err := db.UserByName(ctx, c.User)
				if err != nil {
					http.Error(rw, err.Error(), http.StatusNotFound)
					return
				}
				to = "user:" + user.ID
			}
			from := addressOf(e, c.Actor)
			if c.FromUser != "" {
				user, err := db.UserByName(ctx, c.FromUser)
				if err != nil {
					http.Error(rw, err.Error(), http.StatusNotFound)
					return
				}
				from = "user:" + user.ID
			}
			e.PushEvent(links.Event{Type: "message", ID: c.Code, AgentID: idFor(e, c.Agent), AgentName: c.Agent, Actor: from, To: to, Kind: orDefault(c.Kind, "request"), Subject: c.Subject,
				Text: c.Text, Re: c.Re, Choices: c.Choices})
		case "ahp-heard": // what clients sent the agent's AHP server, after the link's filter
			_ = json.NewEncoder(rw).Encode(w.ahps[orDefault(c.Machine, "local")+"/"+c.Project+"/"+c.Agent].heardLines()) // the client went away: nothing to tell it
			return
		case "job-request", "job-event":
			state := "pending"
			if c.Op == "job-event" {
				state = orDefault(c.State, "running")
			}
			template := orDefault(c.Template, "prod-deploy")
			image := orDefault(c.Image, "docker.io/library/alpine:3")
			digest := orDefault(c.Digest, "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
			reference := c.Reference
			if reference == "" {
				if ref, err := stack.ImageAtDigest(image, digest); err == nil {
					reference = ref
				}
			}
			job := links.Event{Type: "job." + state, ID: c.Job, AgentID: idFor(e, c.Agent), AgentName: c.Agent, Actor: "agent:" + idFor(e, c.Agent), Job: &hublink.JobEvent{
				Template: template, Image: image, Digest: digest, Reference: reference,
				Request: orDefault(c.Request, "the-request-hash"), Egress: orDefault(c.Egress, "prod"), Timeout: orDefault(c.Timeout, "10m"),
				Runtime: c.Runtime, Resources: c.Resources, Command: c.Command, Files: c.Files, Bundle: c.Bundle, Secrets: c.Secrets, Services: c.Services,
				State: state, Reason: c.Reason, Description: c.Description, DeniedReason: c.DeniedReason, KilledBy: c.KilledBy, Exit: c.Exit,
				Stdout: c.Stdout, Stderr: c.Stderr, Output: c.Output, OutputClipped: c.OutputClipped, OutputHash: c.OutputHash}}
			if len(job.Job.Command) == 0 {
				job.Job.Command = []string{"./deploy.sh"}
			}
			if job.Job.Runtime == "" {
				job.Job.Runtime = "kata"
			}
			if c.Op == "job-event" {
				if c.Actor != "" {
					job.Actor = addressOf(e, c.Actor)
				} else if state == "approved" || state == "denied" {
					job.Actor = "egzo"
				} else {
					job.Actor = "egzo"
				}
			}
			e.SetJob(c.Agent, c.Job, *job.Job)
			e.PushEvent(job)
		case "push-sub": // a fake browser push subscription (named by Text, default e2e): endpoint and keys for the PushManager stub
			sub, err := w.push.subscriptionJSON(c.Text)
			if err != nil {
				http.Error(rw, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(rw).Encode(sub) // the client went away: nothing to tell it
			return
		case "pushes": // what the fake push service received, decrypted with the fake subscription's key
			_ = json.NewEncoder(rw).Encode(w.push.records()) // the client went away: nothing to tell it
			return
		case "push-subscriptions": // the hub.db push subscriptions, by username
			users, _ := db.Users(ctx)
			out := []map[string]string{}
			for _, u := range users {
				subs, _ := db.PushSubscriptionsOfUser(ctx, u.ID)
				for _, s := range subs {
					out = append(out, map[string]string{"user": u.Username, "endpoint": s.Endpoint})
				}
			}
			_ = json.NewEncoder(rw).Encode(out) // the client went away: nothing to tell it
			return
		case "calls":
			_ = json.NewEncoder(rw).Encode(e.Calls()) // the client went away: nothing to tell it
			return
		case "spawns": // what each spawn asked: the starter, the task, unattended
			_ = json.NewEncoder(rw).Encode(e.Spawns()) // the client went away: nothing to tell it
			return
		default:
			http.Error(rw, "unknown op "+c.Op, 400)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// idFor is the id of the agent the project has under name, or the one it had: what the link says it by. A test names agents.
func idFor(e *project, name string) string {
	if a, ok := agentOf(e, name); ok {
		return a.ID
	}
	return fake.IDOf(name)
}

// addressOf is an address as the link says it: agent:<name>, as a test writes it, is the agent's id.
func addressOf(e *project, address string) string {
	if name, ok := strings.CutPrefix(address, "agent:"); ok {
		return "agent:" + idFor(e, name)
	}
	return address
}

func agentOf(e *project, name string) (links.Agent, bool) {
	for _, a := range e.Agents() {
		if a.Name == name {
			return a, true
		}
	}
	return links.Agent{}, false
}

// newInstanceID makes an id of the form instances have: core's is a ULID.
func newInstanceID() string {
	const letters = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	raw := make([]byte, 26)
	rand.Read(raw)
	for i, b := range raw {
		raw[i] = letters[int(b)%len(letters)]
	}
	return string(raw)
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// connID is a connection's id as the proxy makes them: 64 random bits in hex.
func connID() string {
	var raw [8]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// seedFiles gives the project a directory workspace and a git workspace with the worktree of a removed agent, served by core's own file
// server from directories of this machine.
func seedFiles(e *project) error {
	docs, err := os.MkdirTemp("", "e2e-docs-")
	if err != nil {
		return err
	}
	worktree, err := os.MkdirTemp("", "e2e-worktree-")
	if err != nil {
		return err
	}
	for path, text := range map[string]string{
		filepath.Join(docs, "notes", "plan.md"): "# The plan\n", filepath.Join(docs, "report.html"): "<script>alert(1)</script>",
		filepath.Join(worktree, "wip.txt"):       "not committed\n",
		filepath.Join(docs, "notes", "image.md"): "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR", // a PNG named .md
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
	}
	for _, served := range []struct{ workspace, instance, dir string }{{"docs", "", docs}, {"repo", "01JAB3C4D5E6F7G8H9JKMNPQRS", worktree}} { // coder-0, removed
		root, err := os.Open(served.dir)
		if err != nil {
			return err
		}
		e.ServeFiles(served.workspace, served.instance, files.Handler{Root: root})
	}
	e.SetWorkspaces(
		links.Workspace{Name: "docs", Kind: "directory", Worktrees: []links.Worktree{}},
		links.Workspace{Name: "repo", Kind: "git", Worktrees: []links.Worktree{{InstanceID: "01JAB3C4D5E6F7G8H9JKMNPQRS", Name: "coder-0", State: "removed", Actor: "operator"}},
			Remote: "https://github.com/egzo-ai/egzo.git", Branch: "main"},
	)
	return nil
}
