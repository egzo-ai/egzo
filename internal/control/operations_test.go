// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// templates publishes templates with what each spawns, and tells control which template each agent is.
func (r *rig) templates(spawns map[string][]string, of map[string]string) {
	r.t.Helper()
	published := map[string]any{}
	for name, list := range spawns {
		published[name] = map[string]any{"Agent": map[string]any{"Spawns": list}}
	}
	data, _ := json.Marshal(map[string]any{"Version": 1, "Templates": published})
	if err := os.WriteFile(filepath.Join(r.srv.dir, "templates.json"), data, 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.identities(of, "")
}

// identities says the template and starter of agents, as spawn does.
func (r *rig) identities(of map[string]string, starter string) {
	r.t.Helper()
	body := map[string]Identity{}
	for agent, template := range of {
		body[agent] = Identity{Template: template, Harness: "custom", Starter: starter}
	}
	data, _ := json.Marshal(body)
	if code := r.put("/v1/identities", string(data)); code != http.StatusNoContent {
		r.t.Fatalf("identities: %d", code)
	}
}

// fakeLink follows the operations as the link does, and answers each with answer: the agent it made or did, or why it failed.
func (r *rig) fakeLink(answer func(Operation) (string, string)) (seen chan Operation, stop func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request, _ := http.NewRequestWithContext(ctx, "GET", r.operator.URL+"/v1/operations", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	seen = make(chan Operation, 16)
	go func() {
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			var op Operation
			_ = json.Unmarshal(scanner.Bytes(), &op)
			seen <- op
			agent, failure := answer(op)
			if agent == "" && failure == "" {
				continue // the link never says
			}
			if agent != "" && op.Verb == verbSpawn {
				r.register(agent)
				r.identities(map[string]string{agent: op.Template}, "agent:"+op.Parent)
			}
			body, _ := json.Marshal(map[string]string{"agent": agent, "error": failure})
			r.asOperator("POST", "/v1/operations/"+op.ID+"/done", string(body)).Body.Close()
		}
	}()
	return seen, cancel
}

func (r *rig) tool(agent, tool string, args map[string]any) (map[string]any, string) {
	r.t.Helper()
	session, err := r.mcpSession(agent, r.token(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	defer session.Close()
	result := call(r.t, session, tool, args)
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError {
		return nil, text
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out, ""
}

func (r *rig) toolNames(agent string) []string {
	r.t.Helper()
	session, err := r.mcpSession(agent, r.token(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// notice waits for egzo's message to agent on how its operations ended, until one says want.
func (r *rig) notice(agent, want string) Message {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, m := range r.fromEgzo(agent) {
			if m.Notice == noticeOperation && strings.Contains(m.Text, want) {
				return m
			}
		}
	}
	r.t.Fatalf("no notice says %q: %+v", want, r.fromEgzo(agent))
	return Message{}
}

func spawnArgsOf(template, name string) map[string]any {
	return map[string]any{"template": template, "name": name, "subject": "Fix 412", "task": "fix issue 412 and tell me"}
}

func TestOnlyWhatTheTemplateSpawnsIsSpawnedAndTheChildGetsItsTaskFromItsParent(t *testing.T) {
	r := newRig(t)
	r.templates(map[string][]string{"coder": {"self", "reviewer"}, "reviewer": nil}, map[string]string{"coder": "coder", "reviewer": "reviewer"})
	seen, stop := r.fakeLink(func(op Operation) (string, string) { return op.Agent, "" })
	defer stop()

	if names := r.toolNames("reviewer"); slices.Contains(names, "spawn_agent") || len(r.toolNames("coder")) != len(names)+5 {
		t.Errorf("only an agent whose template has spawns: gets the five tools: %v", names)
	}
	if _, refused := r.tool("coder", "spawn_agent", spawnArgsOf("other", "c2")); !strings.Contains(refused, "may spawn only self, reviewer") {
		t.Errorf("a template it does not list = %q", refused)
	}
	if len(seen) != 0 {
		t.Fatal("a refused spawn reached the link")
	}
	got, failure := r.tool("coder", "spawn_agent", spawnArgsOf("self", "c2"))
	if failure != "" || got["agent"] != "c2" || !strings.HasPrefix(got["note"].(string), "accepted") {
		t.Fatalf("spawn self = %v %q", got, failure)
	}
	if op := <-seen; op.Template != "coder" || op.Parent != "coder" || op.Verb != verbSpawn || op.Agent != "c2" || op.ID != got["id"] {
		t.Errorf("the link was handed %+v: self is the parent's template", op)
	}
	told := r.notice("coder", "egzo spawned c2, as you asked: it has your task as request m")
	task, ok := r.srv.events.message(told.Text[strings.Index(told.Text, "request ")+8:][:33])
	if !ok || task.From != "agent:coder" || task.To != "agent:c2" || task.Kind != kindRequest || task.Text != "fix issue 412 and tell me" {
		t.Errorf("the task = %+v", task)
	}
	events, _ := r.srv.events.since(0, "")
	var audited []string
	for _, e := range events {
		if strings.HasPrefix(e.Type, "agent.") {
			audited = append(audited, fmt.Sprintf("%s %s %s %s", e.Type, e.Agent, e.Actor, e.Text))
		}
	}
	if strings.Join(audited, ";") != "agent.spawn c2 agent:coder coder" {
		t.Errorf("audit events = %q", audited)
	}
	if listed, _ := r.tool("coder", "list_agents", map[string]any{}); fmt.Sprint(listed["agents"]) == "[]" || !strings.Contains(fmt.Sprint(listed), "c2") {
		t.Errorf("list_agents = %v", listed)
	}
}

func TestAParentOperatesItsOwnAgentsAndNoOneElses(t *testing.T) {
	r := newRig(t)
	r.register("c2")
	r.templates(map[string][]string{"coder": {"self"}}, map[string]string{"coder": "coder", "reviewer": "coder"})
	r.identities(map[string]string{"c2": "coder"}, "agent:coder")
	verbStop, verbStart, verbRemove := "stop", "start", "rm"
	seen, stop := r.fakeLink(func(op Operation) (string, string) { return op.Agent, "" })
	defer stop()

	for _, tool := range []string{"stop_agent", "start_agent", "remove_agent"} {
		if _, refused := r.tool("reviewer", tool, map[string]any{"agent": "c2"}); !strings.Contains(refused, "that you spawned") {
			t.Errorf("%s by another agent = %q", tool, refused)
		}
	}
	if listed, _ := r.tool("reviewer", "list_agents", map[string]any{}); fmt.Sprint(listed["agents"]) != "[]" {
		t.Errorf("another agent lists %v", listed)
	}
	if len(seen) != 0 {
		t.Fatal("a refused operation reached the link")
	}
	for tool, verb := range map[string]string{"stop_agent": verbStop, "start_agent": verbStart, "remove_agent": verbRemove} {
		if got, failure := r.tool("coder", tool, map[string]any{"agent": "c2"}); failure != "" || got["agent"] != "c2" {
			t.Errorf("%s = %v %q", tool, got, failure)
		}
		if op := <-seen; op.Verb != verb || op.Agent != "c2" || op.Parent != "coder" {
			t.Errorf("%s handed %+v", tool, op)
		}
		r.notice("coder", "egzo did "+verb+" c2, as you asked.")
	}
}

func TestWithNoLinkAnOperationIsRefusedAtOnceAndAFailureIsTheLinksWords(t *testing.T) {
	r := newRig(t)
	r.templates(map[string][]string{"coder": {"self"}}, map[string]string{"coder": "coder"})
	if _, refused := r.tool("coder", "spawn_agent", spawnArgsOf("self", "")); !strings.Contains(refused, "no link is running") {
		t.Errorf("without a link = %q", refused)
	}
	_, stop := r.fakeLink(func(op Operation) (string, string) { return "", `instance "c2" already exists` })
	defer stop()
	r.tool("coder", "spawn_agent", spawnArgsOf("self", "c2"))
	r.notice("coder", `egzo could not spawn c2 coder: instance "c2" already exists.`)
}

func TestAnOperationTheLinkTookAndDroppedFails(t *testing.T) {
	r := newRig(t)
	r.templates(map[string][]string{"coder": {"self"}}, map[string]string{"coder": "coder"})
	var stop func()
	_, stop = r.fakeLink(func(op Operation) (string, string) { go stop(); return "", "" })
	r.tool("coder", "spawn_agent", spawnArgsOf("self", "c2"))
	r.notice("coder", "link went away")
}

func TestAHarnessWithoutMCPSpawnsOverHTTP(t *testing.T) {
	r := newRig(t)
	r.templates(map[string][]string{"coder": {"reviewer"}}, map[string]string{"coder": "coder"})
	_, stop := r.fakeLink(func(op Operation) (string, string) { return "reviewer-1", "" })
	defer stop()
	defer r.notice("coder", "egzo spawned reviewer-1")
	response := r.asAgent("coder", "POST", "/v1/agents", `{"template":"reviewer","subject":"Review","task":"review PR 88"}`)
	defer response.Body.Close()
	var got operationResult
	_ = json.NewDecoder(response.Body).Decode(&got)
	if response.StatusCode != http.StatusAccepted || got.ID == "" {
		t.Errorf("POST /v1/agents = %d %+v", response.StatusCode, got)
	}
}
