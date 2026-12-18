// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (r *rig) put(path, body string) int {
	r.t.Helper()
	response := r.asOperator("PUT", path, body)
	response.Body.Close()
	return response.StatusCode
}

func (r *rig) startedBy(agent string) Self {
	r.t.Helper()
	session, err := r.mcpSession(agent, r.token(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	defer session.Close()
	result := call(r.t, session, "agents", map[string]any{})
	var got agentsResult
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		r.t.Fatal(err)
	}
	return got.You
}

func TestTheHubSaysTheNamesOfThePeopleWhoStartedAgents(t *testing.T) {
	r := newRig(t)
	r.put("/v1/identities", `{"coder":{"template":"t","harness":"h","starter":"user:7","starter_name":"Joe"}}`)
	if code := r.put("/v1/people", `{"user:7":{"name":"Joe Smith"}}`); code != http.StatusNoContent {
		t.Fatalf("people: %d", code)
	}
	if you := r.startedBy(testID("coder")); you.StartedBy == nil || *you.StartedBy != (Creator{ID: "user:7", Name: "Joe Smith"}) {
		t.Errorf("after the hub says = %+v", you.StartedBy)
	}
	for _, bad := range []string{`{"operator":{"name":"x"}}`, `{"agent:coder":{}}`, `{"user:7":{"name":"two\nlines"}}`, `[]`} {
		if code := r.put("/v1/people", bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.startedBy(testID("coder")); got == nil || got.Name != "Joe Smith" {
		t.Errorf("after a restart = %+v", got)
	}
}

func TestUpKeepsTheStartersNameSpawnGave(t *testing.T) {
	r := newRig(t)
	r.put("/v1/identities", `{"coder":{"template":"t","harness":"h","starter":"user:7","starter_name":"Joe"}}`)
	r.put("/v1/identities", `{"coder":{"template":"t","harness":"h","starter":"user:7"}}`)
	if got := r.srv.startedBy(testID("coder")); got == nil || got.Name != "Joe" {
		t.Errorf("after up = %+v", got)
	}
	if code := r.put("/v1/identities", `{"coder":{"template":"t","harness":"h","starter":"nobody"}}`); code != http.StatusBadRequest {
		t.Errorf("a starter that is not one: %d", code)
	}
	r.put("/v1/identities", `{"reviewer":{"template":"t","harness":"h","starter":"operator"}}`)
	if got := r.startedBy(testID("reviewer")); got.StartedBy == nil || *got.StartedBy != (Creator{ID: "operator"}) || got.Template != "t" {
		t.Errorf("an agent the operator started = %+v", got)
	}
}

func TestATaskIsTypedOnceAtTheFirstIdleBeforeAnyAnnouncement(t *testing.T) {
	r := newRig(t)
	if code := r.put("/v1/agents/coder/task", `{"text":"list the open issues"}`); code != http.StatusNoContent {
		t.Fatalf("task: %d", code)
	}
	if code := r.put("/v1/agents/nobody/task", `{"text":"x"}`); code != http.StatusNotFound {
		t.Errorf("a task for no agent: %d", code)
	}
	if code := r.put("/v1/agents/reviewer/task", `{"text":"  "}`); code != http.StatusBadRequest {
		t.Errorf("an empty task: %d", code)
	}
	r.request("coder", "a request")
	if got, _ := r.srv.claim(testID("coder"), 0); got.Line != "" {
		t.Errorf("typed %q before the agent was idle", got.Line)
	}
	if !r.srv.hasTask(testID("coder")) || r.srv.hasTask(testID("reviewer")) {
		t.Error("the holder is not told rightly whether a task waits")
	}
	r.srv.setActivity(testID("coder"), activityIdle)
	if got, _ := r.srv.claim(testID("coder"), 0); got.Line != "list the open issues" || len(got.IDs) != 0 {
		t.Errorf("the first claim = %+v, want the task", got)
	}
	if r.srv.hasTask(testID("coder")) {
		t.Error("a task once typed still waits")
	}
	if got, _ := r.srv.claim(testID("coder"), 0); got.Line == "list the open issues" || len(got.IDs) != 1 {
		t.Errorf("the second claim = %+v, want the request announced", got)
	}
	for _, e := range r.srv.events.all() {
		if strings.Contains(e.Text, "list the open issues") || strings.Contains(string(e.Data), "list the open issues") {
			t.Errorf("the task is in the event log: %+v", e)
		}
	}
}
