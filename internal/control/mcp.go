// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egzo-ai/egzo/internal/access"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/version"
)

// mcpHandler serves the agent verbs as MCP tools over streamable HTTP, at /mcp on the agent port.
// Each request is bound to the authenticated agent, so a tool call can only act as that agent.
//
// The server is built once and shared by every request: which agent a call acts as comes from the
// credentials of the request it arrived on, already verified by authenticatedHandler, never from state.
func (a *agentAPI) mcpHandler() http.Handler {
	var servers sync.Map // toolset -> *mcp.Server, built on first use
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		agent, _, _ := r.BasicAuth()
		set := toolset{Spawn: len(a.server.spawnsOfAgent(agent)) > 0, Jobs: len(a.server.jobsOfAgent(agent)) > 0}
		if server, ok := servers.Load(set); ok {
			return server.(*mcp.Server)
		}
		server, _ := servers.LoadOrStore(set, a.mcpServer(set))
		return server.(*mcp.Server)
	},
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

// toolset is which optional tools an agent gets: the tools of a template with spawns: and/or jobs:.
type toolset struct{ Spawn, Jobs bool }

// callerOf is the agent whose request a tool call arrived on.
func callerOf(req *mcp.CallToolRequest) (string, error) {
	if req == nil || req.Extra == nil {
		return "", errors.New("unauthorized")
	}
	user, _, ok := (&http.Request{Header: req.Extra.Header}).BasicAuth()
	if !ok || !names.InstanceID(user) {
		return "", errors.New("unauthorized")
	}
	return user, nil
}

type idArgs struct {
	ID string `json:"id" jsonschema:"the message id"`
}

type resolveArgs struct {
	ID      string `json:"id" jsonschema:"the id of the request or question you are closing: one you fetched, or one you sent a person"`
	Text    string `json:"text" jsonschema:"the result or the answer: this is what the sender reads, so put it here and not only in your terminal"`
	Outcome string `json:"outcome" jsonschema:"done, declined (you will not do it) or failed (you tried and could not)"`
}

type updateArgs struct {
	ID   string `json:"id" jsonschema:"the id of the request you are working on"`
	Text string `json:"text" jsonschema:"how it is going"`
}

type askArgs struct {
	ID      string   `json:"id" jsonschema:"the id of the message that raised the question; its sender is asked"`
	Text    string   `json:"text" jsonschema:"the question"`
	Choices []string `json:"choices,omitempty" jsonschema:"optional short answers to offer, the one you recommend first"`
}

type messageArgs struct {
	To      string   `json:"to" jsonschema:"operator, user:<id>, or agent:<name> (an agent's name, or agent:<instance id>)"`
	Subject string   `json:"subject" jsonschema:"what it is about, in a few words on one line (at most 120 characters): what people read in a list"`
	Text    string   `json:"text" jsonschema:"what you need, with everything the recipient needs to know"`
	Re      string   `json:"re,omitempty" jsonschema:"optional: the id of the request this one is part of"`
	Choices []string `json:"choices,omitempty" jsonschema:"optional, to a person: short answers they can pick in one click, the one you recommend first"`
}

type textArgs struct {
	Text string `json:"text" jsonschema:"one short line"`
}

type exposeArgs struct {
	Name  string `json:"name" jsonschema:"the name of one of your declared ports"`
	Where string `json:"where" jsonschema:"hub (a preview people open from the hub) or local (a port on the machine that runs this project); only the places named in your instructions work"`
}

type portArgs struct {
	Name string `json:"name" jsonschema:"the name of the port you exposed"`
}

// unexposeResult is what unexpose answers.
type unexposeResult struct {
	OK   bool   `json:"ok"`
	Note string `json:"note"`
}

func unexposed() unexposeResult { return unexposeResult{OK: true, Note: UnexposeNote} }

type noArgs struct{}

type spawnArgs struct {
	Template string `json:"template" jsonschema:"a template your own template's spawns: lists, or self for another instance of your own template"`
	Name     string `json:"name,omitempty" jsonschema:"optional: the new agent's name; left out, it is the template's next free <template>-<n>"`
	Subject  string `json:"subject" jsonschema:"what the task is about, in a few words on one line (at most 120 characters)"`
	Task     string `json:"task" jsonschema:"the task: it reaches the new agent as a request from you, and its result comes back to you"`
}

type agentArgs struct {
	Agent string `json:"agent" jsonschema:"the name of an agent you spawned"`
}

type okResult struct {
	OK bool `json:"ok"`
}

type idResult struct {
	ID string `json:"id"`
}

type listResult struct {
	Messages []Message `json:"messages"`
	// Sent is what the agent asked of others and is still waiting for, with where each stands and its latest update.
	Sent []Sent `json:"sent"`
}

type agentsResult struct {
	// You is the agent itself: its template, who started it, whom it works for, and what it may spawn and run.
	You Self `json:"you"`
	// Templates is every template of the project, with what its agents may spawn and run.
	Templates []TemplateInfo `json:"templates"`
	// JobTemplates is what the caller may run: the job templates of its own jobs:, with what a request of each may name
	// and the egress profile it runs under, described as a job uses it.
	JobTemplates map[string]JobTemplate `json:"job_templates,omitempty"`
	// Agents are the other agents, with who started each and whom each works for.
	Agents []AgentView `json:"agents"`
}

// JobTemplate is one job template of the caller's template in `agents`: what a request of it may name, how it runs, and its
// egress profile as a job uses it.
type JobTemplate struct {
	Secrets   map[string]string `json:"secrets,omitempty"`
	Services  map[string]string `json:"services,omitempty"`
	Image     string            `json:"image"`
	Timeout   string            `json:"timeout"`
	Resources config.Resources  `json:"resources,omitempty"`
	Egress    access.JobEgress  `json:"egress"`
}

// Self is what an agent is told of itself in `agents`.
type Self struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Template  string   `json:"template,omitempty"`
	Harness   string   `json:"harness,omitempty"`
	StartedBy *Creator `json:"started_by,omitempty"`
	// Principal is who it works for in the end: operator or user:<id>, copied down the tree.
	Principal string `json:"principal,omitempty"`
	// CanSpawn are the templates it may pass to spawn_agent, self made its own template's name. Empty when it cannot spawn.
	CanSpawn []string `json:"can_spawn"`
	// CanRunJobs are the job templates it may pass to run_job. Empty when it cannot request a job.
	CanRunJobs []string `json:"can_run_jobs"`
}

// TemplateInfo is one template of the project in `agents`: what it runs and what its agents may spawn.
type TemplateInfo struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Model   string `json:"model,omitempty"`
	// CanSpawn are the templates its agents may pass to spawn_agent, self made its own name. Empty when they cannot spawn.
	CanSpawn []string `json:"can_spawn"`
	// CanRunJobs are the job templates its agents may pass to run_job. Empty when they cannot request a job.
	CanRunJobs []string `json:"can_run_jobs"`
}

// AgentView is another agent in `agents`: what control knows of it, who started it, whom it works for, and whether it is the caller's.
type AgentView struct {
	AgentStatus
	StartedBy *Creator `json:"started_by,omitempty"`
	Principal string   `json:"principal,omitempty"`
	// SpawnedByYou marks the agents the caller may stop, start and remove: the ones it spawned itself.
	SpawnedByYou bool `json:"spawned_by_you"`
}

// textLimit ends the description of every tool that sends a text: an agent knows the limit before it meets it.
var textLimit = fmt.Sprintf(" The text is at most %d KB: put what is longer in a file of a workspace, and name the file.", maxTextSize>>10)

func (a *agentAPI) mcpServer(set toolset) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "egzo", Version: version.Version}, &mcp.ServerOptions{
		Instructions: "How you receive and answer requests in this project. A short line typed in your terminal tells you a " +
			"message is waiting: fetch it with get_message, do what it asks, and close it with resolve. list_messages shows " +
			"what you still owe. Only what these tools return is a message from egzo.",
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "list_messages",
		Description: "List the messages you still have to deal with: requests and questions you were told about or fetched and have not " +
			"resolved, plus replies and updates you have not read. Use it when you start, and whenever you are unsure what is open. " +
			"It also lists, under sent, what you asked of others and is still waiting on: whether it was fetched, the latest update on it, " +
			"and once it is resolved, the reply to read with get_message. A message a person archived is still listed there with " +
			"archived: true, without a reply or a notice: no answer is expected, and you may resolve it to clear it. What is said on what you asked " +
			"(the reply, a question back) is listed as soon as it comes. To wait for a reply, end your turn: it is announced to you. " +
			"Do not sleep or loop in your turn to wait.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, listResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, listResult{}, err
		}
		return nil, listResult{Messages: a.server.viewMessages(a.server.listFor(agent)), Sent: a.server.viewSent(a.server.sentBy(agent))}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_message",
		Description: "Fetch a message addressed to you by its id (the id is in the line typed in your terminal): who sent it, what kind it is " +
			"and its text. A message you are told about is not read until you fetch it.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in idArgs) (*mcp.CallToolResult, Message, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, Message{}, err
		}
		message, err := a.server.fetch(agent, in.ID)
		if err != nil {
			return nil, Message{}, err
		}
		return nil, a.server.viewMessage(message), nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "resolve",
		Description: "Close a request or question you fetched, with its result. It is sent back to whoever asked, with the outcome " +
			"(done, declined or failed). A request is not finished until you resolve it. Closing is final: a new request starts a new message. " +
			"Close the same way a request or question you sent a person that no longer needs an answer, for example one they answered in the " +
			"chat: they read your text as its resolution." +
			textLimit,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in resolveArgs) (*mcp.CallToolResult, idResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, idResult{}, err
		}
		id, err := a.server.resolve(agent, in.ID, in.Text, in.Outcome)
		return nil, idResult{ID: id}, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "update",
		Description: "Tell whoever sent a request how it is going. Send one when the work will take a while. It does not close the request." +
			textLimit,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in updateArgs) (*mcp.CallToolResult, idResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, idResult{}, err
		}
		id, err := a.server.update(agent, in.ID, in.Text)
		return nil, idResult{ID: id}, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "ask",
		Description: "Ask the sender of a message something you need to know before you can finish. It returns at once and leaves the " +
			"request open: the answer arrives later as another message, announced the same way. When you ask a person, offer choices: short " +
			"answers they can pick in one click, the one you recommend first. They can still write their own." + textLimit,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in askArgs) (*mcp.CallToolResult, idResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, idResult{}, err
		}
		id, err := a.server.ask(agent, in.ID, in.Text, in.Choices)
		return nil, idResult{ID: id}, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "message",
		Description: "Send a new request to the operator, a user or another agent of this project, whenever you need something done. " +
			"It does not close anything of yours. To have another agent do part of your work, send it a message, wait for its reply, " +
			"then resolve your own request: a request cannot be handed over. When you ask a person something, offer choices: short answers they " +
			"can pick in one click, the one you recommend first. They can still write their own." + textLimit,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in messageArgs) (*mcp.CallToolResult, idResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, idResult{}, err
		}
		id, err := a.server.sendFromAgent(agent, in.To, in.Subject, in.Text, in.Re, in.Choices)
		return nil, idResult{ID: id}, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "status",
		Description: "Set the one short line shown next to your name in the project's overview, saying what you are doing right now.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in textArgs) (*mcp.CallToolResult, okResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, okResult{}, err
		}
		if !validText(in.Text) {
			return nil, okResult{}, errors.New(textTooLong)
		}
		return nil, okResult{OK: true}, a.server.reportStatus(agent, in.Text)
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "agents",
		Description: "List the project's agents and templates, to know whom you can message, what you can spawn and what jobs you can run. Each " +
			"agent has its template, harness, what it is doing and how many requests it has open, who started it and whom it works for; " +
			"spawned_by_you marks the ones you may stop, start and remove. Each template has its harness, model, can_spawn and can_run_jobs. " +
			"Under you: your template, who started you, whom you work for, and what you may spawn and run; job_templates holds each job " +
			"you may run, with its image, timeout, resource limits, the secrets and services a request of it may name with their " +
			"description, and its egress profile in the same shape access gives your own: profile, allow, other_hosts, services and ssh. " +
			"Each egress service lists its hosts and how a job uses it: requestable marks the ones in the job template's services: " +
			"allowlist, whose stand-in is made for the job alone when the request names it and a person approves it; the other " +
			"services' hosts are reachable but get no credential. Read it before writing a job: what it lists is all the job can reach.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, agentsResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, agentsResult{}, err
		}
		// Each file once per call: the templates, the people, and each agent's identity.
		published, _ := a.server.readPublished()
		templates, people := templateInfos(published), a.server.readPeople()
		me, _ := a.server.readIdentity(agent)
		runnable := canRunJobsOf(templates, me.Template)
		self := Self{ID: agent, Name: a.server.agentName(agent), StartedBy: a.server.startedBy(agent), Template: me.Template, Harness: me.Harness,
			Principal: me.Principal, CanSpawn: canSpawn(templates, me.Template), CanRunJobs: runnable}
		available := map[string]JobTemplate{}
		if len(runnable) > 0 {
			for _, name := range runnable {
				if template, ok := published.Jobs[name]; ok {
					available[name] = JobTemplate{Secrets: template.Secrets, Services: template.Services, Image: template.Image,
						Timeout: template.Timeout, Resources: effectiveJobResources(template.Resources),
						Egress: access.JobOf(template.Egress, published.JobProfiles[template.Egress], template.Services)}
				}
			}
		}
		others := a.server.othersOf(agent)
		agents := make([]AgentView, 0, len(others))
		for _, status := range others {
			view := AgentView{AgentStatus: status}
			if id, ok := a.server.readIdentity(status.ID); ok {
				view.Principal, view.SpawnedByYou = id.Principal, owns(agent, me, id)
				if id.Starter != "" {
					view.StartedBy = &Creator{ID: id.Starter, Name: nameOfStarter(id, people)}
				}
			}
			agents = append(agents, view)
		}
		return nil, agentsResult{You: self, Templates: templates, JobTemplates: available, Agents: agents}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "access",
		Description: "What you may reach: your egress profile, the hosts it allows, each service with how to use its credential (the proxy " +
			"holds the real ones: you never need a token), and the ssh servers. Every other host is refused. HTTPS through HTTPS_PROXY " +
			"and ssh to these servers are your only way out: there is no plain HTTP and no DNS. Call it again when egzo " +
			"says your access changed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, access.Access, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, access.Access{}, err
		}
		known, ok := a.server.readAccess(agent)
		if !ok {
			return nil, access.Access{}, errNoAccess
		}
		return nil, known, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "expose",
		Description: "Open one of your declared ports so a person can reach the server you run on it, and pass on the address it answers. " +
			"A port is closed until you expose it: do it when a person needs to reach the server, not before. Ports and places are named in your instructions. " +
			"A restart of this sandbox closes everything you exposed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in exposeArgs) (*mcp.CallToolResult, Exposure, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, Exposure{}, err
		}
		exposure, err := a.server.expose(agent, in.Name, in.Where)
		return nil, exposure, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "unexpose",
		Description: "Close a port you exposed, when you are done with it. New connections are refused; connections that are open may stay open until your server closes them.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in portArgs) (*mcp.CallToolResult, unexposeResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, unexposeResult{}, err
		}
		return nil, unexposed(), a.server.unexpose(agent, in.Name)
	})
	if set.Spawn {
		a.addSpawnTools(server)
	}
	if set.Jobs {
		a.addJobTools(server)
	}
	return server
}

// endsLater ends the description of a tool whose operation the link carries out.
const endsLater = " It returns at once; egzo tells you in a message how it ended."

// addSpawnTools adds the tools of an agent whose template has spawns: (operations.go).
func (a *agentAPI) addSpawnTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "spawn_agent",
		Description: "Start a new agent of this project and give it a task. `agents` lists the templates and your can_spawn; self is another " +
			"instance of your own. The new agent is yours: it gets the task as a request from you, answers you with resolve, and you can stop, " +
			"start and remove it. It has its own template's access, not yours. It returns at once; egzo tells you in a message when the agent " +
			"is spawned, or why not." + textLimit,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in spawnArgs) (*mcp.CallToolResult, operationResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, operationResult{}, err
		}
		result, err := a.server.spawnAgent(agent, in.Template, in.Name, in.Subject, in.Task)
		return nil, result, err
	})

	for _, verb := range []struct{ name, op, description string }{
		{"stop_agent", "stop", "Stop an agent you spawned. Its work, its home and its messages stay: start_agent brings it back." + endsLater},
		{"start_agent", "start", "Start again an agent you spawned and stopped." + endsLater},
		{"remove_agent", "rm", "Remove an agent you spawned, running or not, once its work is done: its container, its home, its worktrees and its " +
			"branches egzo/<name> are deleted. Merge or push what you want of its work first." + endsLater},
	} {
		mcp.AddTool(server, &mcp.Tool{Name: verb.name, Description: verb.description},
			func(ctx context.Context, req *mcp.CallToolRequest, in agentArgs) (*mcp.CallToolResult, operationResult, error) {
				agent, err := callerOf(req)
				if err != nil {
					return nil, operationResult{}, err
				}
				result, err := a.server.operateAgent(agent, verb.op, in.Agent)
				return nil, result, err
			})
	}
}

type runJobArgs struct {
	Template    string            `json:"template" jsonschema:"a job template your own template's jobs: lists: agents shows them under you.can_run_jobs and job_templates, each with its egress profile (allowed hosts, services and ssh servers)"`
	Files       map[string]string `json:"files" jsonschema:"the bundle: each file's path, relative and inside the bundle, to its contents (UTF-8 text); at most 16 files, 16 KB each and 32 KB together"`
	Command     []string          `json:"command" jsonschema:"the main command: the first argument is the bundle file to run, as a relative path such as ./run.sh, and egzo executes it directly, so put the interpreter in that file's shebang (#!/bin/sh); the other arguments are free-form. A shell string such as sh -c is refused, because its first argument is not a file of the bundle"`
	Description string            `json:"description,omitempty" jsonschema:"describe what you want to run and why: what the job does and why you need it, as UTF-8 text up to 2 KB with no control characters except newlines. Required; it is covered by the request hash, shown to the approver, kept in the job's audit record and written to the hub's audit log"`
	Secrets     []string          `json:"secrets,omitempty" jsonschema:"the secret references to fetch, each one the job template allows, as a <vault>/<name> reference; job_templates in agents says which, with their description"`
	Services    []string          `json:"services,omitempty" jsonschema:"the service names to get a stand-in for, each one the job template allows; job_templates in agents says which, with their description"`
}

type cancelJobArgs struct {
	Job string `json:"job" jsonschema:"the id of the pending job request you are withdrawing"`
}

type jobsResult struct {
	Jobs []jobSummary `json:"jobs"`
}

// addJobTools adds the tools of an agent whose template has jobs: (jobs.go).
func (a *agentAPI) addJobTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "run_job",
		Description: "Ask a person to approve running your bundle once in a throwaway, privileged container: a job. The bundle is a few files " +
			"(at most 16, 16 KB each and 32 KB together), and the main command runs one of them. Give a required description: describe what you " +
			"want to run and why, in UTF-8 text up to 2 KB (no control characters except newlines). The description, the bundle and the output are kept in the hub's " +
			"audit record and shown to the project's admins and owners; the output is not redacted, so a secret the job prints ends up there. " +
			"Name only secrets and services the job template allows; agents shows each job template under job_templates with its secrets, its " +
			"services and their descriptions, and its egress profile (allowed hosts, services marked requestable or not, ssh servers), so read " +
			"it first: other hosts are refused. egzo checks it at once and returns a job id; " +
			"the request then waits for an approver, with no expiry. Nothing runs unless a person approves it, and one approval covers one " +
			"run, bound to the exact request. It returns at once; egzo tells you if it is denied, and the result comes back as a message. " +
			"Only one request of yours is pending at a time.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in runJobArgs) (*mcp.CallToolResult, jobResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, jobResult{}, err
		}
		result, err := a.server.runJob(agent, jobInput(in))
		return nil, result, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "cancel_job",
		Description: "Withdraw a job request of yours that is still pending, so nobody is asked to approve it. A job that was approved, denied or run is a record and cannot be cancelled.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in cancelJobArgs) (*mcp.CallToolResult, jobResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, jobResult{}, err
		}
		result, err := a.server.cancelJob(agent, in.Job)
		return nil, result, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "jobs",
		Description: "List the job requests you made, newest first, and where each stands: pending (waiting for an approver), approving (a decision in flight), approved, running, " +
			"done, denied (with the approver's reason), cancelled or killed. Approving is a decision in flight: the link is minting the job's credential, and the record is approved only once it did. Each says its job template, its image at the pinned digest, the " +
			"request's hash, its description, any denied_reason, the main command, the bundle's file names, the resource limits, and the secrets and services it named.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, jobsResult, error) {
		agent, err := callerOf(req)
		if err != nil {
			return nil, jobsResult{}, err
		}
		return nil, jobsResult{Jobs: a.server.listJobs(agent)}, nil
	})
}
