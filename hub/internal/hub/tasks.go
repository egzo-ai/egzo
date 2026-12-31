// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/gitident"
	"github.com/egzo-ai/egzo/internal/hublink"
	corenames "github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// Every action of the hub on a project (a spawn, a start, a stop, a removal) can take from a second to a minute, longer than a
// browser, or a proxy in front of the hub, waits for an answer. So each is a task: recorded, answered at once, and run in the
// background apart from the request that asked for it. While it runs it is part of its agent, for everyone who sees the project; one
// that failed stays on its agent until somebody dismisses it. Tasks are kept in the database: the project's activity lists them, and
// those that ran when the hub stopped are marked interrupted when it starts again (RecoverTasks), like those whose link dropped while
// they ran: nothing follows them any more. See docs/hub.md.

const (
	// taskDeadline is how long one task may take, waiting for the ones before it included.
	taskDeadline = 10 * time.Minute
	// taskRetention is how long an ended task stays in the project's activity; a failure nobody dismissed stays until it is.
	taskRetention = 30 * 24 * time.Hour
)

// The verbs of a task.
const (
	VerbSpawn = "spawn"
	VerbStart = "start"
	VerbStop  = "stop"
	VerbRm    = "rm"
	VerbPrune = "prune" // of what a removed agent left: see removed.go
)

// Task is one action of the hub on a project.
type Task = store.Task

var (
	// ErrNameRequired is returned for a spawn without a name: the hub names the agent before it exists, so that it is one agent from
	// the start.
	ErrNameRequired = errors.New("an agent needs a name")
	// ErrBadName is returned for a spawn of a name an agent cannot have.
	ErrBadName = errors.New("a name is " + corenames.IdentifierRule)
	// ErrTaskRunning is returned for a task that cannot be dismissed because it has not ended.
	ErrTaskRunning = errors.New("the task has not ended")
	// ErrTaskRequired is returned for an unattended spawn without a task: nobody would type one.
	ErrTaskRequired = errors.New("an unattended agent needs a task")
	// ErrTaskTooLong is returned for a task longer than a message carries.
	ErrTaskTooLong = errors.New("a task is at most 16 KB")
	// ErrNoRichUI is returned for a Rich UI spawn of a template whose harness has no AHP mode.
	ErrNoRichUI = errors.New("this template has no Rich UI: its harness has no AHP mode")
)

// maxTask is the longest task: the most text a message carries.
const maxTask = 16 << 10

// Spawning is what a user asks of a spawn: the template, the agent's name, and the task it starts on, if any. A task is typed as the
// agent's first prompt, as if the user had typed it; an unattended agent gets it as a request from them instead, and nobody reads its
// terminal, so it needs a task.
type Spawning struct {
	Template, Name, Task string
	Unattended           bool
	// RichUI spawns the agent in AHP mode, for a template whose harness has one: the hub then shows its chat (OpenChat).
	RichUI bool
	// GitName, GitEmail and GitCoAuthor are the commit identity fixed at spawn for a template with a git workspace, and whether
	// the agent's instructions may add a Co-authored-by: trailer.
	GitName, GitEmail string
	GitCoAuthor       bool
	// Reuse takes up what a removed agent left under the name. Without it, a name that has data is refused by the project.
	Reuse bool
}

// GitIdentityError is returned for a commit identity the spawn cannot use: its name or email is missing or malformed.
type GitIdentityError struct{ Err error }

func (e GitIdentityError) Error() string { return e.Err.Error() }
func (e GitIdentityError) Unwrap() error { return e.Err }

// BusyError is returned for an action on an agent that a task works on already: one at a time.
type BusyError struct{ Task Task }

func (e BusyError) Error() string {
	return fmt.Sprintf("%s: the %s task of %s has not ended", e.Task.Name, e.Task.Verb, e.Task.Actor)
}

// ExistsError is returned for a spawn of a name an agent of the project has.
type ExistsError struct{ Agent string }

func (e ExistsError) Error() string { return "there is already an agent named " + e.Agent }

// TaskBrief is what a list of agents needs of the hub's task on one: its verb, state and step or failure.
type TaskBrief struct {
	Verb  string `json:"verb"`
	State string `json:"state"`
	Step  string `json:"step,omitempty"`
	Error string `json:"error,omitempty"`
}

// TaskBriefOf reads a task as TaskBrief.
func TaskBriefOf(t Task) *TaskBrief {
	return &TaskBrief{Verb: t.Verb, State: t.State, Step: t.Step, Error: t.Err}
}

// TaskView is a task as a user sees it on its agent.
type TaskView struct {
	Task
	// CanDismiss: it has ended, and the user may operate its agent (rbac.Operate, as for removing it).
	CanDismiss bool
}

// agentKey is what one task at a time runs on: an agent by its id, or a spawn by the name it asks for ("spawn:" before it), as the
// clean-up of what a removed agent left under a name.
type agentKey struct{ project, agent string }

func keyOf(t Task) agentKey {
	if t.AgentID == "" {
		return agentKey{t.Project, "spawn:" + t.Name}
	}
	return agentKey{t.Project, t.AgentID}
}

type taskList struct {
	mu   sync.Mutex
	open map[string]*Task         // running, or failed or interrupted and not dismissed; by id
	busy map[agentKey]string      // the running task of each agent
	last map[string]chan struct{} // the newest spawn or removal of each project: the next one waits for it
	done map[string]chan struct{} // by id: closed when it ends
	wg   sync.WaitGroup
}

func (l *taskList) init() {
	if l.open == nil {
		l.open, l.busy, l.last, l.done = map[string]*Task{}, map[agentKey]string{}, map[string]chan struct{}{}, map[string]chan struct{}{}
	}
}

// RecoverTasks marks what ran when the hub stopped as interrupted, and shows on their agents the failures nobody dismissed. Every project
// is offline until its link dials again. Call it before links are taken.
func (h *Hub) RecoverTasks(ctx context.Context) error {
	if err := h.store.InterruptTasks(ctx, time.Now()); err != nil {
		return err
	}
	if err := h.store.AllOffline(ctx, time.Now()); err != nil {
		return err
	}
	open, err := h.store.OpenTasks(ctx)
	if err != nil {
		return err
	}
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	h.tasks.init()
	for _, t := range open {
		h.tasks.open[t.ID] = &t
	}
	return nil
}

// StartSpawn checks that the user may spawn from the project and starts a task that makes the agent, which belongs to the user. It
// returns before the agent exists; the task goes on if the request that asked for it goes away.
func (h *Hub) StartSpawn(ctx context.Context, user store.User, project string, s Spawning) (Task, error) {
	template, name := s.Template, s.Name
	if name == "" {
		return Task{}, ErrNameRequired
	}
	if !corenames.Instance(name) {
		return Task{}, ErrBadName
	}
	if s.Unattended && strings.TrimSpace(s.Task) == "" {
		return Task{}, ErrTaskRequired
	}
	if len(s.Task) > maxTask {
		return Task{}, ErrTaskTooLong
	}
	if err := gitident.Validate(gitident.Identity{Name: s.GitName, Email: s.GitEmail, CoAuthor: s.GitCoAuthor}); err != nil {
		return Task{}, GitIdentityError{Err: err}
	}
	if _, err := h.access(ctx, user, project); err != nil {
		return Task{}, err
	}
	c := h.connected(project)
	if c == nil || !c.served.Load() {
		return Task{}, h.offline(ctx, project)
	}
	if err := c.unsupported(hublink.SpawnNeeds(links.SpawnRequest{AHP: s.RichUI, GitName: s.GitName, GitEmail: s.GitEmail, GitCoAuthor: s.GitCoAuthor, Reuse: s.Reuse})...); err != nil {
		return Task{}, err // said at once, not as a task that failed
	}
	if p, ok := h.knownProject(project); ok {
		for _, a := range p.Agents {
			if a.Name == name {
				return Task{}, ExistsError{Agent: name}
			}
		}
		if _, rich := p.AHP[template]; s.RichUI && !rich {
			return Task{}, ErrNoRichUI
		}
	} else if s.RichUI {
		return Task{}, ErrNoRichUI
	}
	if t, ok := h.busyTask(project, "spawn:"+name); ok {
		return Task{}, BusyError{Task: t}
	}
	if _, err := h.authorize(ctx, user, project, "", rbac.Spawn, "", "agent.spawn"); err != nil {
		return Task{}, err
	}
	t := Task{Verb: VerbSpawn, Project: project, Name: name, Template: template, Actor: rbac.Actor(user.ID)}
	// The task's text goes to the project only: the hub's task list keeps what was done, never what the agent was asked.
	req := links.SpawnRequest{Template: template, Name: name, Actor: t.Actor, StarterName: displayName(user), Task: s.Task, Unattended: s.Unattended, AHP: s.RichUI,
		GitName: s.GitName, GitEmail: s.GitEmail, GitCoAuthor: s.GitCoAuthor, Reuse: s.Reuse}
	// one at a time per project, in order: the engine's project lock would make them wait for each other anyway, and not in order
	// the agent's id comes with the project the link pushes once it exists (spawned): a task asks the link nothing after its verb
	return h.startTask(ctx, t, true, func(ctx context.Context, e links.Engine, progress func(string)) (string, error) {
		_, err := e.Spawn(ctx, req, progress)
		return "", err
	})
}

// displayName is what an agent calls a user: their name, else their username, on one line of at most 100 bytes, as a project takes it.
func displayName(user store.User) string {
	name := termsafe.Line(user.Name)
	if name == "" {
		name = termsafe.Line(user.Username)
	}
	for len(name) > 100 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = strings.TrimSpace(name[:len(name)-size])
	}
	return name
}

// StartOperation checks that the user may start, stop or remove the agent, by its id, and starts a task that does it. A removal deletes
// all the agent has, with keepData not its data.
func (h *Hub) StartOperation(ctx context.Context, user store.User, verb, project, agent string, keepData bool) (Task, error) {
	if verb != VerbStart && verb != VerbStop && verb != VerbRm {
		return Task{}, fmt.Errorf("unknown operation %q", verb)
	}
	if _, err := h.access(ctx, user, project); err != nil {
		return Task{}, err
	}
	if c := h.connected(project); keepData && c != nil {
		if err := c.unsupported(hublink.FeatureAgentData); err != nil {
			return Task{}, err // said at once, not as a task that failed
		}
	}
	if t, ok := h.busyTask(project, agent); ok {
		return Task{}, BusyError{Task: t}
	}
	live, err := h.liveAgent(ctx, project, agent)
	if err != nil {
		return Task{}, err
	}
	if _, err := h.authorize(ctx, user, project, agent, rbac.Operate, live.Owner(), "agent."+verb); err != nil {
		return Task{}, err
	}
	t := Task{Verb: verb, Project: project, AgentID: agent, Name: live.Name, Template: live.Template, Actor: rbac.Actor(user.ID)}
	// a removal takes the project's lock, as a spawn does
	return h.startTask(ctx, t, verb == VerbRm, func(ctx context.Context, e links.Engine, progress func(string)) (string, error) {
		switch verb {
		case VerbStart:
			return agent, e.Start(ctx, agent)
		case VerbStop:
			return agent, e.Stop(ctx, agent)
		}
		return agent, e.Remove(ctx, agent, keepData, progress)
	})
}

// taskFunc does a task, and returns the id of the agent it was done on: the one a spawn made.
type taskFunc func(ctx context.Context, e links.Engine, progress func(string)) (string, error)

// startTask records the task and runs it. A queued one waits for the queued task of the project before it.
func (h *Hub) startTask(ctx context.Context, t Task, queued bool, do taskFunc) (Task, error) {
	key, project := keyOf(t), t.Project
	h.tasks.mu.Lock()
	h.tasks.init()
	if id, ok := h.tasks.busy[key]; ok { // asked for twice at once
		busy := *h.tasks.open[id]
		h.tasks.mu.Unlock()
		return Task{}, BusyError{Task: busy}
	}
	t, err := h.store.AddTask(ctx, t)
	if err != nil {
		h.tasks.mu.Unlock()
		return Task{}, err
	}
	// a failure shown on the agent gives way to what is done on it now; the activity keeps it
	for id, old := range h.tasks.open {
		if keyOf(*old) == key && old.Over() {
			delete(h.tasks.open, id)
			if err := h.store.DismissTask(ctx, id); err != nil {
				h.log.Warn("dismiss a task", "task", id, "err", err)
			}
		}
	}
	task := new(Task) // the goroutine's, under the lock; t is what the caller gets
	*task = t
	done := make(chan struct{})
	h.tasks.open[t.ID], h.tasks.busy[key], h.tasks.done[t.ID] = task, t.ID, done
	var before chan struct{}
	if queued {
		before = h.tasks.last[project]
		h.tasks.last[project] = done
	}
	h.tasks.mu.Unlock()

	h.tasks.wg.Add(1)
	go func() {
		defer h.tasks.wg.Done()
		defer close(done)
		run, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskDeadline)
		defer cancel()
		progress := func(step string) { h.setStep(task, step) }
		if before != nil {
			progress("wait for the task before it")
			select {
			case <-before:
			case <-run.Done():
			}
		}
		err := run.Err()
		if err == nil {
			err = h.call(run, t.Project, func(ctx context.Context, e links.Engine) error {
				agent, err := do(ctx, e, progress)
				if agent != "" && t.AgentID == "" {
					h.setAgent(task, agent)
				}
				return err
			})
		}
		h.endTask(task, key, done, err)
	}()
	return t, nil
}

// spawned gives the spawns of a project that have not found their agent yet the one the project has now by the name they asked for.
func (h *Hub) spawned(project string, p links.Project) {
	ids := map[string]string{}
	for _, a := range p.Agents {
		ids[a.Name] = a.ID
	}
	h.tasks.mu.Lock()
	var found []*Task
	for _, t := range h.tasks.open {
		if t.Project == project && t.Verb == VerbSpawn && t.AgentID == "" && ids[t.Name] != "" {
			found = append(found, t)
		}
	}
	h.tasks.mu.Unlock()
	for _, t := range found {
		h.setAgent(t, ids[t.Name])
	}
}

// setAgent records the agent a spawn made. The task keeps the key it was busy under until it ends.
func (h *Hub) setAgent(task *Task, agent string) {
	h.tasks.mu.Lock()
	task.AgentID = agent
	id := task.ID
	h.tasks.mu.Unlock()
	if err := h.store.SetTaskAgent(context.Background(), id, agent); err != nil {
		h.log.Warn("record the agent a spawn made", "task", id, "err", err)
	}
}

func (h *Hub) setStep(task *Task, step string) {
	h.tasks.mu.Lock()
	task.Step = step
	id := task.ID
	h.tasks.mu.Unlock()
	if err := h.store.SetTaskStep(context.Background(), id, step); err != nil {
		h.log.Warn("record a task's step", "task", id, "err", err)
	}
}

func (h *Hub) endTask(task *Task, key agentKey, done chan struct{}, err error) {
	if p, ok := h.knownProject(task.Project); ok {
		h.spawned(task.Project, p)
	}
	h.tasks.mu.Lock()
	task.State, task.Ended = store.TaskDone, time.Now()
	switch {
	case errors.As(err, new(OfflineError)):
		task.State, task.Err = store.TaskInterrupted, "the link dropped while it ran: look at the agent to see where it got"
	case err != nil:
		task.State, task.Err = store.TaskFailed, err.Error()
	}
	t := *task
	h.tasks.mu.Unlock()
	if err != nil {
		h.log.Warn("task failed", "verb", t.Verb, "project", t.Project, "agent", t.AgentID, "name", t.Name, "actor", t.Actor, "err", err)
	}
	// The end is in the store before the task leaves the maps: waitTask reads the store as soon as it no longer finds the task's
	// channel, and would otherwise find it still running, with no error.
	if err := h.store.EndTask(context.Background(), t.ID, t.State, t.Err, t.Ended); err != nil {
		h.log.Warn("record the end of a task", "task", t.ID, "err", err)
	}
	h.tasks.mu.Lock()
	delete(h.tasks.busy, key)
	delete(h.tasks.done, t.ID)
	if t.State == store.TaskDone {
		delete(h.tasks.open, t.ID)
	}
	if h.tasks.last[t.Project] == done {
		delete(h.tasks.last, t.Project)
	}
	h.tasks.mu.Unlock()
}

// Spawn spawns an agent and waits until it exists or the task has failed: StartSpawn, for a caller that has the time.
func (h *Hub) Spawn(ctx context.Context, user store.User, project, template, name string) error {
	t, err := h.StartSpawn(ctx, user, project, Spawning{Template: template, Name: name})
	if err != nil {
		return err
	}
	return h.waitTask(ctx, t.ID)
}

// Operate starts, stops or removes an agent and waits until it is done: StartOperation, for a caller that has the time.
func (h *Hub) Operate(ctx context.Context, user store.User, verb, project, agent string) error {
	t, err := h.StartOperation(ctx, user, verb, project, agent, false)
	if err != nil {
		return err
	}
	return h.waitTask(ctx, t.ID)
}

func (h *Hub) waitTask(ctx context.Context, id string) error {
	h.tasks.mu.Lock()
	done := h.tasks.done[id]
	h.tasks.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	t, err := h.store.TaskByID(ctx, id)
	if err != nil {
		return err
	}
	if t.State != store.TaskDone {
		return taskError(t.Err)
	}
	return nil
}

// WaitForTasks waits until every task that was started has ended.
func (h *Hub) WaitForTasks() { h.tasks.wg.Wait() }

type taskError string

func (e taskError) Error() string { return string(e) }

// busyTask is the task that runs on an agent.
func (h *Hub) busyTask(project, agent string) (Task, bool) {
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	if id, ok := h.tasks.busy[agentKey{project, agent}]; ok {
		return *h.tasks.open[id], true
	}
	return Task{}, false
}

// openTasks are the tasks shown on the agents of a project, oldest first.
func (h *Hub) openTasks(project string) []Task {
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	var list []Task
	for _, t := range h.tasks.open {
		if t.Project == project {
			list = append(list, *t)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].Started.Equal(list[j].Started) {
			return list[i].Started.Before(list[j].Started)
		}
		return list[i].ID < list[j].ID
	})
	return list
}

// withTasks puts on each agent what the hub does on it, or the failure nobody dismissed; the latest wins. An agent the project does
// not have (yet, or any more) is shown while a task runs on it, and a spawn that failed is shown until it is dismissed: a spawn is one
// agent from when it was asked for, and a removal does not leave a gap before it ends. A spawn that has not made its agent yet has no id:
// it is shown by the name it asked for.
func (h *Hub) withTasks(user store.User, role rbac.Role, project string, agents []AgentView) []AgentView {
	index := map[agentKey]int{}
	for i, a := range agents {
		index[agentKey{project, a.ID}] = i
	}
	for _, t := range h.openTasks(project) {
		if t.Verb == VerbPrune {
			continue // on no agent: Removed shows it
		}
		i, ok := index[keyOf(t)]
		if !ok {
			if t.Over() && t.Verb != VerbSpawn {
				continue // it failed on an agent that is gone since: the activity has it
			}
			agents = append(agents, AgentView{Agent: links.Agent{Name: t.Name, ID: t.AgentID, Template: t.Template, Actor: t.Actor},
				CanOperate: rbac.Can(user.Subject(), role, rbac.Operate, t.Actor)})
			i = len(agents) - 1
			index[keyOf(t)] = i
		}
		creator := agents[i].Owner()
		agents[i].Task = &TaskView{Task: t, CanDismiss: t.Over() && rbac.Can(user.Subject(), role, rbac.Operate, creator)}
	}
	return agents
}

// DismissTask takes an ended task off its agent, for a failure somebody read; it stays in the project's activity. Who may is who may
// operate the agent. A task that runs cannot be: it ends on its own.
func (h *Hub) DismissTask(ctx context.Context, user store.User, project, id string) error {
	if _, err := h.access(ctx, user, project); err != nil {
		return err
	}
	h.tasks.mu.Lock()
	h.tasks.init()
	open, ok := h.tasks.open[id]
	var t Task
	if ok {
		t = *open
	}
	h.tasks.mu.Unlock()
	if !ok || t.Project != project {
		return ErrNotFound
	}
	if !t.Over() {
		return ErrTaskRunning
	}
	creator := t.Actor
	if owner, err := h.ownerOf(ctx, project, t.AgentID); err == nil {
		creator = owner
	}
	action := rbac.Operate
	if t.Verb == VerbPrune {
		action = rbac.Spawn // as for the clean-up itself
	}
	if _, err := h.authorize(ctx, user, project, t.AgentID, action, creator, "task.dismiss"); err != nil {
		return err
	}
	if err := h.store.DismissTask(ctx, id); err != nil && !errors.Is(err, store.ErrNoTask) {
		return err
	}
	h.tasks.mu.Lock()
	delete(h.tasks.open, id)
	h.tasks.mu.Unlock()
	return nil
}

// forgetTasks drops what is shown of a project that is gone. A task that still runs ends on its own.
func (h *Hub) forgetTasks(project string) {
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	for id, t := range h.tasks.open {
		if t.Project == project && t.Over() {
			delete(h.tasks.open, id)
		}
	}
}

// Tasks lists the latest tasks of a project, or of one of its agents by its id, newest first: the project's activity.
func (h *Hub) Tasks(ctx context.Context, user store.User, project, agent string, limit int) ([]Task, error) {
	if _, err := h.inspect(ctx, user, project); err != nil {
		return nil, err
	}
	return h.store.TasksOf(ctx, project, agent, limit)
}

// TaskOf reads one task of a project.
func (h *Hub) TaskOf(ctx context.Context, user store.User, project, id string) (Task, error) {
	if _, err := h.inspect(ctx, user, project); err != nil {
		return Task{}, err
	}
	t, err := h.store.TaskByID(ctx, id)
	if errors.Is(err, store.ErrNoTask) || err == nil && t.Project != project {
		return Task{}, ErrNotFound
	}
	return t, err
}
