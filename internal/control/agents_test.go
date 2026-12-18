// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

func sortedTestIDs(names ...string) []string {
	ids := make([]string, len(names))
	for i, name := range names {
		ids[i] = testID(name)
	}
	slices.Sort(ids)
	return ids
}

func TestAnAgentIsKnownOnlyOnceRegisteredAndRegisteringTwiceIsFine(t *testing.T) {
	r := newRig(t)
	if r.srv.knownAgent(testID("issue-1")) {
		t.Fatal("an agent nobody registered is known")
	}
	if response := r.asOperator("POST", "/v1/messages", `{"to":"agent:issue-1","text":"x"}`); response.StatusCode != http.StatusNotFound {
		t.Errorf("sending to an unregistered agent: status %d, want 404", response.StatusCode)
	}
	for i := 0; i < 2; i++ {
		if response := r.asOperator("PUT", "/v1/agents/issue-1", ""); response.StatusCode != http.StatusNoContent {
			t.Fatalf("register #%d: status %d", i+1, response.StatusCode)
		}
	}
	if !r.srv.knownAgent(testID("issue-1")) {
		t.Error("a registered agent is unknown")
	}
	r.request("issue-1", "go")
}

func TestOnlyPlainNamesCanBeRegisteredOrUnregistered(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"..", "a%2Fb", "a%20b", "%2e%2e", strings.Repeat("a", 129), ".hidden"} {
		for _, method := range []string{"PUT", "DELETE"} {
			if response := r.asOperator(method, "/v1/agents/"+name, ""); response.StatusCode < 400 {
				t.Errorf("%s %q: status %d", method, name, response.StatusCode)
			}
		}
	}
	if got := r.srv.projectAgents(); !slices.Equal(got, sortedTestIDs("coder", "reviewer")) {
		t.Errorf("agents = %v", got)
	}
}

func TestRegisteringManyAgentsAtOnceLosesNone(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.asOperator("PUT", fmt.Sprintf("/v1/agents/w-%d", i), "").Body.Close()
		}()
	}
	wg.Wait()
	if got := len(r.srv.projectAgents()); got != 42 { // coder and reviewer, and forty
		t.Errorf("%d agents registered, want 42", got)
	}
}

func TestUnregisteringClosesWhatWasAskedOfTheAgentAndForgetsItsStatus(t *testing.T) {
	r := newRig(t)
	id := r.request("coder", "do the thing")
	other := r.request("coder", "and this")
	if _, err := r.srv.fetch(testID("coder"), other); err != nil {
		t.Fatal(err)
	}
	if err := r.srv.reportStatus(testID("coder"), "busy"); err != nil {
		t.Fatal(err)
	}
	if response := r.asOperator("DELETE", "/v1/agents/coder", ""); response.StatusCode != http.StatusNoContent {
		t.Fatalf("unregister: status %d", response.StatusCode)
	}
	if r.srv.knownAgent(testID("coder")) {
		t.Error("the agent is still known")
	}
	for _, mid := range []string{id, other} {
		m, ok := r.srv.events.message(mid)
		if !ok || m.State != stateResolved || m.Outcome != "failed" {
			t.Errorf("message %s after the agent was removed: %+v", mid, m)
		}
	}
	// The sender can read why.
	var open []Message
	decode(t, r.asOperator("GET", "/v1/messages?all=1&kind=resolution", ""), &open)
	if len(open) != 2 || !strings.Contains(open[0].Text, "removed") {
		t.Errorf("resolutions = %+v", open)
	}
	if response := r.asOperator("POST", "/v1/messages", `{"to":"agent:coder","text":"x"}`); response.StatusCode != http.StatusNotFound {
		t.Errorf("sending to a removed agent: status %d", response.StatusCode)
	}
	// A new agent with the same name starts clean.
	r.register("coder")
	for _, status := range r.srv.agentStatuses() {
		if status.Name == "coder" && (status.Status != "" || status.Open != 0) {
			t.Errorf("a new agent inherited %+v", status)
		}
	}
	// Unregistering what is not registered is fine.
	if response := r.asOperator("DELETE", "/v1/agents/ghost", ""); response.StatusCode != http.StatusNoContent {
		t.Errorf("unregister an unknown agent: status %d", response.StatusCode)
	}
}

func TestTheForgottenStatusStaysForgottenAfterARestart(t *testing.T) {
	r := newRig(t)
	if err := r.srv.reportStatus(testID("coder"), "busy"); err != nil {
		t.Fatal(err)
	}
	r.asOperator("DELETE", "/v1/agents/coder", "").Body.Close()
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.mu.Lock()
	defer reopened.mu.Unlock()
	if status, ok := reopened.events.statuses()[testID("coder")]; ok {
		t.Errorf("the status came back: %+v", status)
	}
}

func TestTemplatesAreStoredWholeAndRefusedWhenOversizedOrEmpty(t *testing.T) {
	r := newRig(t)
	if response := r.asOperator("GET", "/v1/templates", ""); response.StatusCode != http.StatusNotFound {
		t.Errorf("templates before any were published: status %d", response.StatusCode)
	}
	if response := r.asOperator("PUT", "/v1/templates", ""); response.StatusCode != http.StatusBadRequest {
		t.Errorf("empty templates: status %d", response.StatusCode)
	}
	if response := r.asOperator("PUT", "/v1/templates", strings.Repeat("x", maxTemplates+1)); response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized templates: status %d", response.StatusCode)
	}
	if response := r.asOperator("PUT", "/v1/templates", `{"one":1}`); response.StatusCode != http.StatusNoContent {
		t.Fatalf("put: status %d", response.StatusCode)
	}
	r.asOperator("PUT", "/v1/templates", `{"two":2}`).Body.Close()
	if got := body(t, r.asOperator("GET", "/v1/templates", "")); got != `{"two":2}` {
		t.Errorf("templates = %q", got)
	}
	// they survive a restart: they are a file on the volume
	reopened, _ := newServer(r.srv.dir)
	recorder := newRecorder()
	reopened.handler().ServeHTTP(recorder, mustRequest("GET", "/v1/templates", nil))
	if recorder.Body.String() != `{"two":2}` {
		t.Errorf("after a restart: %q", recorder.Body.String())
	}
}

func TestWhatAnAgentAskedAndWhatWasOnItsWayToItDiesWithIt(t *testing.T) {
	r := newRig(t)
	// coder is asked something, fetches it, and asks the operator a question of its own
	id := r.request("coder", "do the thing")
	if _, err := r.srv.fetch(testID("coder"), id); err != nil {
		t.Fatal(err)
	}
	question, err := r.srv.ask(testID("coder"), id, "which one?", nil)
	if err != nil {
		t.Fatal(err)
	}
	// reviewer replies to coder: a resolution that coder has not read
	reviewerRequest, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "look at this", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.srv.fetch(testID("reviewer"), reviewerRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := r.srv.resolve(testID("reviewer"), reviewerRequest, "looked", "done"); err != nil {
		t.Fatal(err)
	}
	if _, waiting := r.srv.overlay(testID("coder")); !waiting {
		t.Fatal("setup: the question is not waiting")
	}

	r.asOperator("DELETE", "/v1/agents/coder", "").Body.Close()
	r.register("coder")

	if _, waiting := r.srv.overlay(testID("coder")); waiting {
		t.Error("a new coder is still waiting for an answer to the old coder's question")
	}
	if m, _ := r.srv.events.message(question); m.State != stateResolved {
		t.Errorf("the old question is still open: %+v", m)
	}
	if listed := r.srv.listFor(testID("coder")); len(listed) != 0 {
		t.Errorf("a new coder inherited %d items: %+v", len(listed), listed)
	}
}

func TestAnAgentThatIsNotRegisteredCannotReportEvenWithAValidToken(t *testing.T) {
	r := newRig(t)
	token := r.token("ghost") // derived from the project key: a valid token for a name nobody registered
	if response := r.asAgent("ghost", "POST", "/v1/status", `{"text":"hi"}`); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("an unregistered agent was served: status %d (token %s...)", response.StatusCode, token[:6])
	}
	r.register("ghost")
	if response := r.asAgent("ghost", "POST", "/v1/status", `{"text":"hi"}`); response.StatusCode >= 300 {
		t.Errorf("a registered agent was refused: status %d", response.StatusCode)
	}
	r.asOperator("DELETE", "/v1/agents/ghost", "").Body.Close()
	if response := r.asAgent("ghost", "POST", "/v1/status", `{"text":"again"}`); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("a removed agent still reports: status %d", response.StatusCode)
	}
	for _, status := range r.srv.agentStatuses() {
		if status.Name == "ghost" {
			t.Errorf("a removed agent is listed: %+v", status)
		}
	}
}

func TestASendAndAnUnregisterAtTheSameTimeLeaveNothingOpenForTheRemovedAgent(t *testing.T) {
	for i := 0; i < 25; i++ {
		r := newRig(t)
		r.register("racer")
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.asOperator("POST", "/v1/messages", `{"to":"agent:`+testID("racer")+`","text":"x"}`).Body.Close()
		}()
		r.asOperator("DELETE", "/v1/agents/racer", "").Body.Close()
		<-done
		for _, m := range r.srv.events.messagesOf("agent:"+testID("racer"), func(m Message) bool { return m.To == "agent:"+testID("racer") && m.State != stateResolved }) {
			t.Fatalf("round %d: a message stays open for the removed agent: %+v", i, m)
		}
	}
}

func TestACompactedLogReplaysARetirementBetweenTwoStatuses(t *testing.T) {
	r := newRig(t)
	r.srv.reportStatus(testID("coder"), "before")
	r.asOperator("DELETE", "/v1/agents/coder", "").Body.Close()
	r.register("coder")
	r.srv.reportStatus(testID("coder"), "after")
	r.srv.events.mu.Lock()
	err := r.srv.events.compact()
	r.srv.events.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	if status := reopened.events.statuses()[testID("coder")]; status.Status != "after" {
		t.Errorf("after compaction and a restart the status is %+v, want the new coder's", status)
	}
}

func TestATokenDoesNotOutliveTheInstanceItWasIssuedFor(t *testing.T) {
	r := newRig(t)
	r.register("issue-1")
	old := r.token("issue-1")
	r.register("issue-1") // registering again is the same agent: the same token
	if r.token("issue-1") != old {
		t.Fatal("registering twice changed the token")
	}
	r.asOperator("DELETE", "/v1/agents/issue-1", "").Body.Close()
	r.register("issue-1")
	if fresh := r.token("issue-1"); fresh == old {
		t.Fatal("a new instance of the name got the old token: whatever leaked from the old one opens the new one")
	}
	request, _ := http.NewRequest("POST", r.agent.URL+"/v1/status", strings.NewReader(`{"text":"x"}`))
	request.SetBasicAuth(testID("issue-1"), old)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("the old token was accepted: status %d", response.StatusCode)
	}
	// the token survives a restart of the sidecar, because the nonce is on the volume
	again, _ := newServer(r.srv.dir)
	if token, _ := again.agentToken(testID("issue-1")); token != r.token("issue-1") {
		t.Error("the token changed with a restart of the sidecar")
	}
}

func TestOnlyARegisteredAgentCanBeGivenAToken(t *testing.T) {
	r := newRig(t)
	if response := r.asOperator("GET", "/v1/tokens/stranger", ""); response.StatusCode != http.StatusNotFound {
		t.Errorf("a token for an agent nobody registered: status %d", response.StatusCode)
	}
	if response := r.asOperator("GET", "/v1/tokens/coder", ""); response.StatusCode != http.StatusOK {
		t.Errorf("a token for a registered agent: status %d", response.StatusCode)
	}
}

func TestRetiringWhileMessagesAreFetchedClaimedAndSentLeavesNothingOpenOrNegative(t *testing.T) {
	for round := 0; round < 15; round++ {
		r := newRig(t)
		r.register("racer")
		var ids []string
		for i := 0; i < 4; i++ {
			ids = append(ids, r.request("racer", fmt.Sprintf("job %d", i)))
		}
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.srv.fetch(testID("racer"), id)
			}()
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			response := r.asAgent("racer", "POST", "/v1/claim", `{"ack_timeout_ms":1}`)
			response.Body.Close()
		}()
		go func() {
			defer wg.Done()
			r.asOperator("POST", "/v1/messages", `{"to":"agent:`+testID("racer")+`","text":"late"}`).Body.Close()
		}()
		r.asOperator("DELETE", "/v1/agents/racer", "").Body.Close()
		wg.Wait()
		for _, m := range r.srv.events.messagesOf("agent:"+testID("racer"), func(m Message) bool { return m.To == "agent:"+testID("racer") && !terminal(&m) }) {
			// a message that was sent after the agent went away is refused, so none is left open
			if m.Kind == kindRequest {
				t.Fatalf("round %d: a request is still open for the removed agent: %+v", round, m)
			}
		}
		r.srv.events.mu.Lock()
		negative := r.srv.events.open[testID("racer")] < 0 || r.srv.events.waiting[testID("racer")] < 0
		r.srv.events.mu.Unlock()
		if negative {
			t.Fatalf("round %d: an owed counter went negative", round)
		}
	}
}

func TestAgentsShowEachAgentsTemplateAndHarnessOnceCoreGaveThemAndForgetThemOnRemoval(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	body := `{"coder":{"template":"dev","harness":"claude-code"},"reviewer":{"template":"review","harness":"codex"},"ghost":{"template":"x","harness":"y"}}`
	if response := r.asOperator("PUT", "/v1/identities", body); response.StatusCode != http.StatusNoContent {
		t.Fatalf("put identities: status %d", response.StatusCode)
	}
	var seen []AgentStatus
	decode(t, r.asAgent("coder", "GET", "/v1/agents", ""), &seen)
	if len(seen) != 1 || seen[0].Name != "reviewer" || seen[0].Template != "review" || seen[0].Harness != "codex" {
		t.Errorf("coder sees %+v", seen)
	}
	if _, ok := r.srv.readIdentity(testID("ghost")); ok {
		t.Error("an unknown agent's identity was stored")
	}
	r.asOperator("DELETE", "/v1/agents/reviewer", "").Body.Close()
	r.asOperator("PUT", "/v1/agents/reviewer", "").Body.Close()
	var after []AgentStatus
	decode(t, r.asOperator("GET", "/v1/agents", ""), &after)
	for _, a := range after {
		if a.Name == "reviewer" && (a.Template != "" || a.Harness != "") {
			t.Errorf("a new agent of a removed one's name inherits its identity: %+v", a)
		}
	}
	if response := r.asOperator("PUT", "/v1/identities", "["); response.StatusCode != http.StatusBadRequest {
		t.Errorf("a body that is not an object: status %d", response.StatusCode)
	}
}
