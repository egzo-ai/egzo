// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/proxy"
)

// The Graph tab draws a project as an org chart: its people, its agents, who sends whom how many messages, and the hosts each agent
// reaches. The hub gives the counts; the page works out who reports to whom (hub/web/src/lib/hierarchy.ts). See docs/hub.md, "Graph".

// graphHalfLife is how fast a message stops counting towards who an agent works for: half as much every half-life.
const graphHalfLife = 6 * time.Hour

// Graph is what the Graph tab draws. It carries counts, never what was said.
type Graph struct {
	People   []GraphPerson   `json:"people"`
	Agents   []GraphAgent    `json:"agents"`
	Messages []store.Traffic `json:"messages"`
	Hosts    []GraphHost     `json:"hosts"`
}

// GraphPerson is a person or a sender who is not an agent: user:<id> or operator. Role is said only to who may see the members.
type GraphPerson struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Role rbac.Role `json:"role,omitempty"`
}

// GraphAgent is an agent, by its id, with who spawned it (user:<id>, operator or agent:<id>) and who it works for in the end. Status is its status
// line; WaitingOnYou counts its requests and questions to the user who asked for the graph that are not resolved, and one more when it waits
// on them in its chat (WaitsInChat: it works for them in the end, and it is blocked).
type GraphAgent struct {
	ID              string                   `json:"id"`
	Name            string                   `json:"name"`
	Template        string                   `json:"template"`
	State           string                   `json:"state"`
	Activity        string                   `json:"activity"`
	Status          string                   `json:"status,omitempty"`
	Waiting         bool                     `json:"waiting,omitempty"`
	BackgroundTasks []hublink.BackgroundTask `json:"backgroundTasks,omitempty"`
	WaitingOnYou    int                      `json:"waitingOnYou,omitempty"`
	WaitingOnJob    int                      `json:"waitingOnJob,omitempty"` // how many of WaitingOnYou are job approvals (#367)
	WaitsInChat     bool                     `json:"waitsInChat,omitempty"`
	SpawnedBy       string                   `json:"spawnedBy"`
	Principal       string                   `json:"principal,omitempty"`
	Task            *TaskBrief               `json:"task,omitempty"`
}

// GraphHost is a host an agent reached (Agent is its id): its connections in what the hub keeps of the proxy's log, and the refusals not fixed since.
type GraphHost struct {
	Agent  string `json:"agent"`
	Host   string `json:"host"`
	Conns  int    `json:"conns"`
	Denied int    `json:"denied"`
}

// Graph reads a project for the Graph tab. Whoever may see an agent's activity sees it and its messages, as in its chat; its hosts go to
// whoever sees its network, as in the Network tab.
func (h *Hub) Graph(ctx context.Context, user store.User, project string) (Graph, error) {
	role, err := h.inspect(ctx, user, project)
	if err != nil {
		return Graph{}, err
	}
	reg, err := h.store.Registration(ctx, project)
	if err != nil {
		return Graph{}, err
	}
	p, _ := h.overlay(reg, h.heldOf(reg))
	open, err := h.store.InboxOpenFrom(ctx, project, rbac.Actor(user.ID))
	if err != nil {
		return Graph{}, err
	}
	jobWaits := map[string]int{}
	if rbac.Can(user.Subject(), role, rbac.ApproveJob, "") {
		jobs, err := h.store.PendingJobsOf(ctx, project)
		if err != nil {
			return Graph{}, err
		}
		for _, job := range jobs {
			jobWaits[job.AgentID]++
		}
	}
	g := Graph{People: []GraphPerson{}, Agents: []GraphAgent{}, Messages: []store.Traffic{}, Hosts: []GraphHost{}}
	tasks := map[string]*TaskBrief{}
	for _, t := range h.openTasks(project) {
		if t.AgentID != "" {
			tasks[t.AgentID] = TaskBriefOf(t)
		}
	}
	shown := map[string]bool{}   // agent:<id>
	people := map[string]bool{}  // what is not an agent
	network := map[string]bool{} // the ids of the agents whose network the user sees
	for _, a := range p.Agents {
		if !rbac.Can(user.Subject(), role, rbac.Inspect, a.Owner()) {
			continue
		}
		shown["agent:"+a.ID] = true
		chat := waitsInChat(a, user)
		jobWait := jobWaits[a.ID]
		waiting := open["agent:"+a.ID] + jobWait
		if chat {
			waiting++
		}
		g.Agents = append(g.Agents, GraphAgent{ID: a.ID, Name: a.Name, Template: a.Template, State: a.State, Activity: a.Activity, Status: a.Status,
			Waiting: a.Waiting, BackgroundTasks: a.BackgroundTasks, WaitingOnYou: waiting, WaitingOnJob: jobWait, WaitsInChat: chat, SpawnedBy: a.Actor, Principal: a.Principal, Task: tasks[a.ID]})
		for _, who := range []string{a.Actor, a.Principal} {
			if who != "" && !strings.HasPrefix(who, "agent:") {
				people[who] = true
			}
		}
		if seesNetworkOf(user, role, a) {
			network[a.ID] = true
		}
	}
	traffic, err := h.store.TrafficOf(ctx, project, time.Now(), graphHalfLife)
	if err != nil {
		return Graph{}, err
	}
	for _, t := range traffic {
		if !strings.HasPrefix(t.From, "agent:") {
			people[t.From] = true
		} else if !shown[t.From] {
			continue
		}
		if !strings.HasPrefix(t.To, "agent:") {
			people[t.To] = true
		} else if !shown[t.To] {
			continue
		}
		g.Messages = append(g.Messages, t)
	}
	members := rbac.Can(user.Subject(), role, rbac.SeeMembers, "")
	for id := range people {
		name := h.addressName(ctx, project, id)
		person := GraphPerson{ID: id, Name: name}
		if uid, isUser := rbac.UserOf(id); isUser && members {
			person.Role, _ = h.store.Role(ctx, project, uid)
		}
		g.People = append(g.People, person)
	}
	slices.SortFunc(g.People, func(a, b GraphPerson) int { return cmp.Compare(a.ID, b.ID) })
	g.Hosts, err = h.graphHosts(ctx, project, network)
	return g, err
}

// graphHosts adds up, by agent and host, the connections the proxy allowed in what the hub keeps of its log, and the refusals not fixed.
func (h *Hub) graphHosts(ctx context.Context, project string, agents map[string]bool) ([]GraphHost, error) {
	type key struct{ agent, host string }
	seen := map[key]*GraphHost{}
	at := func(agent, host string) *GraphHost {
		k := key{agent, host}
		if seen[k] == nil {
			seen[k] = &GraphHost{Agent: k.agent, Host: host}
		}
		return seen[k]
	}
	m := h.feeds
	m.mu.Lock()
	if f := m.audits[project]; f != nil {
		for _, e := range f.events {
			if agents[e.AgentID] && e.Host != "" && e.Kind == proxy.KindConnect && e.Decision == proxy.OutcomeAllow {
				at(e.AgentID, e.Host).Conns++
			}
		}
	}
	m.mu.Unlock()
	denials, err := h.store.Denials(ctx, project)
	if err != nil {
		return nil, err
	}
	for _, d := range denials {
		if agents[d.AgentID] && d.Fixed.IsZero() {
			at(d.AgentID, d.Host).Denied += d.Count
		}
	}
	out := []GraphHost{}
	for _, h := range seen {
		out = append(out, *h)
	}
	slices.SortFunc(out, func(a, b GraphHost) int { return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Host, b.Host)) })
	return out, nil
}
