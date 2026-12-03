// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egzo-ai/egzo/internal/hublink"
)

// The specs (specs/project/test_project_agents_spawn.py) cover what the engine shows; these, what it cannot.

// spawning publishes templates, coder's spawning reviewer and itself, and makes coder and reviewer instances of them.
func spawning(t *testing.T) *rig {
	r := newRig(t)
	data, _ := json.Marshal(map[string]any{"Templates": map[string]any{
		"coder":    map[string]any{"Agent": map[string]any{"Harness": "claude-code", "Model": "claude-sonnet", "Spawns": []string{"self", "reviewer"}}},
		"reviewer": map[string]any{"Agent": map[string]any{"Harness": "codex"}},
	}})
	if err := os.WriteFile(filepath.Join(r.srv.dir, "templates.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := r.put("/v1/identities", `{"coder":{"template":"coder"},"reviewer":{"template":"reviewer"}}`); code != http.StatusNoContent {
		t.Fatal(code)
	}
	return r
}

func TestAgentsShowsEveryTemplateWhatEachSpawnsAndWhoStartedEachAgent(t *testing.T) {
	r := spawning(t)
	if code := r.put("/v1/identities", `{"coder":{"template":"coder","starter":"user:7","principal":"user:7"},`+
		`"reviewer":{"template":"reviewer","starter":"agent:coder","principal":"user:7"}}`); code != http.StatusNoContent {
		t.Fatal(code)
	}
	session, err := r.mcpSession("coder", r.token("coder"))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result := call(t, session, "agents", map[string]any{})
	var got agentsResult
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		t.Fatal(err)
	}
	if got.You.Template != "coder" || got.You.Principal != "user:7" || !slices.Equal(got.You.CanSpawn, []string{"coder", "reviewer"}) {
		t.Errorf("you = %+v", got.You)
	}
	if got.You.StartedBy == nil || got.You.StartedBy.ID != "user:7" {
		t.Errorf("you.started_by = %+v", got.You.StartedBy)
	}
	templates := map[string]TemplateInfo{}
	for _, template := range got.Templates {
		templates[template.Name] = template
	}
	if len(templates) != 2 || templates["coder"].Harness != "claude-code" || templates["coder"].Model != "claude-sonnet" ||
		!slices.Equal(templates["coder"].CanSpawn, []string{"coder", "reviewer"}) || len(templates["reviewer"].CanSpawn) != 0 {
		t.Errorf("templates = %+v", got.Templates)
	}
	if len(got.Agents) != 1 {
		t.Fatalf("agents = %+v", got.Agents)
	}
	other := got.Agents[0]
	if other.Agent != "reviewer" || other.StartedBy == nil || other.StartedBy.ID != "agent:coder" || other.StartedBy.Name != "coder" ||
		other.Principal != "user:7" || !other.SpawnedByYou {
		t.Errorf("another agent = %+v", other)
	}
}

// follow follows the operations as the link does; each one it is handed comes on the channel.
func (r *rig) follow() (chan hublink.Operation, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	request, _ := http.NewRequestWithContext(ctx, "GET", r.operator.URL+"/v1/operations", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	seen := make(chan hublink.Operation, 16)
	go func() {
		defer response.Body.Close()
		for scanner := bufio.NewScanner(response.Body); scanner.Scan(); {
			var op hublink.Operation
			_ = json.Unmarshal(scanner.Bytes(), &op)
			seen <- op
		}
		close(seen)
	}()
	return seen, cancel
}

func (r *rig) spawn(agent, template string) (map[string]any, string) {
	r.t.Helper()
	session, err := r.mcpSession(agent, r.token(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	defer session.Close()
	result := call(r.t, session, "spawn_agent", map[string]any{"template": template, "subject": "Fix 412", "task": "fix issue 412"})
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError {
		return nil, text
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out, ""
}

// notice waits for egzo's message to agent on how an operation ended, one that says want.
func (r *rig) notice(agent, want string) {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, m := range r.fromEgzo(agent) {
			if m.Notice == noticeOperation && strings.Contains(m.Text, want) {
				return
			}
		}
	}
	r.t.Fatalf("no notice says %q: %+v", want, r.fromEgzo(agent))
}

func TestAnAgentOfTheSameNameWithAnotherPrincipalOwnsNothing(t *testing.T) {
	r := spawning(t)
	body := `{"coder":{"template":"coder","starter":"user:7","principal":"user:7"},` +
		`"reviewer":{"template":"reviewer","starter":"agent:coder","principal":"user:7"}}`
	if code := r.put("/v1/identities", body); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if !r.srv.spawnedBy("coder", "reviewer") {
		t.Error("an agent does not own the child of its own name and principal")
	}
	// The earlier coder is gone and a new one of its name works for another person: it inherits nothing.
	body = `{"coder":{"template":"coder","starter":"user:8","principal":"user:8"},` +
		`"reviewer":{"template":"reviewer","starter":"agent:coder","principal":"user:7"}}`
	if code := r.put("/v1/identities", body); code != http.StatusNoContent {
		t.Fatal(code)
	}
	if r.srv.spawnedBy("coder", "reviewer") {
		t.Error("a later agent of the same name with another principal owns the child")
	}
}

func TestOnlyATemplateWithSpawnsGetsTheToolsAndARefusalNeverReachesTheLink(t *testing.T) {
	r := spawning(t)
	tools := func(agent string) []string {
		session, err := r.mcpSession(agent, r.token(agent))
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		list, _ := session.ListTools(context.Background(), nil)
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		return names
	}
	if names := tools("reviewer"); slices.Contains(names, "spawn_agent") || len(tools("coder")) != len(names)+4 {
		t.Errorf("only an agent whose template has spawns: gets the four tools: %v", names)
	}
	response := r.asAgent("reviewer", "POST", "/v1/agents", `{"template":"coder","subject":"x","task":"x"}`)
	if response.Body.Close(); response.StatusCode != http.StatusForbidden {
		t.Errorf("POST /v1/agents by a template without spawns: = %d", response.StatusCode)
	}
	seen, stop := r.follow()
	defer stop()
	if _, refused := r.spawn("coder", "other"); !strings.Contains(refused, "may spawn only coder, reviewer") {
		t.Errorf("a template it does not list = %q", refused)
	}
	if got, failure := r.spawn("coder", "self"); failure != "" || !strings.HasPrefix(got["note"].(string), "accepted") {
		t.Fatalf("spawn self = %v %q", got, failure)
	}
	if op := <-seen; op.Template != "coder" || op.Parent != "coder" || op.Task != "fix issue 412" || op.Subject != "Fix 412" {
		t.Errorf("the link was handed %+v: the refused one first, or self not the parent's template", op)
	}
}

func TestWithNoLinkAnOperationIsRefusedAndTheNewestLinkReplacesTheOneBefore(t *testing.T) {
	r := spawning(t)
	if _, refused := r.spawn("coder", "self"); !strings.Contains(refused, "no link is running") {
		t.Errorf("without a link = %q", refused)
	}
	old, stopOld := r.follow()
	defer stopOld()
	current, stop := r.follow()
	if _, open := <-old; open {
		t.Error("the follower before goes on")
	}
	r.spawn("coder", "self")
	op := <-current
	body, _ := json.Marshal(map[string]string{"error": `instance "coder-1" already exists`})
	r.asOperator("POST", "/v1/operations/"+op.ID+"/done", string(body)).Body.Close()
	r.notice("coder", `egzo could not spawn (coder): instance "coder-1" already exists.`)
	stop()
	time.Sleep(50 * time.Millisecond)
	if _, refused := r.spawn("coder", "self"); !strings.Contains(refused, "no link is running") {
		t.Errorf("once the link is gone = %q", refused)
	}
}

func TestAnOperationTheLinkNeverEndsFailsAtItsDeadline(t *testing.T) {
	defer func(d time.Duration) { operationDeadline = d }(operationDeadline)
	operationDeadline = 50 * time.Millisecond
	r := spawning(t)
	_, stop := r.follow()
	defer stop()
	response := r.asAgent("coder", "POST", "/v1/agents", `{"template":"reviewer","name":"r2","subject":"Review","task":"review PR 88"}`)
	if response.Body.Close(); response.StatusCode != http.StatusAccepted {
		t.Errorf("POST /v1/agents = %d", response.StatusCode)
	}
	r.notice("coder", "egzo could not spawn r2 (reviewer): the project's link did not say how it ended")
}
