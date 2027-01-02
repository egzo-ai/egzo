// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/volume"

	"github.com/egzo-ai/egzo/internal/config"
	controlabout "github.com/egzo-ai/egzo/internal/control/about"
	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/files"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/harness"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/portforward"
	"github.com/egzo-ai/egzo/internal/stack"
)

// The types of the protocol, by the names this package has always used for them.
type (
	ErrNoProject = hublink.ErrNoProject
	Project      = hublink.Project
	Published    = hublink.Published
	Service      = hublink.Service
	Agent        = hublink.Agent
	AuditEvent   = hublink.AuditEvent
	StatusLine   = hublink.StatusLine
	AgentStatus  = hublink.AgentStatus
	Event        = hublink.Event
	JobEvent     = hublink.JobEvent
	Terminal     = hublink.Terminal
)

// Engine does what a hub asks of a project, on a Docker-compatible API, built on core's packages: what the CLI does, minus
// everything that reads a file of the host.
type Engine struct {
	client *engine.Client

	// controlCall and proxyCall, when set by a test, stand in for stack's requests to the sidecars; cleanupJobCall stands in
	// for removing a job's container and network; spawnCall stands in for a spawn.
	controlCall      func(ctx context.Context, project, method, path string, body []byte) ([]byte, error)
	proxyCall        func(ctx context.Context, project, method, path string, body []byte) ([]byte, error)
	cleanupJobCall   func(ctx context.Context, project, job string) error
	runJobCall       func(ctx context.Context, run stack.JobRun, out io.Writer) (stack.JobOutcome, error)
	jobPublishedCall func(ctx context.Context, project string) (stack.Published, error)
	spawnCall        func(ctx context.Context, project string, s hublink.SpawnRequest, progress func(string)) (string, error)

	// approved is the request hash the hub's decision named, by project and job: control is not trusted for it when the
	// link starts the run, and the proxy may have restarted and lost its credential binding.
	approvedMu sync.Mutex
	approved   map[string]string

	mu     sync.Mutex
	abouts map[string]about  // what each control sidecar said of itself, by container id
	images map[string]string // the release that built each agent's image, by image id: an image does not change
	limits map[string]limits // each agent's runtime and limits, by container id: a container's do not change

	healers map[string]*relayHealer // by project, made on first use
}

// about is what a control sidecar answered to /v1/about: ErrNoAbout is an answer, another error is not and is asked again.
type about struct {
	about controlabout.About
	told  bool
}

// NewEngine wraps an open core engine client.
func NewEngine(c *engine.Client) *Engine {
	return &Engine{client: c, abouts: map[string]about{}, images: map[string]string{}, limits: map[string]limits{}}
}

// Close closes the engine connection.
func (d *Engine) Close() error { return d.client.Close() }

// Client is the underlying connection, for the caller that opened it.
func (d *Engine) Client() *engine.Client { return d.client }

const (
	kindAgent   = "agent"
	kindControl = "control"
	kindProxy   = "proxy"
)

func (d *Engine) Projects(ctx context.Context) ([]Project, error) {
	list, err := d.client.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", engine.LabelProject))})
	if err != nil {
		return nil, err
	}
	byName := map[string]*Project{}
	project := func(name string) *Project {
		if byName[name] == nil {
			byName[name] = &Project{Name: name}
		}
		return byName[name]
	}
	for _, item := range list {
		id, err := engine.IdentityOf(item.Labels)
		if err != nil {
			// a project egzo could make is told; a container that names none is nobody's
			if name := item.Labels[engine.LabelProject]; names.Project(name) {
				p := project(name)
				p.Ignored = append(p.Ignored, fmt.Sprintf("container %s: %v", containerName(item), err))
			}
			continue
		}
		if id.Kind == "lock" {
			continue
		}
		p := project(id.Project)
		if p.Dir == "" {
			p.Dir, p.CreatedBy = id.ProjectDir, id.CreatedBy
		}
		switch id.Kind {
		case kindAgent:
			git := engine.GitIdentityOf(item.Labels)
			agent := Agent{
				Name: id.Instance, ID: id.InstanceID, Template: id.Service, State: item.State,
				Actor: id.Actor, Created: time.Unix(item.Created, 0), Activity: activityOf(item.State),
				TemplateHash: id.TemplateHash, AHP: item.Labels[engine.LabelAgentAHP] == "1",
			}
			if git != nil {
				agent.GitName, agent.GitEmail, agent.GitCoAuthor = git.Name, git.Email, git.CoAuthor
			}
			p.Agents = append(p.Agents, agent)
		case kindControl, kindProxy:
			p.Services = append(p.Services, Service{Name: id.Kind, State: item.State, Health: healthOf(item.Status), ID: item.ID})
		}
	}
	projects := make([]Project, 0, len(byName))
	for _, p := range byName {
		if len(p.Agents) == 0 && len(p.Services) == 0 {
			continue // only containers that are not egzo's claim it
		}
		p.Up = sidecarsRunning(p.Services)
		sort.Slice(p.Agents, func(i, j int) bool { return p.Agents[i].Name < p.Agents[j].Name })
		projects = append(projects, *p)
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })
	return projects, nil
}

func containerName(item container.Summary) string {
	if len(item.Names) > 0 {
		return strings.TrimPrefix(item.Names[0], "/")
	}
	return item.ID
}

func sidecarsRunning(services []Service) bool {
	running := map[string]bool{}
	for _, s := range services {
		running[s.Name] = s.State == "running"
	}
	return running[kindControl] && running[kindProxy]
}

// activityOf is what a container's state says of what its agent is doing: stopped when it is not running, and nothing more. A
// list of containers cannot say what a running agent is doing; the status feed does.
func activityOf(state string) string {
	if state != "running" {
		return "stopped"
	}
	return ""
}

// healthOf reads a container's health from the status text of a container listing ("Up 5 minutes (healthy)").
func healthOf(status string) string {
	switch {
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return ""
}

// Project reads one project from the engine's containers and volumes. It runs no command in the control sidecar: the templates
// come from Published and what the agents are doing from FollowStatus.
func (d *Engine) Project(ctx context.Context, name string) (Project, error) {
	observed, err := stack.Observe(ctx, d.client, name)
	if err != nil {
		return Project{}, err
	}
	project, err := projectOf(name, observed)
	if err != nil {
		return project, err
	}
	releases := d.imageReleases(ctx, observed)
	for i, a := range project.Agents {
		project.Agents[i].ImageRelease = releases[a.Name]
	}
	for i, s := range project.Services {
		if s.Name == kindControl && s.State == "running" && s.ID != "" {
			project.Services[i] = d.withAbout(ctx, name, s)
		}
	}
	return project, nil
}

// withAbout adds what a control sidecar says of itself, asked once per container.
func (d *Engine) withAbout(ctx context.Context, project string, s Service) Service {
	d.mu.Lock()
	known, ok := d.abouts[s.ID]
	d.mu.Unlock()
	if !ok {
		answer, err := stack.ControlAbout(ctx, d.client, project)
		switch {
		case err == nil:
			known = about{about: answer, told: true}
		case errors.Is(err, stack.ErrNoAbout):
			known = about{}
		default:
			return s // not asked: it is asked again at the next reading
		}
		d.mu.Lock()
		if len(d.abouts) > 16 {
			clear(d.abouts) // sidecars made again leave theirs behind
		}
		d.abouts[s.ID] = known
		d.mu.Unlock()
	}
	s.Asked, s.Told, s.Release, s.Core = true, known.told, known.about.Release, known.about.Core
	return s
}

// imageReleases is stack.ImageReleases, with what each image said kept: an image of an id does not change.
func (d *Engine) imageReleases(ctx context.Context, observed stack.Observed) map[string]string {
	releases := map[string]string{}
	for _, r := range observed.Resources {
		if r.Type != "container" || r.Kind != kindAgent || r.ImageID == "" {
			continue
		}
		d.mu.Lock()
		release, ok := d.images[r.ImageID]
		d.mu.Unlock()
		if !ok {
			release = stack.ImageReleases(ctx, d.client, stack.Observed{Resources: []stack.Resource{r}})[r.Instance]
			d.mu.Lock()
			if len(d.images) > 256 {
				clear(d.images)
			}
			d.images[r.ImageID] = release
			d.mu.Unlock()
		}
		if release != "" {
			releases[r.Instance] = release
		}
	}
	return releases
}

func projectOf(name string, observed stack.Observed) (Project, error) {
	project := Project{Name: name, Ignored: observed.Ignored}
	rows := stack.Rows(observed, nil, nil)
	hashes, ids, ahps, principals, gits := map[string]string{}, map[string]string{}, map[string]bool{}, map[string]string{}, map[string]*gitident.Identity{}
	for _, r := range observed.Resources {
		if r.Type != "container" {
			continue
		}
		if project.Dir == "" {
			project.Dir, project.CreatedBy = r.ProjectDir, ""
		}
		switch r.Kind {
		case kindAgent:
			hashes[r.Instance] = r.TemplateHash
			ahps[r.Instance] = r.AHP
			principals[r.Instance] = r.Principal
			gits[r.Instance] = r.GitIdentity
		case kindControl, kindProxy:
			ids[r.Kind] = r.ID
		}
	}
	if len(rows) == 0 {
		return Project{}, ErrNoProject{Name: name}
	}
	for _, row := range rows {
		switch row.Kind {
		case kindAgent:
			agent := Agent{
				Name: row.Name, ID: row.ID, Template: row.Service, State: row.State, Health: row.Health, Activity: activityOf(row.State),
				Actor: row.Actor, Principal: principals[row.Name], Created: row.Created, TemplateHash: hashes[row.Name], AHP: ahps[row.Name],
			}
			if git := gits[row.Name]; git != nil {
				agent.GitName, agent.GitEmail, agent.GitCoAuthor = git.Name, git.Email, git.CoAuthor
			}
			project.Agents = append(project.Agents, agent)
		case kindControl, kindProxy:
			project.Services = append(project.Services, Service{Name: row.Kind, State: row.State, Health: row.Health, ID: ids[row.Kind]})
		}
	}
	project.Up = sidecarsRunning(project.Services)
	sort.Slice(project.Agents, func(i, j int) bool { return project.Agents[i].Name < project.Agents[j].Name })
	return project, nil
}

// Published asks the control sidecar for the templates it holds, which runs a command in it.
func (d *Engine) Published(ctx context.Context, project string) (Published, error) {
	published, err := stack.ReadPublished(ctx, d.client, project)
	if err != nil {
		return Published{}, err
	}
	out := Published{Templates: make(map[string]string, len(published.Templates)), Spec: published.Spec}
	for name, template := range published.Templates {
		out.Templates[name] = template.Hash
		if mode, ok := harness.AHPModeOf(template.Agent.Harness); ok {
			if out.AHP == nil {
				out.AHP = map[string]hublink.AHPMode{}
			}
			out.AHP[name] = hublink.AHPMode{Terminal: mode.Terminal}
		}
	}
	return out, nil
}

// instance finds an agent's container by its instance id.
func (d *Engine) instance(ctx context.Context, project, id string) (stack.Observed, *stack.Resource, error) {
	observed, err := stack.Observe(ctx, d.client, project)
	if err != nil {
		return observed, nil, err
	}
	for i := range observed.Resources {
		r := &observed.Resources[i]
		if r.Type == "container" && r.Kind == kindAgent && r.InstanceID == id {
			return observed, r, nil
		}
	}
	return observed, nil, fmt.Errorf("no agent %s in project %q", id, project)
}

// Spawn is a spawn the hub asks for, as the operator or one of its users: an agent's spawn comes from the control sidecar (Operate).
func (d *Engine) Spawn(ctx context.Context, project string, s hublink.SpawnRequest, progress func(string)) (string, error) {
	if d.spawnCall != nil {
		return d.spawnCall(ctx, project, s, progress)
	}
	if strings.HasPrefix(s.Actor, "agent:") {
		return "", fmt.Errorf("the hub spawns as the operator or one of its users, not as %q", s.Actor)
	}
	var git *gitident.Identity
	if s.GitName != "" || s.GitEmail != "" {
		git = &gitident.Identity{Name: s.GitName, Email: s.GitEmail, CoAuthor: s.GitCoAuthor}
	}
	return d.spawn(ctx, project, stack.SpawnRequest{Template: s.Template, Name: s.Name, Actor: s.Actor, StarterName: s.StarterName, Task: s.Task,
		Unattended: s.Unattended, AHP: s.AHP, GitIdentity: git, Reuse: s.Reuse}, progress)
}

func (d *Engine) spawn(ctx context.Context, project string, request stack.SpawnRequest, progress func(string)) (string, error) {
	spawned, err := d.spawnResult(ctx, project, request, progress)
	return spawned.Name, err
}

// lock takes the project's lock, for a change to its containers and volumes, and reads what is published.
func (d *Engine) lock(ctx context.Context, project string, progress func(string)) (stack.Published, func(), error) {
	published, err := stack.ReadPublished(ctx, d.client, project)
	if err != nil {
		return stack.Published{}, nil, err
	}
	release, err := stack.LockWaitWithProgress(ctx, d.client, project, published.Image, 30*time.Second, progress)
	if err != nil {
		return stack.Published{}, nil, err
	}
	return published, func() {
		if err := release(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: the project lock was not released: %v\n", err)
		}
	}, nil
}

func (d *Engine) spawnResult(ctx context.Context, project string, request stack.SpawnRequest, progress func(string)) (stack.Spawned, error) {
	_, release, err := d.lock(ctx, project, progress)
	if err != nil {
		return stack.Spawned{}, err
	}
	defer release()
	return stack.Spawn(ctx, d.client, project, "", request, &steps{progress: progress})
}

func (d *Engine) Start(ctx context.Context, project, agent string) error {
	_, target, err := d.instance(ctx, project, agent)
	if err != nil {
		return err
	}
	if published, err := stack.ReadPublished(ctx, d.client, project); err == nil {
		view := published.AsProject(nil)
		if template, ok := view.Agents[target.Service]; ok {
			env := stack.PrepEnv{Image: published.Image, User: published.User}
			if err := stack.EnsureDirectoryVolumes(ctx, d.client, env, view, published.Dir, stack.DirectoryWorkspacesOf(view, template)...); err != nil {
				return err
			}
		}
		// after a restart of the host, the registrations of its disk volumes (runtime disk:) are gone
		observed, err := stack.Observe(ctx, d.client, project)
		if err != nil {
			return err
		}
		env := stack.PrepEnv{Image: published.Image, User: published.User}
		if err := stack.RegisterDisks(ctx, d.client, env, observed, project, published.Dir, []string{target.Instance}, io.Discard); err != nil {
			return err
		}
	}
	return d.client.API.ContainerStart(ctx, target.ID, container.StartOptions{})
}

func (d *Engine) Stop(ctx context.Context, project, agent string) error {
	_, target, err := d.instance(ctx, project, agent)
	if err != nil {
		return err
	}
	timeout := 5
	return d.client.API.ContainerStop(ctx, target.ID, container.StopOptions{Timeout: &timeout})
}

func (d *Engine) Remove(ctx context.Context, project, agent string, keepData bool, progress func(string)) error {
	published, release, err := d.lock(ctx, project, progress)
	if err != nil {
		return err
	}
	defer release()
	observed, target, err := d.instance(ctx, project, agent)
	if err != nil {
		return err
	}
	env := stack.PrepEnv{Image: published.Image, User: published.User}
	_, err = stack.RemoveInstances(ctx, d.client, observed, env, project, published.Dir, []string{target.Instance}, stack.RemoveOptions{Force: true, KeepData: keepData}, &steps{progress: progress})
	return err
}

// Removed lists the agents that are gone and left data.
func (d *Engine) Removed(ctx context.Context, project string) ([]hublink.RemovedAgent, error) {
	published, err := stack.ReadPublished(ctx, d.client, project)
	if err != nil {
		return nil, err
	}
	observed, err := stack.Observe(ctx, d.client, project)
	if err != nil {
		return nil, err
	}
	found, err := stack.FindRemoved(ctx, d.client, stack.PrepEnv{Image: published.Image, User: published.User}, observed, project, published.Dir)
	if err != nil {
		return nil, err
	}
	removed := make([]hublink.RemovedAgent, 0, len(found))
	for _, left := range found {
		agent := hublink.RemovedAgent{Name: left.Name, Template: left.Template, Actor: left.Actor}
		for _, item := range left.Items {
			agent.Items = append(agent.Items, hublink.AgentData(item))
		}
		removed = append(removed, agent)
	}
	return removed, nil
}

// Prune deletes what the agent that had this name left. It fails for a name an agent has now, or that has nothing left.
func (d *Engine) Prune(ctx context.Context, project, name string, progress func(string)) error {
	if !names.Instance(name) {
		return fmt.Errorf("%q is no agent's name", name)
	}
	published, release, err := d.lock(ctx, project, progress)
	if err != nil {
		return err
	}
	defer release()
	observed, err := stack.Observe(ctx, d.client, project)
	if err != nil {
		return err
	}
	if _, ok := observed.Instance(name); ok {
		return fmt.Errorf("there is an agent %q now: its data is in use", name)
	}
	env := stack.PrepEnv{Image: published.Image, User: published.User}
	_, err = stack.RemoveInstances(ctx, d.client, observed, env, project, published.Dir, []string{name}, stack.RemoveOptions{}, &steps{progress: progress})
	return err
}

// steps hands what core prints as it goes, a line per step, to progress.
type steps struct {
	mu       sync.Mutex
	progress func(string)
	partial  []byte
}

func (s *steps) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.partial = append(s.partial, p...)
	for {
		i := bytes.IndexByte(s.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		if line := strings.TrimSpace(string(s.partial[:i])); line != "" {
			s.progress(line)
		}
		s.partial = s.partial[i+1:]
	}
}

// Attachable says why an agent has no terminal to attach to, if it has none.
func (d *Engine) Attachable(ctx context.Context, project, agent string) error {
	_, err := d.runningInstance(ctx, project, agent)
	return err
}

func (d *Engine) runningInstance(ctx context.Context, project, agent string) (*stack.Resource, error) {
	_, target, err := d.instance(ctx, project, agent)
	if err != nil {
		return nil, err
	}
	if target.State != "running" {
		return nil, fmt.Errorf("agent %s is %s", agent, target.State)
	}
	return target, nil
}

// AHPAvailable says whether the verb ahp can reach an agent: it runs, and it was spawned in AHP mode.
func (d *Engine) AHPAvailable(ctx context.Context, project, agent string) error {
	target, err := d.runningInstance(ctx, project, agent)
	if err != nil {
		return err
	}
	if !target.AHP {
		return fmt.Errorf("agent %s was not spawned in AHP mode", agent)
	}
	return nil
}

// AHP runs `egzo agent ahp` in the agent's container: its AHP server's messages, a line each, on in and out.
func (d *Engine) AHP(ctx context.Context, project, agent string, in io.Reader, out, said io.Writer) error {
	target, err := d.runningInstance(ctx, project, agent)
	if err != nil {
		return err
	}
	if !target.AHP {
		return fmt.Errorf("agent %s was not spawned in AHP mode", agent)
	}
	code, err := d.client.ExecStream(ctx, target.ID, []string{"egzo", "agent", "ahp"}, engine.Stream{In: in, Out: out, Err: said}, nil)
	if err == nil && code != 0 {
		return fmt.Errorf("egzo agent ahp ended with code %d", code)
	}
	return err
}

// Attach runs `egzo agent attach` in the agent's container on a terminal, as `egzo attach` does.
func (d *Engine) Attach(ctx context.Context, project, agent string, term Terminal) error {
	target, err := d.runningInstance(ctx, project, agent)
	if err != nil {
		return err
	}
	command := []string{"egzo", "agent", "attach", "--detach-keys", "ctrl-]"}
	size := term.Size
	resized := make(chan struct{}, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case s, ok := <-term.Resize:
				if !ok {
					return
				}
				size = s
				select {
				case resized <- struct{}{}:
				default:
				}
			case <-stop:
				return
			}
		}
	}()
	code, err := d.client.ExecStream(ctx, target.ID, command, engine.Stream{
		In: term.In, Out: term.Out, Err: term.Out, TTY: true,
		Size: func() (uint, uint) { return size.Cols, size.Rows },
	}, resized)
	if err != nil {
		return err
	}
	if code != 0 && code != 130 {
		return fmt.Errorf("attach ended with code %d", code)
	}
	return nil
}

// Forward runs `egzo agent forward` in the agent's container for one connection. It finds the container with one question to the engine: it
// runs for every connection a browser opens, so stack.Observe, a round trip per container, is too much.
func (d *Engine) Forward(ctx context.Context, project, agent string, port int, closeOnEOF bool, in io.Reader, out, said io.Writer) error {
	list, err := d.client.API.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindAgent),
		filters.Arg("label", engine.LabelInstanceID+"="+agent), filters.Arg("status", "running"))})
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return fmt.Errorf("agent %s is not running", agent)
	}
	code, err := d.client.ExecStream(ctx, list[0].ID, portforward.AnnouncedCommand(port, closeOnEOF), engine.Stream{In: in, Out: out, Err: said}, nil)
	if err == nil && code != 0 {
		return fmt.Errorf("the forward ended with code %d", code)
	}
	return err
}

// noisy are the event types that are not worth a person's time.
var noisy = map[string]bool{"state": true}

// withText are the types whose text is shown: what the agent says about itself. The text of a message is only in the events feed,
// which the hub keeps as the project's record of who asked what. The text of an agent's spawn is the template.
var withText = map[string]bool{"status": true, "activity": true, "exposed": true, "unexposed": true, "agent.spawn": true,
	"job.request": true, "job.approved": true, "job.denied": true, "job.cancelled": true,
	"job.running": true, "job.done": true, "job.killed": true}

func (d *Engine) Events(ctx context.Context, project, agent string, limit int) ([]Event, error) {
	path := "/v1/events"
	if agent != "" {
		path += "?agent=" + url.QueryEscape(agent)
	}
	data, err := stack.ControlRequest(ctx, d.client, project, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	return ParseEvents(data, limit), nil
}

// ParseEvents reads the control sidecar's JSON lines: the last limit events that are worth showing, oldest first. No message
// text is in them: they are what the web UI shows.
func ParseEvents(data []byte, limit int) []Event {
	var events []Event
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for scanner.Scan() {
		if event, _, ok := parseEvent(scanner.Bytes(), false); ok {
			events = append(events, event)
		}
	}
	if limit > 0 && len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events
}

// parseEvent reads one line of the control sidecar's event stream. seq is the line's sequence number, also for an event that is not
// worth showing (ok false). messageTexts keeps what a message says, its subject, text and choices: what the hub records and relays.
func parseEvent(line []byte, messageTexts bool) (event Event, seq int, ok bool) {
	var raw struct {
		Seq       int             `json:"seq"`
		Time      time.Time       `json:"time"`
		Type      string          `json:"type"`
		AgentID   string          `json:"agent_id"`
		AgentName string          `json:"agent_name"`
		Actor     string          `json:"actor"`
		ID        string          `json:"id"`
		Text      string          `json:"text"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		var bare struct {
			Seq int `json:"seq"`
		}
		_ = json.Unmarshal(line, &bare)
		return Event{}, bare.Seq, false
	}
	if noisy[raw.Type] {
		return Event{}, raw.Seq, false
	}
	var data struct {
		To      string   `json:"to"`
		Kind    string   `json:"kind"`
		Subject string   `json:"subject"`
		Re      string   `json:"re"`
		Outcome string   `json:"outcome"`
		Choices []string `json:"choices"`
	}
	if len(raw.Data) > 0 {
		_ = json.Unmarshal(raw.Data, &data)
	}
	event = Event{Seq: raw.Seq, Time: raw.Time, Type: raw.Type, AgentID: raw.AgentID, AgentName: raw.AgentName, Actor: raw.Actor, ID: raw.ID, Outcome: data.Outcome}
	if raw.Type == "message" {
		event.To, event.Kind, event.Re = data.To, data.Kind, data.Re
	}
	if strings.HasPrefix(raw.Type, "job.") {
		var job JobEvent
		if len(raw.Data) > 0 && json.Unmarshal(raw.Data, &job) == nil {
			event.Job = &job
		}
	}
	switch {
	case withText[raw.Type]:
		event.Text = raw.Text
	case raw.Type == "message" && messageTexts:
		// the subject and the choices are words of the sender too: they go with the text
		event.Subject, event.Text, event.Choices = data.Subject, raw.Text, data.Choices
	}
	return event, raw.Seq, true
}

func isUser(address string) bool { return strings.HasPrefix(address, "user:") }

// followControl follows one JSON-line stream of the control sidecar, calling line for each line read. It returns nil when ctx
// ends, ErrStreamEnded when the stream ends on its own, and otherwise why it failed.
func (d *Engine) followControl(ctx context.Context, project, path string, line func([]byte)) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := stack.ControlStream(ctx, d.client, project, "GET", path, writer, io.Discard)
		writer.CloseWithError(err)
		done <- err
	}()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), maxLogLine)
	for scanner.Scan() {
		line(scanner.Bytes())
	}
	reader.CloseWithError(io.EOF) // the stream may still be writing a line too long to read: let it end
	err := <-done
	if ctx.Err() != nil {
		return nil
	}
	if err == nil {
		err = scanner.Err()
	}
	if err == nil {
		return hublink.ErrStreamEnded
	}
	return err
}

// FollowEvents follows the control sidecar's event stream from the events after seq, or from the next one when seq is negative, with
// what every message says. on gets each event worth showing; seen, every sequence number read, so that
// following again starts past those too. From the next one, the first event is Type "start", whose Seq says where that is (0 for an
// empty log): following again from there misses nothing that came in between.
func (d *Engine) FollowEvents(ctx context.Context, project string, after int, on func(Event), seen func(int)) error {
	return d.followControl(ctx, project, fmt.Sprintf("/v1/events?after=%d&follow=1", after), func(line []byte) {
		var start struct {
			Type string `json:"type"`
			Seq  int    `json:"seq"`
		}
		if json.Unmarshal(line, &start) == nil && start.Type == "start" {
			on(Event{Type: "start", Seq: start.Seq})
			seen(start.Seq)
			return
		}
		event, seq, ok := parseEvent(line, true)
		if ok {
			on(event)
		}
		if seq > 0 {
			seen(seq)
		}
	})
}

// Send is a message from one of the hub's users to an agent. The hub speaks for its users and no one else, and every message it
// sends has a key, the chat platform's id for it, so that a retry is the same message.
func (d *Engine) Send(ctx context.Context, project, agent, actor, subject, text, key string, interrupt bool) (hublink.Sent, error) {
	if !isUser(actor) {
		return hublink.Sent{}, fmt.Errorf("the hub sends as one of its users, user:<id>, not as %q", actor)
	}
	if key == "" {
		return hublink.Sent{}, errors.New("a message from the hub needs a key: without one a retry is sent twice")
	}
	body, _ := json.Marshal(map[string]any{"to": "agent:" + agent, "from": actor, "subject": subject, "text": text, "key": key, "interrupt": interrupt})
	data, err := stack.ControlRequest(ctx, d.client, project, "POST", "/v1/messages", body)
	if err != nil {
		return hublink.Sent{}, err
	}
	var sent struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &sent); err != nil || sent.ID == "" {
		return hublink.Sent{}, fmt.Errorf("the control sidecar said %q", strings.TrimSpace(string(data)))
	}
	return hublink.Sent{ID: sent.ID}, nil
}

// Resolve is one of the hub's users answering a question, or closing a request, addressed to them. key makes it idempotent.
func (d *Engine) Resolve(ctx context.Context, project, message, actor, text, outcome, key string) (hublink.Resolved, error) {
	if !isUser(actor) {
		return hublink.Resolved{}, fmt.Errorf("the hub answers as one of its users, user:<id>, not as %q", actor)
	}
	if outcome == "" {
		outcome = "done"
	}
	body, _ := json.Marshal(map[string]string{"actor": actor, "text": text, "outcome": outcome, "key": key})
	out, err := stack.ControlRequest(ctx, d.client, project, "POST", "/v1/messages/"+url.PathEscape(message)+"/resolve", body)
	if err != nil {
		return hublink.Resolved{}, err
	}
	var resolved struct {
		ID      string `json:"id"`
		Already bool   `json:"already"`
	}
	if err := json.Unmarshal(out, &resolved); err != nil {
		return hublink.Resolved{}, fmt.Errorf("control sidecar: an answer to resolve that is not readable: %w", err)
	}
	return hublink.Resolved{ID: resolved.ID, Already: resolved.Already}, nil
}

// Archive is one of the hub's users archiving a message an agent sent them, without answering it or notifying the agent.
func (d *Engine) Archive(ctx context.Context, project, message, actor string) error {
	if !isUser(actor) {
		return fmt.Errorf("the hub archives as one of its users, user:<id>, not as %q", actor)
	}
	body, _ := json.Marshal(map[string]string{"actor": actor})
	_, err := stack.ControlRequest(ctx, d.client, project, "POST", "/v1/messages/"+url.PathEscape(message)+"/archive", body)
	if archiveDone(err) {
		return nil
	}
	return err
}

// archiveDone reports whether control refused an archive in a way that means there is nothing left to archive: the message is gone
// (compacted, or from a recreated control volume), or it is not addressed to that actor. A route absent from an older control sidecar
// also answers 404, with another message, and is not this: the archive stays queued until `egzo project up` updates it.
func archiveDone(err error) bool {
	var sidecar *stack.SidecarError
	if !errors.As(err, &sidecar) {
		return false
	}
	switch sidecar.Status {
	case http.StatusNotFound:
		return strings.Contains(sidecar.Message, "no such message")
	case http.StatusBadRequest:
		return strings.Contains(sidecar.Message, "only it can archive it")
	}
	return false
}

// People is what the hub knows now of the users who started the project's agents. Only user:<id>, the hub's own.
func (d *Engine) People(ctx context.Context, project string, people map[string]hublink.Person) error {
	body := map[string]map[string]string{}
	for id, p := range people {
		if !isUser(id) {
			return fmt.Errorf("the hub speaks of its users, user:<id>, not of %q", id)
		}
		body[id] = map[string]string{"name": p.Name}
	}
	data, _ := json.Marshal(body)
	_, err := stack.ControlRequest(ctx, d.client, project, "PUT", "/v1/people", data)
	return err
}

// Undelivered is the hub saying that an agent's message to one of its users did not reach them: the agent is told why.
func (d *Engine) Undelivered(ctx context.Context, project, message, reason string) error {
	body, _ := json.Marshal(map[string]string{"reason": reason})
	_, err := stack.ControlRequest(ctx, d.client, project, "POST", "/v1/messages/"+url.PathEscape(message)+"/undelivered", body)
	return err
}

func (d *Engine) Logs(ctx context.Context, project, name string, tail int) (string, error) {
	observed, err := stack.Observe(ctx, d.client, project)
	if err != nil {
		return "", err
	}
	var target *stack.Resource
	for i := range observed.Resources {
		r := &observed.Resources[i]
		if r.Type != "container" {
			continue
		}
		if r.InstanceID == name || r.Kind == name && r.Instance == "" {
			target = r
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("no container %q in project %q", name, project)
	}
	reader, err := d.client.API.ContainerLogs(ctx, target.ID, container.LogsOptions{ShowStdout: true, ShowStderr: true, Tail: fmt.Sprint(tail)})
	if err != nil {
		return "", err
	}
	defer func() { _ = reader.Close() }() // read only
	var out bytes.Buffer
	if _, err := engine.Demux(&out, &out, io.LimitReader(reader, 4<<20)); err != nil && !errors.Is(err, io.EOF) {
		// a container with a terminal logs one raw stream
		return "", err
	}
	return tailThatFits(out.String()), nil
}

// tailThatFits keeps the end of a log, at a line's start, that is at most maxResult as JSON. A log can grow six times over, when it is
// all escape sequences.
func tailThatFits(text string) string {
	for {
		encoded, err := json.Marshal(text)
		if err != nil || len(encoded) <= maxResult {
			return text
		}
		text = text[len(text)-len(text)*maxResult/len(encoded)*9/10:]
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
}

// SetPreviewTemplate hands the control sidecar what the hub said a preview's address is. Empty clears it.
func (d *Engine) SetPreviewTemplate(ctx context.Context, project, template string) error {
	return stack.SetPreviewTemplate(ctx, d.client, project, template)
}

// Spec returns the resolved snapshot the latest `up` stored on the control volume, or recorded as current when it was stored already:
// references to secrets, never their values.
func (d *Engine) Spec(ctx context.Context, project string) ([]byte, error) {
	current, err := stack.ControlRequest(ctx, d.client, project, "GET", "/v1/specs/current", nil)
	if err != nil {
		return nil, err
	}
	hash := strings.TrimSpace(string(current))
	if hash == "" {
		return nil, errors.New("the project has stored no spec snapshot yet: run `egzo project up`")
	}
	return stack.ControlRequest(ctx, d.client, project, "GET", "/v1/specs/"+hash, nil)
}

// Workspaces lists the project's workspace volumes, from their labels: a directory's volume, a git workspace's base clone and the
// worktrees of its instances, each with the state of its instance. A clone has no volume: it lives in the instance's home, and its
// row comes from the agent's container and the workspace's layout. It reads no file.
func (d *Engine) Workspaces(ctx context.Context, project string) ([]hublink.Workspace, error) {
	volumes, err := d.client.API.VolumeList(ctx, volume.ListOptions{Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"=workspace"))})
	if err != nil {
		return nil, err
	}
	agents, err := d.client.API.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindAgent))})
	if err != nil {
		return nil, err
	}
	states, ids := map[string]string{}, map[string]string{}
	for _, a := range agents {
		state := hublink.WorktreeStopped
		if a.State == "running" {
			state = hublink.WorktreeRunning
		}
		name := a.Labels[engine.LabelInstance]
		states[name] = state
		ids[name] = a.Labels[engine.LabelInstanceID]
	}
	byName := map[string]*hublink.Workspace{}
	for _, v := range volumes.Volumes {
		id, err := engine.IdentityOf(v.Labels)
		if err != nil || id.Project != project || id.Workspace == "" {
			continue
		}
		ws := byName[id.Workspace]
		if ws == nil {
			ws = &hublink.Workspace{Name: id.Workspace, Kind: hublink.WorkspaceDirectory, Worktrees: []hublink.Worktree{}}
			byName[id.Workspace] = ws
		}
		switch {
		case id.Instance != "":
			ws.Kind = hublink.WorkspaceGit
			state, ok := states[id.Instance]
			if !ok {
				state = hublink.WorktreeRemoved
			}
			instanceID := ids[id.Instance]
			if instanceID == "" {
				instanceID = id.InstanceID
			}
			ws.Worktrees = append(ws.Worktrees, hublink.Worktree{InstanceID: instanceID, Name: id.Instance, State: state, Actor: id.Actor})
		case v.Name == stack.BaseVolume(project, id.Workspace):
			ws.Kind = hublink.WorkspaceGit
		}
	}
	remotes := d.remotes(ctx, project)
	// A clone has no volume to be found by: it is a directory in its instance's home. The agents' labels say which of their
	// workspaces they have, and the layout says which of those are clones.
	for _, a := range agents {
		instance := a.Labels[engine.LabelInstance]
		instanceID := a.Labels[engine.LabelInstanceID]
		for _, name := range strings.Split(a.Labels[engine.LabelAgentWorkspaces], ",") {
			git, ok := remotes[name]
			if instance == "" || instanceID == "" || name == "" || !ok || !git.Clone() {
				continue
			}
			ws := byName[name]
			if ws == nil {
				ws = &hublink.Workspace{Name: name, Kind: hublink.WorkspaceGit, Worktrees: []hublink.Worktree{}}
				byName[name] = ws
			}
			ws.Kind = hublink.WorkspaceGit
			if slices.ContainsFunc(ws.Worktrees, func(t hublink.Worktree) bool { return t.InstanceID == instanceID }) {
				continue
			}
			ws.Worktrees = append(ws.Worktrees, hublink.Worktree{InstanceID: instanceID, Name: instance, State: states[instance], Actor: a.Labels[engine.LabelActor], Clone: true})
		}
	}
	// An external engine volume or a directory of the host is named by the published templates, not by labels: a workspace with volume: is a
	// directory the Files page opens read-only, like any shared directory.
	if published, err := stack.ReadPublished(ctx, d.client, project); err == nil {
		for _, template := range published.Templates {
			for name, ws := range template.Workspaces {
				if ws.Volume != "" {
					if _, ok := byName[name]; !ok {
						byName[name] = &hublink.Workspace{Name: name, Kind: hublink.WorkspaceDirectory, Worktrees: []hublink.Worktree{}}
					}
				}
			}
		}
	}
	list := make([]hublink.Workspace, 0, len(byName))
	for _, ws := range byName {
		sort.Slice(ws.Worktrees, func(i, j int) bool {
			if ws.Worktrees[i].Name != ws.Worktrees[j].Name {
				return ws.Worktrees[i].Name < ws.Worktrees[j].Name
			}
			return ws.Worktrees[i].InstanceID < ws.Worktrees[j].InstanceID
		})
		if git, ok := remotes[ws.Name]; ok && ws.Kind == hublink.WorkspaceGit {
			ws.Remote, ws.Branch = git.URL, git.Branch
		}
		list = append(list, *ws)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

// remotes are where the git workspaces clone from, read from the templates `up` last published, in one question to control: a base
// clone is made only for a workspace an agent lists. A project whose control does not answer has none: the list does not wait on them.
func (d *Engine) remotes(ctx context.Context, project string) map[string]config.Git {
	published, err := stack.ReadPublished(ctx, d.client, project)
	if err != nil {
		return nil
	}
	return remotesOf(published)
}

// remotesOf reads the git sources of the published templates. A URL is kept only as an https URL with a host, and without what could
// carry a secret: credentials, a query, a fragment. The project's config refuses credentials already; this does not count on it.
func remotesOf(published stack.Published) map[string]config.Git {
	remotes := map[string]config.Git{}
	for _, template := range published.Templates {
		for name, ws := range template.Workspaces {
			if ws.Git == nil {
				continue
			}
			u, err := url.Parse(ws.Git.URL)
			if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
				continue
			}
			u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
			remotes[name] = config.Git{URL: u.String(), Branch: ws.Git.Branch, Layout: ws.Git.Layout}
		}
	}
	return remotes
}

// Files carries one connection to the file server of a workspace volume: a directory's, or the worktree of instance. It makes the volume's
// file helper when it has none, and runs `egzo files connect` in it.
func (d *Engine) Files(ctx context.Context, project, workspace, instanceID string, in io.Reader, out, said io.Writer) error {
	if !names.Identifier(workspace) || instanceID != "" && !names.InstanceID(instanceID) {
		return fmt.Errorf("no workspace %q", workspace)
	}
	instance := ""
	if instanceID != "" {
		observed, err := stack.Observe(ctx, d.client, project)
		if err != nil {
			return err
		}
		for _, r := range observed.Resources {
			if r.InstanceID == instanceID && r.Kind == "workspace" && r.Workspace == workspace && r.Instance != "" {
				instance = r.Instance
				break
			}
		}
		if instance == "" {
			for _, r := range observed.Resources {
				if r.InstanceID == instanceID && r.Kind == kindAgent && r.Instance != "" {
					instance = r.Instance
					break
				}
			}
		}
		if instance == "" {
			return fmt.Errorf("no instance %s in workspace %s", instanceID, workspace)
		}
		if git, ok := d.remotes(ctx, project)[workspace]; ok && git.Clone() {
			return fmt.Errorf("the clone of %s in workspace %s: %s", instance, workspace, stack.NotReadable)
		}
	}
	var published stack.Published
	var havePublished bool
	source := func(ctx context.Context) (stack.Published, error) {
		if havePublished {
			return published, nil
		}
		p, err := stack.ReadPublished(ctx, d.client, project)
		if err != nil {
			return stack.Published{}, err
		}
		published, havePublished = p, true
		return p, nil
	}
	target := stack.FilesTarget{Workspace: workspace, Instance: instance}
	for attempt := 0; ; attempt++ {
		id, err := stack.FileHelper(ctx, d.client, source, project, target)
		if err != nil {
			return err
		}
		attempted := newFilesAttempt(in, out, said)
		code, err := d.client.ExecStream(ctx, id, stack.FilesConnectCommand, engine.Stream{In: attempted.in, Out: attempted.out, Err: attempted.said}, nil)
		attempted.end()
		if err == nil && code != 0 {
			err = fmt.Errorf("the file connection ended with code %d", code)
		}
		if err == nil || attempted.crossed() || ctx.Err() != nil || attempt == 1 {
			return err
		}
		// nothing crossed: the helper may have idled out between finding it and the exec. Make another, once
	}
}

// filesAttempt is one try at carrying a connection to a file server. The hub sends nothing before the link says the server was reached,
// so until then the attempt reads nothing of the hub's side: one that fails before it may be followed by another, which reads it all.
type filesAttempt struct {
	in        io.Reader
	out, said io.Writer
	reached   chan struct{}
	once      sync.Once
	ended     chan struct{}
}

func newFilesAttempt(in io.Reader, out, said io.Writer) *filesAttempt {
	a := &filesAttempt{reached: make(chan struct{}), ended: make(chan struct{})}
	a.in = gatedReader{in: in, open: a.reached, closed: a.ended}
	a.out = reachedWriter{Writer: out, reach: a.reach}
	a.said = announceWriter{Writer: said, reach: a.reach}
	return a
}

func (a *filesAttempt) reach() { a.once.Do(func() { close(a.reached) }) }

// end lets go of the hub's side, if the attempt never reached the server.
func (a *filesAttempt) end() { close(a.ended) }

// crossed says the server was reached: what the hub sent may have gone to it, and what it answered to the hub.
func (a *filesAttempt) crossed() bool {
	select {
	case <-a.reached:
		return true
	default:
		return false
	}
}

// gatedReader reads in only once open is closed. If closed is closed first, it ends without reading.
type gatedReader struct {
	in           io.Reader
	open, closed <-chan struct{}
}

func (g gatedReader) Read(p []byte) (int, error) {
	select {
	case <-g.open:
		return g.in.Read(p)
	default:
	}
	select {
	case <-g.open:
		return g.in.Read(p)
	case <-g.closed:
		return 0, io.EOF
	}
}

// reachedWriter is the server's answer: its first byte says it was reached.
type reachedWriter struct {
	io.Writer
	reach func()
}

func (w reachedWriter) Write(p []byte) (int, error) {
	w.reach()
	return w.Writer.Write(p)
}

// announceWriter is what `egzo files connect` says on stderr: the announce says it reached the server.
type announceWriter struct {
	io.Writer
	reach func()
}

func (w announceWriter) Write(p []byte) (int, error) {
	if strings.HasPrefix(string(p), files.Connected) {
		w.reach()
	}
	return w.Writer.Write(p)
}
