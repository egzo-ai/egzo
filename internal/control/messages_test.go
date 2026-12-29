// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func (r *rig) project(agents ...string) {
	r.t.Helper()
	for _, agent := range agents {
		r.register(agent)
	}
}

// request is an operator request to an agent; it returns the message id.
func (r *rig) request(to, text string) string {
	r.t.Helper()
	response := r.asOperator("POST", "/v1/messages", `{"to":"agent:`+to+`","text":"`+text+`"}`)
	if response.StatusCode != 200 {
		r.t.Fatalf("send: status %d", response.StatusCode)
	}
	var queued struct{ ID string }
	decode(r.t, response, &queued)
	return queued.ID
}

func statusOf(t *testing.T, err error) int {
	t.Helper()
	var failure *apiError
	if err == nil {
		return 0
	}
	if e, ok := err.(*apiError); ok {
		failure = e
	} else {
		t.Fatalf("not an apiError: %v", err)
	}
	return failure.Status
}

func TestARequestIsQueuedWithAnUnguessableIdAndItsKind(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "do it")
	if !strings.HasPrefix(id, "m") || len(id) != 33 {
		t.Errorf("id = %q: want m and 32 hex characters", id)
	}
	m, _ := r.srv.events.message(id)
	if m.From != "operator" || m.To != "agent:"+testID("coder") || m.Kind != kindRequest || m.State != stateQueued || m.Text != "do it" {
		t.Errorf("message = %+v", m)
	}
	if other := r.request("coder", "again"); other == id {
		t.Error("two messages share an id")
	}
}

func TestFetchMarksFetchedOnceAndAnAgentSeesOnlyItsOwnMessages(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	id := r.request("coder", "private")
	got, err := r.srv.fetch(testID("coder"), id)
	if err != nil || got.State != stateFetched || got.Text != "private" {
		t.Fatalf("fetch = %+v, %v", got, err)
	}
	r.srv.fetch(testID("coder"), id)
	fetches := 0
	for _, e := range r.srv.events.all() {
		if e.Type == "fetched" {
			fetches++
		}
	}
	if fetches != 1 {
		t.Errorf("%d fetched events, want 1", fetches)
	}
	_, foreign := r.srv.fetch(testID("reviewer"), id)
	_, unknown := r.srv.fetch(testID("reviewer"), "m"+strings.Repeat("0", 32))
	if foreign == nil || unknown == nil || foreign.Error() != unknown.Error() || statusOf(t, foreign) != http.StatusNotFound {
		t.Errorf("a foreign message and an unknown one must look alike: %v / %v", foreign, unknown)
	}
}

func TestResolveNeedsAFetchedRequestAValidOutcomeAndHappensOnce(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "do it")
	_, err := r.srv.resolve(testID("coder"), id, "ok", "done")
	if statusOf(t, err) != http.StatusConflict || !strings.Contains(err.Error(), "fetch") {
		t.Errorf("resolving before fetching: %v", err)
	}
	r.srv.fetch(testID("coder"), id)
	if _, err := r.srv.resolve(testID("coder"), id, "ok", "perhaps"); statusOf(t, err) != http.StatusBadRequest {
		t.Errorf("a bad outcome: %v", err)
	}
	if _, err := r.srv.resolve(testID("coder"), id, "  ", "done"); statusOf(t, err) != http.StatusBadRequest {
		t.Errorf("empty text: %v", err)
	}
	resolution, err := r.srv.resolve(testID("coder"), id, "all green", "done")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := r.srv.events.message(id)
	if m.State != stateResolved || m.Outcome != "done" {
		t.Errorf("message = %+v", m)
	}
	reply, _ := r.srv.events.message(resolution)
	if reply.Kind != kindResolution || reply.To != "operator" || reply.From != "agent:"+testID("coder") || reply.Re != id || reply.Text != "all green" || reply.Outcome != "done" {
		t.Errorf("resolution = %+v", reply)
	}
	if _, err := r.srv.resolve(testID("coder"), id, "again", "done"); statusOf(t, err) != http.StatusConflict || !strings.Contains(err.Error(), "resolved") {
		t.Errorf("a second resolution: %v", err)
	}
}

func TestOnlyRequestsAndQuestionsCanBeResolved(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	sent, _ := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "review this", "", nil)
	r.srv.fetch(testID("reviewer"), sent)
	resolution, _ := r.srv.resolve(testID("reviewer"), sent, "fine", "done")
	r.srv.fetch(testID("coder"), resolution)
	if _, err := r.srv.resolve(testID("coder"), resolution, "thanks", "done"); statusOf(t, err) != http.StatusBadRequest {
		t.Errorf("resolving a resolution: %v", err)
	}
}

func TestUpdateLeavesTheRequestOpenAndGoesToTheRequester(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "long job")
	if _, err := r.srv.update(testID("coder"), id, "early"); statusOf(t, err) != http.StatusConflict {
		t.Errorf("an update before fetching: %v", err)
	}
	r.srv.fetch(testID("coder"), id)
	updateID, err := r.srv.update(testID("coder"), id, "halfway")
	if err != nil {
		t.Fatal(err)
	}
	update, _ := r.srv.events.message(updateID)
	if update.Kind != kindUpdate || update.To != "operator" || update.Re != id || update.Text != "halfway" {
		t.Errorf("update = %+v", update)
	}
	if m, _ := r.srv.events.message(id); m.State != stateFetched {
		t.Errorf("an update changed the request to %s", m.State)
	}
}

func TestAskQuestionsTheRequesterAndLeavesTheRequestOpen(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "deploy")
	r.srv.fetch(testID("coder"), id)
	questionID, err := r.srv.ask(testID("coder"), id, "to prod?", []string{"yes", "no"})
	if err != nil {
		t.Fatal(err)
	}
	question, _ := r.srv.events.message(questionID)
	if question.Kind != kindQuestion || question.To != "operator" || question.From != "agent:"+testID("coder") || question.Re != id || len(question.Choices) != 2 {
		t.Errorf("question = %+v", question)
	}
	if m, _ := r.srv.events.message(id); m.State != stateFetched {
		t.Errorf("asking closed the request: %s", m.State)
	}
	if open, waiting := r.srv.overlay(testID("coder")); open != 1 || !waiting {
		t.Errorf("overlay = %d, %v", open, waiting)
	}
	answer, _, err := r.srv.resolveForPerson("operator", questionID, "yes", "done", "")
	if err != nil {
		t.Fatal(err)
	}
	reply, _ := r.srv.events.message(answer)
	if reply.To != "agent:"+testID("coder") || reply.Re != questionID || reply.From != "operator" {
		t.Errorf("answer = %+v", reply)
	}
	if open, waiting := r.srv.overlay(testID("coder")); open != 1 || waiting {
		t.Errorf("overlay after the answer = %d, %v", open, waiting)
	}
	if first, already, err := r.srv.resolveForPerson("operator", questionID, "again", "done", ""); err != nil || !already || first != answer {
		t.Errorf("answering twice: %s, %v, %v: want the first answer, already", first, already, err)
	}
	if reply, _ := r.srv.events.message(answer); reply.Text != "yes" {
		t.Errorf("a second answer changed the first: %q", reply.Text)
	}
}

func TestAPersonCanOnlyResolveWhatIsAddressedToAPerson(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "mine to do")
	if _, _, err := r.srv.resolveForPerson("operator", id, "I did it", "done", ""); statusOf(t, err) != http.StatusBadRequest || !strings.Contains(err.Error(), "agent:coder") {
		t.Errorf("err = %v", err)
	}
	if _, _, err := r.srv.resolveForPerson("operator", "m"+strings.Repeat("0", 32), "x", "done", ""); statusOf(t, err) != http.StatusNotFound {
		t.Errorf("an unknown id: %v", err)
	}
}

func TestMessagesBetweenAgentsNeedARealRecipientAndAnAddress(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	if _, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "hello", "", nil); err != nil {
		t.Fatal(err)
	}
	for to, want := range map[string]int{"agent:ghost": 404, "agent:coder": 400, "reviewer": 400, "": 400, "nobody": 400} {
		if _, err := r.srv.sendFromAgent(testID("coder"), to, "A subject", "x", "", nil); statusOf(t, err) != want {
			t.Errorf("to %q: %v, want status %d", to, err, want)
		}
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "operator", "A subject", "report", "", nil); err != nil {
		t.Errorf("a message to the operator: %v", err)
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "user:alice", "A subject", "hello", "", nil); statusOf(t, err) != http.StatusNotFound || !strings.Contains(err.Error(), "user:alice") {
		t.Errorf("a person the project does not know: %v", err)
	}
	if r.put("/v1/people", `{"user:alice":{"name":"Alice"}}`) != http.StatusNoContent {
		t.Fatal("people")
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "user:alice", "A subject", "hello", "", nil); err != nil {
		t.Errorf("a person the hub lists: %v", err)
	}
}

func TestAnAgentReachesWhoStartedItAndWhoWroteToItWithoutTheHubListingThem(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	r.put("/v1/identities", `{"coder":{"template":"t","harness":"h","starter":"user:8"}}`)
	if _, err := r.srv.sendFromAgent(testID("reviewer"), "user:8", "A subject", "hello", "", nil); err != nil {
		t.Errorf("the starter of an agent: %v", err)
	}
	asked := r.fromUser("from a person") // user:7
	if _, err := r.srv.ask(testID("coder"), asked, "which one?", nil); err != nil {
		t.Errorf("a question back to the person who asked: %v", err)
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "user:9", "A subject", "hello", "", nil); statusOf(t, err) != http.StatusNotFound {
		t.Errorf("anyone else: %v", err)
	}
}

func TestAThreadIsThreadedMustBelongToTheSenderAndHasADepthLimit(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	root := r.request("coder", "start")
	child, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "child", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := r.srv.events.message(child); m.Re != root || m.Hops != 1 {
		t.Errorf("child = %+v", m)
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "x", "m"+strings.Repeat("0", 32), nil); statusOf(t, err) != http.StatusNotFound {
		t.Errorf("an unknown parent: %v", err)
	}
	if _, err := r.srv.sendFromAgent(testID("reviewer"), "agent:coder", "A subject", "x", root, nil); statusOf(t, err) != http.StatusNotFound {
		t.Errorf("a thread the sender is not part of: %v", err)
	}
	current, sender, receiver := child, "reviewer", "coder"
	for hop := 2; hop < maxThreadDepth; hop++ {
		next, err := r.srv.sendFromAgent(testID(sender), "agent:"+receiver, "A subject", "hop", current, nil)
		if err != nil {
			t.Fatalf("hop %d: %v", hop, err)
		}
		current, sender, receiver = next, receiver, sender
	}
	_, err = r.srv.sendFromAgent(testID(sender), "agent:"+receiver, "A subject", "one too many", current, nil)
	if statusOf(t, err) != http.StatusBadRequest || !strings.Contains(err.Error(), "deep") {
		t.Errorf("past the depth limit: %v", err)
	}
}

func TestARecipientHasAtMostTwentyOpenRequests(t *testing.T) {
	r := newRig(t)
	senders := []string{"a", "b", "c", "d"} // four senders of five: no sender reaches its own limit
	r.project(append([]string{"reviewer", "e"}, senders...)...)
	for n := 0; n < maxOpenPerRecipient; n++ {
		if _, err := r.srv.sendFromAgent(senders[n%len(senders)], "agent:reviewer", "A subject", "request", "", nil); err != nil {
			t.Fatalf("request %d: %v", n, err)
		}
	}
	_, err := r.srv.sendFromAgent(testID("e"), "agent:reviewer", "A subject", "one too many", "", nil)
	if statusOf(t, err) != http.StatusConflict || !strings.Contains(err.Error(), "20 open requests") || !strings.Contains(err.Error(), "recipient") {
		t.Errorf("err = %v", err)
	}
	r.srv.fetch(testID("reviewer"), r.firstOpen("agent:"+testID("reviewer")))
	r.srv.resolve(testID("reviewer"), r.firstOpen("agent:"+testID("reviewer")), "done", "done")
	if _, err := r.srv.sendFromAgent(testID("e"), "agent:reviewer", "A subject", "room again", "", nil); err != nil {
		t.Errorf("a slot freed by a resolution was not reusable: %v", err)
	}
}

func TestOneSenderHoldsAtMostFiveOfAnAgentsOpenRequests(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer", "other")
	for n := 0; n < maxOpenPerSender; n++ {
		if _, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "request", "", nil); err != nil {
			t.Fatalf("request %d: %v", n, err)
		}
	}
	_, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "one too many", "", nil)
	if statusOf(t, err) != http.StatusConflict || !strings.Contains(err.Error(), "5 open requests from you") || !strings.Contains(err.Error(), "sender") {
		t.Errorf("err = %v", err)
	}
	if _, err := r.srv.sendFromAgent(testID("other"), "agent:reviewer", "A subject", "mine", "", nil); err != nil {
		t.Errorf("another agent was refused: %v", err)
	}
	if _, _, err := r.srv.send(sendRequest{From: "operator", To: "agent:" + testID("reviewer"), Subject: "A subject", Text: "a person's", Kind: kindRequest}); err != nil {
		t.Errorf("a person was refused: %v", err)
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "agent:other", "A subject", "to someone else", "", nil); err != nil {
		t.Errorf("the limit is per recipient, the sender may still ask another agent: %v", err)
	}
	r.srv.fetch(testID("reviewer"), r.firstOpen("agent:"+testID("reviewer")))
	r.srv.resolve(testID("reviewer"), r.firstOpen("agent:"+testID("reviewer")), "done", "done")
	if _, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "room again", "", nil); err != nil {
		t.Errorf("a slot freed by a resolution was not reusable: %v", err)
	}
}

func (r *rig) firstOpen(to string) string {
	for _, m := range r.srv.events.selectMessages(func(m Message) bool { return m.To == to && m.State != stateResolved && m.Kind == kindRequest }) {
		return m.ID
	}
	return ""
}

func TestAnAgentMayNotSendMoreThanThirtyMessagesAMinuteButAPersonMay(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	for n := 0; n < maxSendsPerMinute; n++ {
		_, err := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A note", "note", "", nil)
		if n < maxOpenPerSender && err != nil || n >= maxOpenPerSender && statusOf(t, err) != http.StatusConflict {
			t.Fatalf("message %d: %v", n, err) // past the sender's share the recipient is full, and each retry still counts
		}
	}
	_, err := r.srv.sendFromAgent(testID("coder"), "operator", "A subject", "one too many", "", nil)
	if statusOf(t, err) != http.StatusTooManyRequests || !strings.Contains(err.Error(), "minute") {
		t.Errorf("err = %v", err)
	}
	if _, err := r.srv.sendFromAgent(testID("coder"), "operator", "A subject", "later", "", nil); err == nil {
		t.Error("the limit lifted without time passing")
	}
	// the window slides
	r.srv.rateMu.Lock()
	old := time.Now().Add(-2 * time.Minute)
	for i := range r.srv.sends["agent:"+testID("coder")] {
		r.srv.sends["agent:"+testID("coder")][i] = old
	}
	r.srv.rateMu.Unlock()
	if _, err := r.srv.sendFromAgent(testID("coder"), "operator", "A subject", "a minute later", "", nil); err != nil {
		t.Errorf("after the window: %v", err)
	}
	for n := 0; n < 3*maxSendsPerMinute; n++ {
		if err := r.srv.rateLimit("operator", time.Now()); err != nil {
			t.Fatalf("a person at the CLI was rate limited: %v", err)
		}
	}
}

func TestListMessagesShowsOnlyAnAgentsOpenAnnouncedOrFetchedItems(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	queued := r.request("coder", "not announced yet")
	fetched := r.request("coder", "fetched")
	r.srv.fetch(testID("coder"), fetched)
	resolved := r.request("coder", "done already")
	r.srv.fetch(testID("coder"), resolved)
	r.srv.resolve(testID("coder"), resolved, "ok", "done")
	r.request("reviewer", "someone else's")
	var ids []string
	for _, m := range r.srv.listFor(testID("coder")) {
		ids = append(ids, m.ID)
	}
	if len(ids) != 1 || ids[0] != fetched {
		t.Errorf("list = %v, want only %s (not %s queued, not %s resolved)", ids, fetched, queued, resolved)
	}
}

func TestOverlayCountsFetchedRequestsAndWaitingQuestions(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	if open, waiting := r.srv.overlay(testID("coder")); open != 0 || waiting {
		t.Errorf("overlay = %d, %v", open, waiting)
	}
	a, b := r.request("coder", "a"), r.request("coder", "b")
	r.srv.fetch(testID("coder"), a)
	if open, _ := r.srv.overlay(testID("coder")); open != 1 {
		t.Errorf("open = %d, want 1 (b is not fetched)", open)
	}
	r.srv.fetch(testID("coder"), b)
	if open, _ := r.srv.overlay(testID("coder")); open != 2 {
		t.Errorf("open = %d, want 2", open)
	}
	r.srv.resolve(testID("coder"), a, "ok", "done")
	if open, _ := r.srv.overlay(testID("coder")); open != 1 {
		t.Errorf("open = %d, want 1", open)
	}
}

func TestAgentsListsTheOthersWithTheirOverlay(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	id := r.request("reviewer", "look")
	r.srv.fetch(testID("reviewer"), id)
	others := r.srv.othersOf(testID("coder"))
	if len(others) != 1 || others[0].Name != "reviewer" || others[0].Open != 1 {
		t.Errorf("others = %+v", others)
	}
	all := r.srv.agentStatuses()
	if len(all) != 2 {
		t.Errorf("all = %+v", all)
	}
}

func TestOperatorMessagesCanBeListedFilteredAndFetchedByID(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	id := r.request("coder", "for the coder")
	r.request("reviewer", "for the reviewer")
	r.srv.fetch(testID("coder"), id)
	r.srv.resolve(testID("coder"), id, "done", "done")

	list := func(query string) []Message {
		response := r.asOperator("GET", "/v1/messages?"+query, "")
		var messages []Message
		decode(t, response, &messages)
		return messages
	}
	if open := list(""); len(open) != 1 || open[0].Text != "for the reviewer" {
		t.Errorf("open = %+v", open)
	}
	if all := list("all=1"); len(all) != 3 { // two requests and one resolution
		t.Errorf("all = %+v", all)
	}
	if coder := list("all=1&agent=" + testID("coder")); len(coder) != 2 {
		t.Errorf("coder = %+v", coder)
	}
	if kinds := list("all=1&kind=resolution"); len(kinds) != 1 || kinds[0].To != "operator" {
		t.Errorf("resolutions = %+v", kinds)
	}
	response := r.asOperator("GET", "/v1/messages/"+id, "")
	var one Message
	decode(t, response, &one)
	if one.ID != id || one.State != stateResolved {
		t.Errorf("one = %+v", one)
	}
	if missing := r.asOperator("GET", "/v1/messages/m"+strings.Repeat("0", 32), ""); missing.StatusCode != http.StatusNotFound {
		t.Errorf("missing = %d", missing.StatusCode)
	}
}

func TestTheOperatorAPIRefusesUnknownAgentsBadSendersAndAgentsAsSenders(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	for body, want := range map[string]int{
		`{"to":"agent:ghost","text":"x"}`:                         404,
		`{"to":"coder","text":"x"}`:                               400,
		`{"to":"agent:coder","from":"agent:reviewer","text":"x"}`: 400,
		`{"to":"agent:coder","from":"root","text":"x"}`:           400,
		`{"to":"agent:coder","text":" "}`:                         400,
		`not json`:                                                400,
	} {
		response := r.asOperator("POST", "/v1/messages", body)
		response.Body.Close()
		if response.StatusCode != want {
			t.Errorf("%s: status %d, want %d", body, response.StatusCode, want)
		}
	}
	response := r.asOperator("POST", "/v1/messages", `{"to":"agent:coder","from":"user:alice","text":"hi"}`)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Errorf("a user as sender: %d", response.StatusCode)
	}
}

func TestTheMessageViewSurvivesARestartOfTheSidecar(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "remember")
	r.srv.fetch(testID("coder"), id)
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := reopened.events.message(id)
	if !ok || m.State != stateFetched || m.Text != "remember" {
		t.Errorf("message after restart = %+v, %v", m, ok)
	}
}

func TestResolutionsGoToWhoeverSentTheRequestAndCanBeFetchedByThem(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	sent, _ := r.srv.sendFromAgent(testID("coder"), "agent:reviewer", "A subject", "review", "", nil)
	r.srv.fetch(testID("reviewer"), sent)
	resolution, _ := r.srv.resolve(testID("reviewer"), sent, "lgtm", "done")
	got, err := r.srv.fetch(testID("coder"), resolution)
	if err != nil || got.Kind != kindResolution || got.Text != "lgtm" || got.Outcome != "done" {
		t.Fatalf("fetch = %+v, %v", got, err)
	}
	if _, err := r.srv.fetch(testID("reviewer"), resolution); err == nil {
		t.Error("the resolver fetched the reply meant for the sender")
	}
}

func TestEventsOfAConversationAreFiledUnderTheAgentInvolved(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "go")
	r.srv.fetch(testID("coder"), id)
	r.srv.update(testID("coder"), id, "going")
	r.srv.resolve(testID("coder"), id, "gone", "done")
	byType := map[string]string{}
	for _, e := range r.srv.events.all() {
		byType[e.Type] = e.AgentName
	}
	for _, kind := range []string{"message", "fetched", "resolved"} {
		if byType[kind] != "coder" {
			t.Errorf("%s event filed under %q, want coder", kind, byType[kind])
		}
	}
}

func TestASenderSeesWhereWhatItSentStandsAndItsLatestUpdateUntilItReadsTheReply(t *testing.T) {
	r := newRig(t)
	r.project("lead", "helper")
	sent := func() []Sent {
		var out []Sent
		decode(t, r.asAgent("lead", "GET", "/v1/messages?sent=1", ""), &out)
		return out
	}
	response := r.asAgent("lead", "POST", "/v1/messages", `{"subject":"A subject","to":"agent:helper","text":"count the files"}`)
	var created struct{ ID string }
	decode(t, response, &created)
	if got := sent(); len(got) != 1 || got[0].ID != created.ID || got[0].State != stateQueued || got[0].LatestUpdate != nil {
		t.Fatalf("right after sending: %+v", got)
	}
	r.asAgent("helper", "GET", "/v1/messages/"+created.ID, "").Body.Close()
	r.asAgent("helper", "POST", "/v1/messages/"+created.ID+"/update", `{"text":"first half"}`).Body.Close()
	r.asAgent("helper", "POST", "/v1/messages/"+created.ID+"/update", `{"text":"counting now"}`).Body.Close()
	got := sent()
	if len(got) != 1 || got[0].State != stateFetched || got[0].LatestUpdate == nil || got[0].LatestUpdate.Text != "counting now" {
		t.Fatalf("after a fetch and two updates: %+v", got)
	}
	var others []Sent
	decode(t, r.asAgent("helper", "GET", "/v1/messages?sent=1", ""), &others)
	if len(others) != 0 {
		t.Errorf("the recipient sees the sender's request as its own: %+v", others)
	}
	r.asAgent("helper", "POST", "/v1/messages/"+created.ID+"/resolve", `{"text":"230","outcome":"done"}`).Body.Close()
	got = sent()
	if len(got) != 1 || got[0].State != stateResolved || got[0].Outcome != "done" || got[0].Reply == nil || got[0].Reply.Outcome != "done" {
		t.Fatalf("a resolved request stays, naming its reply, until the sender reads it: %+v", got)
	}
	reply := got[0].Reply.ID
	listed := false
	for _, m := range r.srv.listFor(testID("lead")) {
		listed = listed || m.ID == reply
	}
	if !listed {
		t.Errorf("the reply %s is listed before it is announced: the sender waits for it", reply)
	}
	r.asAgent("lead", "GET", "/v1/messages/"+reply, "").Body.Close()
	if got := sent(); len(got) != 0 {
		t.Errorf("once the reply is read, the request leaves the list: %+v", got)
	}
}

func TestARequestToARemovedAgentShowsItsFailedReplyToTheSender(t *testing.T) {
	r := newRig(t)
	r.project("lead", "helper")
	id, err := r.srv.sendFromAgent(testID("lead"), "agent:helper", "A subject", "count", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.srv.retire(testID("helper"), "helper"); err != nil {
		t.Fatal(err)
	}
	got := r.srv.sentBy(testID("lead"))
	if len(got) != 1 || got[0].ID != id || got[0].Reply == nil || got[0].Reply.Outcome != "failed" {
		t.Errorf("the sender sees its request failed, and the reply that says why: %+v", got)
	}
}

func TestAnAnswerToAQuestionSaysSoAndNamesTheRequest(t *testing.T) {
	r := newRig(t)
	r.project("lead", "helper")
	response := r.asAgent("lead", "POST", "/v1/messages", `{"subject":"A subject","to":"agent:helper","text":"report a constant"}`)
	var request struct{ ID string }
	decode(t, response, &request)
	r.asAgent("helper", "GET", "/v1/messages/"+request.ID, "").Body.Close()
	var question struct{ ID string }
	decode(t, r.asAgent("helper", "POST", "/v1/messages/"+request.ID+"/ask", `{"text":"which one?"}`), &question)
	r.asAgent("lead", "GET", "/v1/messages/"+question.ID, "").Body.Close()
	r.asAgent("lead", "POST", "/v1/messages/"+question.ID+"/resolve", `{"text":"the first","outcome":"done"}`).Body.Close()
	r.idle("helper")
	claimed := r.claim(testID("helper"), time.Minute)
	want := "answers your question on request " + request.ID + ": fetch it."
	if !strings.Contains(claimed.Line, want) || strings.Contains(claimed.Line, "reply to your earlier request") {
		t.Errorf("announced %q, want it to contain %q", claimed.Line, want)
	}
	var got Message
	decode(t, r.asAgent("helper", "GET", "/v1/messages/"+claimed.IDs[0], ""), &got)
	if got.ReKind != kindQuestion || got.On != request.ID || got.Text != "the first" {
		t.Errorf("fetched %+v", got)
	}
}

func TestAKeyMakesASendIdempotentPerSenderAndSurvivesARestart(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	send := func(body string) (int, string) {
		response := r.asOperator("POST", "/v1/messages", body)
		var sent struct{ ID string }
		if response.StatusCode == 200 {
			decode(t, response, &sent)
		} else {
			response.Body.Close()
		}
		return response.StatusCode, sent.ID
	}
	code, first := send(`{"to":"agent:coder","from":"user:7","text":"hi","key":"discord-1"}`)
	if code != 200 {
		t.Fatalf("send: %d", code)
	}
	if _, again := send(`{"to":"agent:coder","from":"user:7","text":"hi","key":"discord-1"}`); again != first {
		t.Errorf("the same key sent a second message: %s and %s", first, again)
	}
	for _, body := range []string{
		`{"to":"agent:coder","from":"user:7","text":"another text","key":"discord-1"}`,
		`{"to":"agent:reviewer","from":"user:7","text":"hi","key":"discord-1"}`,
	} {
		if code, _ := send(body); code != http.StatusConflict {
			t.Errorf("the key again with another message: %d, want 409 (%s)", code, body)
		}
	}
	if _, other := send(`{"to":"agent:coder","from":"user:8","text":"hi","key":"discord-1"}`); other == first || other == "" {
		t.Errorf("another sender's key is its own: %q", other)
	}
	if n := len(r.srv.events.selectMessages(func(m Message) bool { return m.Kind == kindRequest })); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	for _, key := range []string{strings.Repeat("k", maxKeyLength+1), "with space", "tab\t"} {
		body := fmt.Sprintf(`{"to":"agent:coder","from":"user:7","text":"hi","key":%q}`, key)
		if code, _ := send(body); code != 400 {
			t.Errorf("key %q: %d, want 400", key, code)
		}
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := reopened.events.keyedMessage("user:7", "discord-1"); !ok || id != first {
		t.Errorf("after a restart the key is %q, %v", id, ok)
	}
}

func TestAUserResolvesOnlyWhatIsAddressedToThemAndTheOperatorAnything(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	response := r.asOperator("POST", "/v1/messages", `{"to":"agent:coder","from":"user:7","text":"deploy"}`)
	var sent struct{ ID string }
	decode(t, response, &sent)
	r.srv.fetch(testID("coder"), sent.ID)
	question, err := r.srv.ask(testID("coder"), sent.ID, "where?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.srv.resolveForPerson("user:8", question, "prod", "done", ""); statusOf(t, err) != http.StatusBadRequest {
		t.Errorf("another user answered: %v", err)
	}
	if _, _, err := r.srv.resolveForPerson("user:7", question, "staging", "done", ""); err != nil {
		t.Errorf("the user it asked: %v", err)
	}
	other, _ := r.srv.ask(testID("coder"), sent.ID, "and then?", nil)
	if _, _, err := r.srv.resolveForPerson("operator", other, "nothing", "done", ""); err != nil {
		t.Errorf("the operator answers for anyone: %v", err)
	}
}

func TestAKeyedAnswerIsResolvedOnceAndASecondAnswerSaysItWasAnsweredAlready(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	response := r.asOperator("POST", "/v1/messages", `{"to":"agent:coder","from":"user:7","text":"deploy","key":"discord-1"}`)
	var sent struct{ ID string }
	decode(t, response, &sent)
	r.srv.fetch(testID("coder"), sent.ID)
	question, err := r.srv.ask(testID("coder"), sent.ID, "where?", []string{"staging", "production"})
	if err != nil {
		t.Fatal(err)
	}
	type resolved struct {
		ID      string
		Already bool
	}
	answer := func(body string) (int, resolved) {
		response := r.asOperator("POST", "/v1/messages/"+question+"/resolve", body)
		var got resolved
		if response.StatusCode == http.StatusOK {
			decode(t, response, &got)
		} else {
			response.Body.Close()
		}
		return response.StatusCode, got
	}
	code, first := answer(`{"actor":"user:7","text":"staging","key":"click-1"}`)
	if code != http.StatusOK || first.ID == "" || first.Already {
		t.Fatalf("answer: %d %+v", code, first)
	}
	if code, again := answer(`{"actor":"user:7","text":"staging","key":"click-1"}`); code != http.StatusOK || again != first {
		t.Errorf("a retry: %d %+v, want %+v", code, again, first)
	}
	if code, second := answer(`{"actor":"user:7","text":"production","key":"click-2"}`); code != http.StatusOK || second != (resolved{first.ID, true}) {
		t.Errorf("a second answer: %d %+v, want the first, already", code, second)
	}
	for _, body := range []string{
		`{"actor":"user:7","text":"production","key":"click-1"}`,                   // the key again, another answer
		`{"actor":"user:7","text":"staging","outcome":"declined","key":"click-1"}`, // another outcome
		`{"actor":"user:7","text":"staging","key":"discord-1"}`,                    // the key of what the user sent
	} {
		if code, _ := answer(body); code != http.StatusConflict {
			t.Errorf("%s: %d, want 409", body, code)
		}
	}
	if code, _ := answer(`{"actor":"user:7","text":"staging","key":"with space"}`); code != http.StatusBadRequest {
		t.Errorf("a key that is not one: %d, want 400", code)
	}
	resolutions := r.srv.events.selectMessages(func(m Message) bool { return m.Kind == kindResolution && m.Re == question })
	if len(resolutions) != 1 || resolutions[0].Text != "staging" {
		t.Errorf("resolutions = %+v, want one, staging", resolutions)
	}

	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	if id, already, err := reopened.resolveForPerson("user:7", question, "staging", "done", "click-1"); err != nil || id != first.ID || already {
		t.Errorf("a retry after a restart: %s, %v, %v", id, already, err)
	}
	if id, already, err := reopened.resolveForPerson("user:7", question, "later", "done", ""); err != nil || id != first.ID || !already {
		t.Errorf("a second answer after a restart: %s, %v, %v", id, already, err)
	}
}

func TestAMessageSomeoneElseResolvedIsAConflictForTheNextPerson(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	response := r.asOperator("POST", "/v1/messages", `{"to":"agent:coder","from":"user:7","text":"deploy"}`)
	var sent struct{ ID string }
	decode(t, response, &sent)
	r.srv.fetch(testID("coder"), sent.ID)
	question, _ := r.srv.ask(testID("coder"), sent.ID, "where?", nil)
	if _, _, err := r.srv.resolveForPerson("operator", question, "staging", "done", ""); err != nil {
		t.Fatal(err)
	}
	if _, already, err := r.srv.resolveForPerson("user:7", question, "production", "done", ""); statusOf(t, err) != http.StatusConflict || already {
		t.Errorf("the operator answered first: %v, %v, want 409", already, err)
	}
}

func TestReadingEventsStartsAtTheEndForANegativeSeqAndAtTheStartPastTheEnd(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	r.request("coder", "one")
	last := r.srv.events.start(-1)
	if last == 0 {
		t.Fatal("no events")
	}
	if got := r.srv.events.start(last + 10); got != 0 {
		t.Errorf("past the end: %d, want 0 (a log that began again)", got)
	}
	if got := r.srv.events.start(last - 1); got != last-1 {
		t.Errorf("inside the log: %d", got)
	}
}

func TestOnlyWhatComesNextBeginsBySayingWhereThatIs(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	r.request("coder", "one")
	last := r.srv.events.start(-1)
	var start struct {
		Type string
		Seq  int
	}
	decode(t, r.asOperator("GET", "/v1/events?after=-1", ""), &start)
	if start.Type != "start" || start.Seq != last {
		t.Errorf("first line = %+v, want start at %d", start, last)
	}
	var first struct{ Type string }
	decode(t, r.asOperator("GET", "/v1/events?after=0", ""), &first)
	if first.Type == "start" {
		t.Error("reading from a seq has no start line")
	}
}

func TestArchivingAMessageKeepsItListableWithoutAnsweringOrNotifyingTheAgent(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	request := r.fromUser("deploy it?")
	question, err := r.srv.ask(testID("coder"), request, "to staging or production?", []string{"staging", "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if _, waiting := r.srv.overlay(testID("coder")); !waiting {
		t.Fatal("setup: the question is not waiting")
	}
	before := len(r.srv.events.all())
	archive := func(actor string) int {
		t.Helper()
		response := r.asOperator("POST", "/v1/messages/"+question+"/archive", `{"actor":"`+actor+`"}`)
		response.Body.Close()
		return response.StatusCode
	}
	if code := archive("user:8"); code != http.StatusBadRequest {
		t.Errorf("another user archiving it = %d, want 400", code)
	}
	if code := archive("user:7"); code != http.StatusNoContent {
		t.Fatalf("archive = %d", code)
	}
	events := r.srv.events.all()[before:]
	if len(events) != 1 || events[0].Type != "archived" || events[0].ID != question || events[0].Actor != "user:7" {
		t.Errorf("archiving wrote %+v, want one archived event only", events)
	}
	m, _ := r.srv.events.message(question)
	if !m.Archived || m.State == stateResolved {
		t.Errorf("archived message = %+v", m)
	}
	if _, waiting := r.srv.overlay(testID("coder")); waiting {
		t.Error("an archived question still counts as waiting")
	}
	sent := r.srv.sentBy(testID("coder"))
	if len(sent) != 1 || sent[0].ID != question || !sent[0].Archived {
		t.Errorf("sent = %+v; the agent must still list the archived message", sent)
	}
	// It is idempotent, and the list of open messages omits it while --all keeps it with archived.
	if code := archive("user:7"); code != http.StatusNoContent {
		t.Errorf("archiving it again = %d", code)
	}
	if got := len(r.srv.events.all()) - before; got != 1 {
		t.Errorf("archiving it again wrote %d events, want 1", got)
	}
	response := r.asOperator("GET", "/v1/messages?all=1&agent="+testID("coder"), "")
	var all []Message
	decode(t, response, &all)
	found := false
	for _, m := range all {
		if m.ID == question {
			found = m.Archived
		}
	}
	if !found {
		t.Errorf("--all did not list the archived message with archived true: %+v", all)
	}
	response = r.asOperator("GET", "/v1/messages?agent="+testID("coder"), "")
	var open []Message
	decode(t, response, &open)
	for _, m := range open {
		if m.ID == question {
			t.Errorf("the archived message is still listed as pending: %+v", m)
		}
	}
	// A restarted control sidecar rebuilds archived from the event log.
	again, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.events.message(question); !ok || !got.Archived {
		t.Errorf("after restart: %+v, %v", got, ok)
	}
}

func TestAnArchivedMessageCanStillBeAnsweredOrHaveItsAgentRemoved(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	request := r.fromUser("deploy it?")
	question, err := r.srv.ask(testID("coder"), request, "to staging or production?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.srv.archiveForPerson("user:7", question); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.srv.resolveForPerson("user:7", question, "staging", "done", ""); err != nil {
		t.Fatalf("answering an archived question: %v", err)
	}
	m, _ := r.srv.events.message(question)
	if m.State != stateResolved || !m.Archived {
		t.Errorf("archived then answered = %+v", m)
	}
	if _, waiting := r.srv.overlay(testID("coder")); waiting {
		t.Error("an archived, answered question still waits")
	}

	secondRequest := r.fromUser("again?")
	second, err := r.srv.ask(testID("coder"), secondRequest, "sure?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.srv.archiveForPerson("user:7", second); err != nil {
		t.Fatal(err)
	}
	if err := r.srv.retire(testID("coder"), "coder"); err != nil {
		t.Fatal(err)
	}
	m, _ = r.srv.events.message(second)
	if m.State != stateResolved || !m.Archived || m.Outcome != "failed" {
		t.Errorf("archived then removed = %+v", m)
	}
	r.srv.events.mu.Lock()
	negative := r.srv.events.waiting[testID("coder")] < 0 || r.srv.events.open[testID("coder")] < 0
	r.srv.events.mu.Unlock()
	if negative {
		t.Error("an owed counter went negative")
	}
}

func TestAnArchivedRequestDoesNotFillTheRecipientsOpenCap(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	response := r.asOperator("PUT", "/v1/people", `{"user:7":{"name":"Joe"}}`)
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("put people = %d", response.StatusCode)
	}
	var first string
	for i := 0; i < maxOpenPerRecipient; i++ {
		m, _, err := r.srv.send(sendRequest{From: "agent:" + testID("coder"), To: "user:7", Subject: "ask", Text: fmt.Sprintf("ask %d", i)})
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if i == 0 {
			first = m.ID
		}
	}
	if _, _, err := r.srv.send(sendRequest{From: "agent:" + testID("coder"), To: "user:7", Subject: "ask", Text: "over the cap"}); statusOf(t, err) != http.StatusConflict {
		t.Errorf("over the cap = %v, want a conflict", err)
	}
	if err := r.srv.archiveForPerson("user:7", first); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.srv.send(sendRequest{From: "agent:" + testID("coder"), To: "user:7", Subject: "ask", Text: "after the archive"}); err != nil {
		t.Errorf("after archiving one the recipient makes room: %v", err)
	}
}

func TestCompactionDropsArchivedMessagesAsClosed(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	request := r.fromUser("deploy it?")
	question, err := r.srv.ask(testID("coder"), request, "which one?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.srv.archiveForPerson("user:7", question); err != nil {
		t.Fatal(err)
	}
	age(r.srv.events, messageRetention+time.Hour)
	compactNow(t, r.srv.events)
	for _, server := range []*server{r.srv, mustServer(t, r.srv.dir)} {
		if _, ok := server.events.message(question); ok {
			t.Error("an archived message older than retention stayed in the log")
		}
		if _, ok := server.events.message(request); !ok {
			t.Error("the open request was dropped with its archived question")
		}
	}
}
