// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- R-15: an agent cannot fill the control sidecar ------------------------------------------------------

func TestAFloodOfStateReportsIsBoundedButTheActivityStaysCorrect(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 1000; i++ {
		r.report("coder", `{"state":"working","tool_name":"Bash"}`)
	}
	r.report("coder", `{"state":"idle"}`)
	reports := 0
	for _, e := range r.srv.events.all() {
		if e.Type == "state" {
			reports++
		}
	}
	if reports > 400 {
		t.Errorf("%d state events were recorded from one burst", reports)
	}
	if got := r.srv.events.activity(testID("coder")); got != activityIdle {
		t.Errorf("activity = %q: dropping hook events must not lose the state change", got)
	}
}

func TestAFloodOfStatusLinesIsRefusedPastTheBudget(t *testing.T) {
	r := newRig(t)
	refused := 0
	for i := 0; i < 200; i++ {
		response := r.asAgent("coder", "POST", "/v1/status", `{"text":"x"}`)
		response.Body.Close()
		if response.StatusCode == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused < 100 {
		t.Errorf("only %d of 200 status lines were refused", refused)
	}
	other := r.asAgent("reviewer", "POST", "/v1/status", `{"text":"x"}`)
	other.Body.Close()
	if other.StatusCode != http.StatusNoContent {
		t.Errorf("one agent's flood limited another: %d", other.StatusCode)
	}
}

func TestUpdatesAreRateLimitedLikeMessages(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "work")
	r.srv.fetch(testID("coder"), id)
	var last error
	for i := 0; i < 100 && last == nil; i++ {
		_, last = r.srv.update(testID("coder"), id, "still going")
	}
	if statusOf(t, last) != http.StatusTooManyRequests {
		t.Errorf("100 updates in a burst were all accepted: %v", last)
	}
}

func TestTheBudgetRefillsWithTime(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	for i := 0; i < 1000 && r.srv.takeBudget("coder", "status", now); i++ {
	}
	if r.srv.takeBudget("coder", "status", now) {
		t.Fatal("the budget was never used up")
	}
	if !r.srv.takeBudget("coder", "status", now.Add(5*time.Second)) {
		t.Error("the budget did not refill")
	}
}

func appendMany(t *testing.T, s *store, n int, event Event) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := s.append(event); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheEventLogIsCompactedWhenItGrowsTooBig(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "keep me")
	r.srv.events.maxLogBytes = 20 << 10
	appendMany(t, r.srv.events, 400, Event{Type: "state", AgentID: testID("coder"), AgentName: "coder", Text: "working", Data: json.RawMessage(`{"tool_name":"Bash"}`)})
	appendMany(t, r.srv.events, 100, Event{Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: strings.Repeat("s", 100)})
	last, _ := r.srv.events.append(Event{Type: "activity", AgentID: testID("coder"), AgentName: "coder", Text: activityWorking})
	info, _ := os.Stat(filepath.Join(r.srv.dir, "events.jsonl"))
	if info.Size() > 40<<10 {
		t.Errorf("the log is %d bytes after compaction", info.Size())
	}
	if m, ok := r.srv.events.message(id); !ok || m.Text != "keep me" {
		t.Error("a message was lost in compaction")
	}
	if r.srv.events.activity(testID("coder")) != activityWorking {
		t.Error("the activity was lost")
	}
	event, _ := r.srv.events.append(Event{Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: "after"})
	if event.Seq <= last.Seq {
		t.Errorf("sequence went from %d to %d: it must only grow", last.Seq, event.Seq)
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := reopened.events.message(id); !ok || m.Text != "keep me" || reopened.events.activity(testID("coder")) != activityWorking {
		t.Error("the compacted log does not rebuild the same state")
	}
	statuses := reopened.agentStatuses()
	if len(statuses) == 0 || statuses[0].Status != "after" {
		t.Errorf("latest status lost: %+v", statuses)
	}
}

func TestCompactionKeepsAnInterruptThatIsStillPending(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	r.srv.events.maxLogBytes = 10 << 10
	r.asOperator("POST", "/v1/messages", `{"to":"agent:coder","text":"stop","interrupt":true}`).Body.Close()
	appendMany(t, r.srv.events, 300, Event{Type: "state", AgentID: testID("other"), AgentName: "other", Text: "working"})
	if !r.srv.events.interruptPending(testID("coder")) {
		t.Error("a pending interrupt was dropped by compaction")
	}
}

// age makes every event so far look as old as d: what compaction measures a message's age by.
func age(s *store, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.events {
		s.events[i].Time = s.events[i].Time.Add(-d)
	}
}

func compactNow(t *testing.T, s *store) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.compact(); err != nil {
		t.Fatal(err)
	}
}

func TestCompactionDropsClosedMessagesOlderThanTheRetentionAndKeepsWhatIsOpen(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	done := r.request("coder", "done long ago")
	r.srv.fetch(testID("coder"), done)
	reply, err := r.srv.resolve(testID("coder"), done, "did it", "done") // to the operator: nobody fetches it, it is closed once sent
	if err != nil {
		t.Fatal(err)
	}
	open := r.request("coder", "still open, long ago")
	age(r.srv.events, messageRetention+time.Hour)
	recent := r.request("coder", "done today")
	r.srv.fetch(testID("coder"), recent)
	if _, err := r.srv.resolve(testID("coder"), recent, "did it too", "done"); err != nil {
		t.Fatal(err)
	}
	compactNow(t, r.srv.events)

	for _, server := range []*server{r.srv, mustServer(t, r.srv.dir)} {
		for id, want := range map[string]bool{done: false, reply: false, open: true, recent: true} {
			if _, ok := server.events.message(id); ok != want {
				t.Errorf("message %s kept = %v, want %v", id, ok, want)
			}
		}
		for _, event := range server.events.all() {
			if event.ID == done || event.ID == reply {
				t.Errorf("an event of a dropped message is still in memory: %+v", event)
			}
		}
		if n := len(server.events.selectMessages(func(Message) bool { return true })); n != 3 {
			t.Errorf("%d messages in the live view, want the open one and today's request and reply", n)
		}
	}
}

func TestAFloodOfClosedMessagesKeepsTheLogAndMemoryWithinTheirBudget(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	r.srv.events.maxLogBytes = 200 << 10
	open := r.request("coder", "open all along")
	text := strings.Repeat("x", 8<<10)
	for i := 0; i < 200; i++ { // about 3.2 MB of requests and replies between two agents, all of them closed
		id, err := r.srv.sendFromAgent(testID("reviewer"), "agent:coder", "A subject", text, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.srv.fetch(testID("coder"), id)
		reply, err := r.srv.resolve(testID("coder"), id, text, "done")
		if err != nil {
			t.Fatal(err)
		}
		r.srv.fetch(testID("reviewer"), reply)
		r.srv.rateMu.Lock()
		r.srv.sends = nil
		r.srv.rateMu.Unlock()
	}
	info, _ := os.Stat(filepath.Join(r.srv.dir, "events.jsonl"))
	if info.Size() > r.srv.events.maxLogBytes {
		t.Errorf("the log is %d bytes, over its budget of %d", info.Size(), r.srv.events.maxLogBytes)
	}
	var inMemory int
	for _, event := range r.srv.events.all() {
		inMemory += len(event.Text)
	}
	if inMemory > int(r.srv.events.maxLogBytes) {
		t.Errorf("%d bytes of text in memory, over the log's budget", inMemory)
	}
	if n := len(r.srv.events.selectMessages(func(Message) bool { return true })); n > 30 {
		t.Errorf("%d messages in the live view", n)
	}
	if _, ok := r.srv.events.message(open); !ok {
		t.Error("an open request was dropped")
	}
}

func mustServer(t *testing.T, dir string) *server {
	t.Helper()
	s, err := newServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// --- R-16: state reports record what happened, not what was in it ------------------------------------------------

func TestAStateReportIsReducedToWhatTheSidecarNeeds(t *testing.T) {
	r := newRig(t)
	secret := "ghp_SECRETSECRETSECRETSECRET"
	r.report("coder", `{"state":"working","tool_name":"Read","tool_input":{"file_path":"/x/.env"},"tool_response":{"content":"TOKEN=`+secret+`"}}`)
	r.report("coder", `{"state":"working","prompt":"my password is `+secret+`"}`)
	r.report("coder", `{"state":"blocked","reason":"permission","transcript_path":"/x"}`)
	for _, e := range r.srv.events.all() {
		if strings.Contains(string(e.Data)+e.Text, secret) {
			t.Errorf("event %d (%s) holds what the tool or the user wrote: %s", e.Seq, e.Text, e.Data)
		}
	}
	var seen []string
	for _, e := range r.srv.events.all() {
		if e.Type == "state" {
			seen = append(seen, string(e.Data))
		}
	}
	joined := strings.Join(seen, " ")
	if !strings.Contains(joined, "Read") || !strings.Contains(joined, "permission") {
		t.Errorf("the tool name and the reason are what the stream is for: %s", joined)
	}
	if got := r.srv.events.activity(testID("coder")); got != activityBlocked {
		t.Errorf("activity = %q: the full payload must still drive the state", got)
	}
}

func TestSummarizeStateIgnoresUnusableAndHugeInput(t *testing.T) {
	if got := summarizeState([]byte("not json")); got != nil {
		t.Errorf("summary = %s", got)
	}
	long := `{"reason":"` + strings.Repeat("m", 5000) + `"}`
	if got := summarizeState([]byte(long)); len(got) > 700 {
		t.Errorf("summary is %d bytes", len(got))
	}
	if got := summarizeState([]byte(`{"tool_name":["not","a","string"]}`)); strings.Contains(string(got), "not") {
		t.Errorf("a non-string field was copied: %s", got)
	}
}

func TestAStateReportLargerThanTheBodyLimitStillDrivesTheActivity(t *testing.T) {
	r := newRig(t)
	huge := `{"state":"working","tool_name":"Read","tool_response":"` + strings.Repeat("x", 200<<10) + `"}`
	response := r.asAgent("coder", "POST", "/v1/state", huge)
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if r.srv.events.activity(testID("coder")) != activityWorking {
		t.Error("the report was lost because its payload was large")
	}
}

// --- R-18, R-19: the MCP endpoint and the server around it -----------------------------------------------

func TestTheMCPEndpointRefusesAHugeBody(t *testing.T) {
	r := newRig(t)
	request, _ := http.NewRequest("POST", r.agent.URL+"/mcp", bytes.NewReader(bytes.Repeat([]byte("x"), 3<<20)))
	request.SetBasicAuth("coder", r.token("coder"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err == nil {
		defer response.Body.Close()
		if response.StatusCode < 400 {
			t.Errorf("status = %d", response.StatusCode)
		}
	}
}

func TestToolCallsAreBoundToTheAgentThatMadeThemEvenWithOneSharedServer(t *testing.T) {
	r := newRig(t)
	r.project("coder", "reviewer")
	for _, who := range []string{"coder", "reviewer", "coder"} {
		session, err := r.mcpSession(who, r.token(who))
		if err != nil {
			t.Fatal(err)
		}
		call(t, session, "status", map[string]any{"text": "I am " + who})
		session.Close()
	}
	var got []string
	for _, e := range r.srv.events.all() {
		if e.Type == "status" {
			got = append(got, e.AgentName+":"+e.Text)
		}
	}
	want := []string{"coder:I am coder", "reviewer:I am reviewer", "coder:I am coder"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("statuses = %v, want %v", got, want)
	}
}

func TestTheAgentServerHasTimeoutsForSlowClients(t *testing.T) {
	server := agentServer(http.NotFoundHandler())
	if server.ReadHeaderTimeout == 0 || server.ReadTimeout == 0 || server.WriteTimeout == 0 || server.IdleTimeout == 0 {
		t.Errorf("timeouts = header %v read %v write %v idle %v", server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout, server.IdleTimeout)
	}
}

// --- R-19, R-20: the project key -------------------------------------------------------------------------

func TestTheProjectKeyIsReadOnceAndKept(t *testing.T) {
	r := newRig(t)
	first, err := r.srv.projectKey()
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(r.srv.dir, "key"))
	second, err := r.srv.projectKey()
	if err != nil || !bytes.Equal(first, second) {
		t.Errorf("the key was read from disk again (err = %v)", err)
	}
}

func TestAMalformedKeyFileIsAnErrorAndIsNeverReplaced(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "key"), []byte("short"), 0o600)
	srv, _ := newServer(dir)
	os.MkdirAll(filepath.Join(dir, "agents"), 0o755)
	os.WriteFile(filepath.Join(dir, "agents", testID("coder")), []byte(`{"name":"coder","nonce":"nonce"}`), 0o644)
	if _, err := srv.projectKey(); err == nil {
		t.Fatal("a malformed key was replaced with a new one: every token would change silently")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "key")); string(data) != "short" {
		t.Error("the malformed key file was overwritten")
	}
	response := httpGetToken(srv, testID("coder"))
	if response != http.StatusInternalServerError {
		t.Errorf("token endpoint status = %d", response)
	}
}

func httpGetToken(srv *server, agent string) int {
	recorder := newRecorder()
	srv.handler().ServeHTTP(recorder, mustRequest("GET", "/v1/tokens/"+agent, nil))
	return recorder.Code
}

func TestTheKeyIsCreatedOnceEvenWhenManyAskAtTheSameTime(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	keys := make([][]byte, 20)
	for i := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv, _ := newServer(dir) // twenty sidecars on one volume, as after a restart storm
			keys[i], _ = srv.projectKey()
		}()
	}
	wg.Wait()
	for i := range keys {
		if len(keys[i]) != 32 || !bytes.Equal(keys[i], keys[0]) {
			t.Fatalf("key %d differs: two tokens would disagree", i)
		}
	}
	info, _ := os.Stat(filepath.Join(dir, "key"))
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %v", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("left %s behind", e.Name())
		}
	}
}

// --- R-21: spec snapshots --------------------------------------------------------------------------------

func hashOf(body string) string { return sha256Hex([]byte(body)) }

func TestASnapshotMustMatchItsHashAndIsStoredExactly(t *testing.T) {
	r := newRig(t)
	body := "name: demo\n"
	if response := r.asOperator("PUT", "/v1/specs/"+hashOf(body), body); response.StatusCode != http.StatusNoContent {
		t.Fatalf("put: %d", response.StatusCode)
	}
	if response := r.asOperator("PUT", "/v1/specs/"+hashOf("other"), body); response.StatusCode != http.StatusBadRequest {
		t.Errorf("a body that is not the hash: %d", response.StatusCode)
	}
	got := r.asOperator("GET", "/v1/specs/"+hashOf(body), "")
	var out bytes.Buffer
	out.ReadFrom(got.Body)
	if out.String() != body {
		t.Errorf("stored %q", out.String())
	}
}

func TestAnOversizedSnapshotIsRefusedNotTruncated(t *testing.T) {
	r := newRig(t)
	body := strings.Repeat("x", maxSpecSize+1)
	response := r.asOperator("PUT", "/v1/specs/"+hashOf(body), body)
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", response.StatusCode)
	}
	if response := r.asOperator("GET", "/v1/specs/"+hashOf(body), ""); response.StatusCode != http.StatusNotFound {
		t.Errorf("a truncated snapshot was stored (%d)", response.StatusCode)
	}
}

func TestOldSnapshotsAreRetiredAndNoTemporaryFileIsLeft(t *testing.T) {
	r := newRig(t)
	for i := 0; i < maxSpecs+20; i++ {
		body := fmt.Sprintf("version: %d\n", i)
		r.asOperator("PUT", "/v1/specs/"+hashOf(body), body).Body.Close()
		time.Sleep(2 * time.Millisecond) // distinct modification times
	}
	entries, _ := os.ReadDir(filepath.Join(r.srv.dir, "specs"))
	if len(entries) != maxSpecs {
		t.Errorf("%d snapshots kept, want %d", len(entries), maxSpecs)
	}
	newest := fmt.Sprintf("version: %d\n", maxSpecs+19)
	if response := r.asOperator("GET", "/v1/specs/"+hashOf(newest), ""); response.StatusCode != http.StatusOK {
		t.Error("the newest snapshot was retired")
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".yaml") {
			t.Errorf("left %s behind", e.Name())
		}
	}
}

// --- R-22: limits and races in the message model ---------------------------------------------------------

func TestAFetchedMessageNeverGoesBackToAnnounced(t *testing.T) {
	s, _ := openStore(t.TempDir())
	s.append(Event{Type: "message", Actor: "operator", ID: "m1", Text: "x", Data: json.RawMessage(`{"to":"agent:coder","kind":"request"}`)})
	s.append(Event{Type: "fetched", AgentID: testID("coder"), AgentName: "coder", ID: "m1"})
	s.append(Event{Type: "announced", AgentID: testID("coder"), AgentName: "coder", ID: "m1", Data: json.RawMessage(`{"attempt":2,"deadline_ms":1}`)})
	if m, _ := s.message("m1"); m.State != stateFetched {
		t.Errorf("state = %s: an announcement that lost the race with the fetch undid it", m.State)
	}
}

func TestFetchingWhileAnnouncingNeverBreaksResolve(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	r.idle("coder")
	for i := 0; i < 40; i++ {
		id := r.request("coder", fmt.Sprintf("job %d", i))
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); r.claim(testID("coder"), time.Millisecond) }()
		go func() { defer wg.Done(); r.srv.fetch(testID("coder"), id) }()
		wg.Wait()
		r.srv.fetch(testID("coder"), id)
		if _, err := r.srv.resolve(testID("coder"), id, "done", "done"); err != nil {
			t.Fatalf("job %d: %v", i, err)
		}
		r.idle("coder")
	}
}

func TestTheOpenLimitHoldsUnderConcurrentSenders(t *testing.T) {
	r := newRig(t)
	names := make([]string, 60)
	for i := range names {
		names[i] = fmt.Sprintf("a%d", i)
	}
	r.project(append([]string{"target"}, names...)...)
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.srv.sendFromAgent(name, "agent:"+testID("target"), "A subject", "please", "", nil)
		}()
	}
	wg.Wait()
	open := r.srv.events.selectMessages(func(m Message) bool { return m.To == "agent:"+testID("target") && m.State != stateResolved })
	if len(open) > maxOpenPerRecipient {
		t.Errorf("%d requests are open for one agent, the limit is %d", len(open), maxOpenPerRecipient)
	}
}

func TestPeopleAreProtectedFromAFloodToo(t *testing.T) {
	r := newRig(t)
	r.project("coder", "b", "c", "d")
	accepted := 0
	for i := 0; i < 100; i++ {
		sender := []string{"coder", "b", "c", "d"}[i%4]
		if _, err := r.srv.sendFromAgent(sender, "operator", "A subject", "look", "", nil); err == nil {
			accepted++
		}
	}
	if accepted > maxOpenPerRecipient {
		t.Errorf("%d messages are waiting for the operator, the limit is %d", accepted, maxOpenPerRecipient)
	}
	answered := r.srv.events.selectMessages(func(m Message) bool { return m.To == "operator" && m.State != stateResolved })
	if len(answered) == 0 {
		t.Fatal("no message reached the operator")
	}
	r.srv.resolveForPerson("operator", answered[0].ID, "ok", "done", "")
	if _, err := r.srv.sendFromAgent(testID("b"), "operator", "A subject", "again", "", nil); err != nil {
		t.Errorf("a slot freed by an answer was not reusable: %v", err)
	}
}

func TestChoicesAreValidated(t *testing.T) {
	r := newRig(t)
	r.project("coder")
	id := r.request("coder", "ask me")
	r.srv.fetch(testID("coder"), id)
	cases := map[string][]string{
		"too many":      make([]string, maxChoices+1),
		"too long":      {strings.Repeat("c", maxChoiceLength+1)},
		"empty":         {""},
		"control chars": {"yes\x1b[2J"},
	}
	for name, choices := range cases {
		for i := range choices {
			if choices[i] == "" && name != "empty" {
				choices[i] = "ok"
			}
		}
		if _, err := r.srv.ask(testID("coder"), id, "which?", choices); statusOf(t, err) != http.StatusBadRequest {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := r.srv.ask(testID("coder"), id, "which?", []string{"yes", "no", "ask me later"}); err != nil {
		t.Errorf("ordinary choices were refused: %v", err)
	}
}

// --- R-23: sequence numbers and a damaged log ------------------------------------------------------------

func TestSequenceNumbersSurviveACorruptLine(t *testing.T) {
	dir := t.TempDir()
	good := func(seq int, text string) string {
		line, _ := json.Marshal(Event{Seq: seq, Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: text})
		return string(line)
	}
	os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(good(1, "a")+"\n{corrupt\n"+good(3, "c")+"\n"), 0o644)
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	event, _ := s.append(Event{Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: "d"})
	if event.Seq != 4 {
		t.Errorf("seq = %d, want 4: numbers must keep growing past a skipped line", event.Seq)
	}
	if s.skipped != 1 {
		t.Errorf("skipped = %d, want the damaged line counted", s.skipped)
	}
	seen := map[int]bool{}
	for _, e := range s.all() {
		if seen[e.Seq] {
			t.Errorf("sequence number %d is used twice", e.Seq)
		}
		seen[e.Seq] = true
	}
}

func TestAHalfWrittenLastLineDoesNotCorruptTheNextEvent(t *testing.T) {
	dir := t.TempDir()
	line, _ := json.Marshal(Event{Seq: 1, Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: "a"})
	os.WriteFile(filepath.Join(dir, "events.jsonl"), append(line, []byte("\n{\"seq\":2,\"type\":\"sta")...), 0o644)
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.append(Event{Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: "after the crash"})
	again, _ := openStore(dir)
	found := false
	for _, e := range again.all() {
		found = found || e.Text == "after the crash"
	}
	if !found {
		t.Error("the event written after a crash was glued to the half line and lost")
	}
}

func TestAVeryLongLineDoesNotStopTheSidecarFromStarting(t *testing.T) {
	dir := t.TempDir()
	line, _ := json.Marshal(Event{Seq: 2, Type: "status", AgentID: testID("coder"), AgentName: "coder", Text: "ok"})
	os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Repeat("x", 12<<20)+"\n"+string(line)+"\n"), 0o644)
	s, err := openStore(dir)
	if err != nil {
		t.Fatalf("a long line made the store refuse to open: %v", err)
	}
	if events := s.all(); len(events) != 1 || events[0].Text != "ok" {
		t.Errorf("events = %+v", events)
	}
}

// --- R-37: an agent stuck working is released ------------------------------------------------------------

func TestTheHolderCanReleaseAnAgentThatIsStuckWorking(t *testing.T) {
	r := newRig(t)
	r.report("coder", `{"state":"working"}`)
	response := r.asAgent("coder", "POST", "/v1/activity", `{"state":"idle","if":"working"}`)
	response.Body.Close()
	if got := r.srv.events.activity(testID("coder")); got != activityIdle {
		t.Errorf("activity = %q", got)
	}
}

func TestAConditionalIdleNeverOverridesABlockedAgent(t *testing.T) {
	r := newRig(t)
	r.report("coder", `{"state":"blocked","message":"Claude needs your permission"}`)
	response := r.asAgent("coder", "POST", "/v1/activity", `{"state":"idle","if":"working"}`)
	response.Body.Close()
	if got := r.srv.events.activity(testID("coder")); got != activityBlocked {
		t.Errorf("activity = %q: announcing into a permission dialog would answer it", got)
	}
}

// --- R-46: cost does not grow with the history ------------------------------------------------------------

func TestClaimAndFriendsStayFastWithALongHistory(t *testing.T) {
	r := newRig(t)
	r.project("coder", "other")
	r.srv.events.maxLogBytes = 1 << 40
	for i := 0; i < 60000; i++ {
		r.srv.events.memoryAppend(Event{Type: "state", AgentID: testID("other"), AgentName: "other", Text: "working"})
	}
	for i := 0; i < 6000; i++ {
		id := fmt.Sprintf("m%032d", i)
		r.srv.events.memoryAppend(Event{Type: "message", Actor: "operator", ID: id, Text: "x", AgentID: testID("other"), AgentName: "other", Data: json.RawMessage(`{"to":"agent:other","kind":"request"}`)})
		r.srv.events.memoryAppend(Event{Type: "resolved", Actor: "agent:other", ID: id, AgentID: testID("other"), AgentName: "other", Data: json.RawMessage(`{"outcome":"done"}`)})
	}
	r.idle("coder")
	start := time.Now()
	for i := 0; i < 300; i++ {
		r.claim(testID("coder"), time.Minute)
		r.srv.listFor(testID("coder"))
		r.srv.overlay(testID("coder"))
		r.srv.agentStatuses()
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("300 rounds took %v with a long history: the cost grows with it", elapsed)
	}
}

func TestStreamingFromASequenceDoesNotRescanTheWholeLog(t *testing.T) {
	s, _ := openStore(t.TempDir())
	for i := 0; i < 1000; i++ {
		s.memoryAppend(Event{Type: "status", AgentID: testID("a"), AgentName: "a", Text: "x"})
	}
	events, _ := s.since(990, "")
	if len(events) != 10 || events[0].Seq != 991 {
		t.Errorf("since(990) = %d events starting at %d", len(events), events[0].Seq)
	}
	filtered, _ := s.since(0, "nobody")
	if len(filtered) != 0 {
		t.Errorf("filter by agent returned %d events", len(filtered))
	}
}

func TestStartingNeverUndoesWhatTheHarnessAlreadyReported(t *testing.T) {
	r := newRig(t)
	r.idle("coder") // the harness's SessionStart arrived first
	r.asAgent("coder", "POST", "/v1/activity", `{"state":"starting","if_unset":true}`).Body.Close()
	if got := r.srv.events.activity(testID("coder")); got != activityIdle {
		t.Errorf("activity = %q", got)
	}
	r.asAgent("reviewer", "POST", "/v1/activity", `{"state":"starting","if_unset":true}`).Body.Close()
	if got := r.srv.events.activity(testID("reviewer")); got != activityStarting {
		t.Errorf("a first report was ignored: %q", got)
	}
}

func TestTheLineEgzoTypedIsRecordedButWhatAPersonTypedIsNot(t *testing.T) {
	line := "check egzo message m0123456789abcdef0123456789abcdef and handle the request for me."
	got := string(summarizeState([]byte(`{"prompt":"` + line + `"}`)))
	if !strings.Contains(got, "check egzo message m0123456789abcdef") {
		t.Errorf("the announcement is how the specs and the operator see what was typed: %s", got)
	}
	if got := summarizeState([]byte(`{"prompt":"egzo message with my password hunter2"}`)); got != nil {
		t.Errorf("a person's text that merely starts alike was recorded: %s", got)
	}
}

func TestCompactionKeepsOnlyTheNewestChangeOfEachExposedPort(t *testing.T) {
	s := newRig(t).srv.events
	for i := 0; i < 500; i++ {
		appendMany(t, s, 1, Event{Type: "exposed", AgentID: testID("coder"), AgentName: "coder", Text: "shop hub"})
		appendMany(t, s, 1, Event{Type: "unexposed", AgentID: testID("coder"), AgentName: "coder", Text: "shop"})
	}
	appendMany(t, s, 1, Event{Type: "exposed", AgentID: testID("coder"), AgentName: "coder", Text: "shop local"})
	appendMany(t, s, 1, Event{Type: "exposed", AgentID: testID("coder"), AgentName: "coder", Text: "api hub"})
	appendMany(t, s, 1, Event{Type: "unexposed", AgentID: testID("other"), AgentName: "other", Text: "shop"})
	compactNow(t, s)
	var kept []string
	for _, event := range s.events {
		if event.Type == "exposed" || event.Type == "unexposed" {
			kept = append(kept, event.AgentName+" "+event.Type+" "+event.Text)
		}
	}
	want := []string{"coder exposed shop local", "coder exposed api hub", "other unexposed shop"}
	if !slices.Equal(kept, want) {
		t.Errorf("%d exposure changes kept (last %q), want %q: an agent that exposes and closes a port in a loop grows the log forever", len(kept), kept[max(0, len(kept)-3):], want)
	}
}

func currentSpec(t *testing.T, r *rig) (int, string) {
	t.Helper()
	response := r.asOperator("GET", "/v1/specs/current", "")
	defer response.Body.Close()
	var out bytes.Buffer
	out.ReadFrom(response.Body)
	return response.StatusCode, strings.TrimSpace(out.String())
}

func TestTheCurrentSnapshotIsTheOneUpRecordedNotTheFirstByName(t *testing.T) {
	r := newRig(t)
	if status, current := currentSpec(t, r); status != http.StatusNoContent || current != "" {
		t.Errorf("no snapshot yet: %d %q, want 204 and nothing", status, current)
	}
	older, newer := "version: 1\n", "version: 2\n"
	if hashOf(newer) > hashOf(older) {
		older, newer = newer, older // the newer sorts first by name, as in issue 284
	}
	for _, body := range []string{older, newer} {
		r.asOperator("PUT", "/v1/specs/"+hashOf(body), body).Body.Close()
	}
	if _, current := currentSpec(t, r); current != hashOf(newer) {
		t.Errorf("storing a snapshot makes it current: %s, want %s", current, hashOf(newer))
	}

	// back to a configuration stored before: its snapshot is there already, and up says it is current again
	if response := r.asOperator("PUT", "/v1/specs/current", hashOf(older)); response.StatusCode != http.StatusNoContent {
		t.Fatalf("put current: %d", response.StatusCode)
	}
	if _, current := currentSpec(t, r); current != hashOf(older) {
		t.Errorf("current is %s, want the one up recorded, %s", current, hashOf(older))
	}

	if response := r.asOperator("PUT", "/v1/specs/current", hashOf("never stored")); response.StatusCode != http.StatusNotFound {
		t.Errorf("a snapshot that is not stored cannot be current: %d", response.StatusCode)
	}
	if response := r.asOperator("PUT", "/v1/specs/current", "../../etc"); response.StatusCode != http.StatusBadRequest {
		t.Errorf("an invalid hash: %d", response.StatusCode)
	}
	if _, current := currentSpec(t, r); current != hashOf(older) {
		t.Errorf("a refused put changed current to %s", current)
	}
}

func TestWithNoRecordTheCurrentSnapshotIsTheNewest(t *testing.T) {
	r := newRig(t)
	bodies := []string{"version: 1\n", "version: 2\n", "version: 3\n"}
	for _, body := range bodies {
		r.asOperator("PUT", "/v1/specs/"+hashOf(body), body).Body.Close()
	}
	if err := os.Remove(filepath.Join(r.srv.dir, "spec-current")); err != nil {
		t.Fatal(err)
	}
	newest := ""
	for i, body := range bodies {
		at := time.Now().Add(time.Duration(i-10) * time.Minute)
		if i == 1 {
			at = time.Now() // the newest is not the last by name or by order of writing
			newest = hashOf(body)
		}
		if err := os.Chtimes(filepath.Join(r.srv.dir, "specs", hashOf(body)+".yaml"), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, current := currentSpec(t, r); current != newest {
		t.Errorf("current is %s, want the newest, %s", current, newest)
	}
}

func TestTheCurrentSnapshotIsTheLastToBeRetired(t *testing.T) {
	r := newRig(t)
	first := "version: first\n"
	r.asOperator("PUT", "/v1/specs/"+hashOf(first), first).Body.Close()
	for i := 0; i < maxSpecs-1; i++ {
		body := fmt.Sprintf("version: %d\n", i)
		r.asOperator("PUT", "/v1/specs/"+hashOf(body), body).Body.Close()
		time.Sleep(2 * time.Millisecond)
	}
	r.asOperator("PUT", "/v1/specs/current", hashOf(first)).Body.Close()
	time.Sleep(2 * time.Millisecond)
	body := "version: one more\n"
	r.asOperator("PUT", "/v1/specs/"+hashOf(body), body).Body.Close()
	if response := r.asOperator("GET", "/v1/specs/"+hashOf(first), ""); response.StatusCode != http.StatusOK {
		t.Error("the snapshot up went back to was retired as the oldest")
	}
}
