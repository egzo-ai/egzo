// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testJob         = "01JBX7Q0000000000000000002"
	testJobTemplate = "prod-deploy"
	testJobRequest  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testJobSecret   = "deploy-key-value"
	testOtherSecret = "other-key-value"
	testServiceKey  = "SERVICE-SECRET"
)

// jobRig is the rig with a policy that has one job template: `prod-deploy`, under the profile `jobnet`, which reaches
// example.com and swaps two services there. Only `echo` is in the template's allowlist.
func jobRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, nil)
	services := []Service{
		{Name: "echo", Hosts: []string{"example.com"}, Headers: []string{"X-Egzo-Secret"}, Secret: testServiceKey},
		{Name: "other", Hosts: []string{"example.com"}, Headers: []string{"X-Other"}, Secret: "OTHER-SECRET"},
	}
	policy := &Policy{
		Hash: "h", Project: testProject, SecretKey: testSecretKey,
		Profiles: map[string]Profile{"jobnet": {Services: services}},
		Jobs: map[string]JobPolicy{testJobTemplate: {
			Profile: "jobnet", TimeoutMs: (10 * time.Minute).Milliseconds(),
			Secrets:  map[string]string{"env/DEPLOY_KEY": testJobSecret, "env/OTHER_KEY": testOtherSecret},
			Services: []string{"echo"},
		}},
	}
	if err := r.proxy.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	return r
}

// mint binds a job credential for the test's approved request, and returns it.
func (r *rig) mint(t *testing.T, change func(*JobRequest)) JobBinding {
	t.Helper()
	request := JobRequest{Job: testJob, Template: testJobTemplate, Request: testJobRequest,
		Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"echo"}}
	if change != nil {
		change(&request)
	}
	binding, err := r.proxy.BindJob(request)
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

// fetch posts the job's one fetch of its secrets, with the given token and request hash.
func (r *rig) fetch(token, request string) *httptest.ResponseRecorder {
	return r.fetchAs(testJob, token, request)
}

// fetchAs is fetch, for the id the client names in its proxy credentials.
func (r *rig) fetchAs(job, token, request string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	post := httptest.NewRequest(http.MethodPost, JobSecretsPath, nil)
	post.RemoteAddr = "10.0.0.9:5555"
	post.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(job+":"+token)))
	post.Header.Set(JobRequestHeader, request)
	r.proxy.ServeHTTP(recorder, post)
	return recorder
}

// connectAs sends one CONNECT with the credentials the job's container would send, and returns the proxy's status.
func (r *rig) connectAs(job, token string) int {
	r.t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(r.front.URL, "http://"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close()
	authorization := base64.StdEncoding.EncodeToString([]byte(job + ":" + token))
	_, _ = io.WriteString(conn, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\nProxy-Authorization: Basic "+authorization+"\r\n\r\n")
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	return response.StatusCode
}

// events decodes every audit event the rig wrote.
func (r *rig) allEvents(t *testing.T) []Event {
	t.Helper()
	var out []Event
	for _, line := range strings.Split(strings.TrimSpace(r.audit.String()), "\n") {
		if line == "" {
			continue
		}
		var event Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		if err := event.Check(); err != nil {
			t.Errorf("the proxy wrote an event a reader refuses: %v", err)
		}
		out = append(out, event)
	}
	return out
}

func TestAJobCredentialIsCheckedAgainstTheLoadedPolicy(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	if binding.ID != testJob || binding.Template != testJobTemplate || binding.Profile != "jobnet" {
		t.Errorf("binding = %+v", binding)
	}
	if len(binding.Token) != 64 || binding.Token == "" {
		t.Errorf("token = %q, want 256 random bits", binding.Token)
	}
	if binding.Expires.Before(time.Now().Add(10 * time.Minute)) {
		t.Errorf("expires = %v: at least the job's timeout", binding.Expires)
	}
	if !slices.Equal(binding.Secrets, []string{"env/DEPLOY_KEY"}) || !slices.Equal(binding.Services, []string{"echo"}) {
		t.Errorf("approved = %v, %v", binding.Secrets, binding.Services)
	}

	cases := []struct {
		name   string
		change func(*JobRequest)
		says   string
	}{
		{"a secret the template does not allow", func(q *JobRequest) { q.Secrets = []string{"env/OTHER"} }, "is not one the job template allows"},
		{"a service the template does not allow", func(q *JobRequest) { q.Services = []string{"other"} }, "is not one the job template allows"},
		{"an unknown job template", func(q *JobRequest) { q.Template = "nope" }, `no job template "nope"`},
		{"a job id that is not a ULID", func(q *JobRequest) { q.Job = "job-1" }, "a job credential needs the job's id"},
		{"a request hash that is not a hash", func(q *JobRequest) { q.Request = "soon" }, "the hash of the approved request"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := jobRig(t)
			request := JobRequest{Job: "01JBX7Q0000000000000000003", Template: testJobTemplate, Request: testJobRequest}
			c.change(&request)
			if _, err := r.proxy.BindJob(request); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("BindJob = %v, want %q", err, c.says)
			}
		})
	}
}

func TestMintingTheSameApprovalAgainReturnsTheSameCredential(t *testing.T) {
	r := jobRig(t)
	first, second := r.mint(t, nil), r.mint(t, nil)
	if first.Token != second.Token || !first.Expires.Equal(second.Expires) {
		t.Errorf("a retried mint = %q, %v; want the credential already minted", second.Token, second.Expires)
	}
	if _, err := r.proxy.BindJob(JobRequest{Job: testJob, Template: testJobTemplate, Request: strings.Repeat("b", 64)}); !errors.Is(err, ErrJobConflict) {
		t.Errorf("another request for the same job = %v, want ErrJobConflict", err)
	}
}

// sendHeader sends a request with header set to value, and returns what the upstream saw in it.
func (r *rig) sendHeader(client *http.Client, header, value string) string {
	r.t.Helper()
	request, _ := http.NewRequest("GET", "https://example.com/v1/messages", nil)
	request.Header.Set(header, value)
	response, err := client.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	if got := body(r.t, response); got != "upstream says hello" {
		r.t.Errorf("body = %q", got)
	}
	return r.lastHeader().Get(header)
}

func TestAJobFetchesItsApprovedSecretsOnceAndEveryAttemptIsAudited(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)

	ok := r.fetch(binding.Token, testJobRequest)
	if ok.Code != http.StatusOK {
		t.Fatalf("fetch = %d: %s", ok.Code, ok.Body.String())
	}
	var got JobSecrets
	if err := json.Unmarshal(ok.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Job != testJob || got.Template != testJobTemplate || got.Secrets["env/DEPLOY_KEY"] != testJobSecret || len(got.Secrets) != 1 {
		t.Errorf("fetch = %+v", got)
	}

	again := r.fetch(binding.Token, testJobRequest)
	if again.Code != http.StatusForbidden || !strings.Contains(again.Body.String(), "already fetched") {
		t.Errorf("the second fetch = %d: %s", again.Code, again.Body.String())
	}

	var fetches []Event
	for _, event := range r.allEvents(t) {
		if event.Kind == KindFetch {
			fetches = append(fetches, event)
		}
		if strings.Contains(r.audit.String(), testJobSecret) {
			t.Fatal("the audit log holds the value of a job's secret")
		}
	}
	if len(fetches) != 2 {
		t.Fatalf("fetches in the audit = %d, want the fetch and the refusal", len(fetches))
	}
	allowed, denied := fetches[0], fetches[1]
	if allowed.Decision != OutcomeAllow || allowed.Job != testJob || allowed.JobTemplate != testJobTemplate || allowed.Agent != "" {
		t.Errorf("the fetch event = %+v", allowed)
	}
	if allowed.Protocol != HTTP {
		t.Errorf("the fetch event's protocol = %q: the fetch is plain HTTP on the proxy's data listener", allowed.Protocol)
	}
	if !slices.Equal(allowed.Secrets, []string{"env/DEPLOY_KEY"}) {
		t.Errorf("the fetch event's secrets = %v: names, once", allowed.Secrets)
	}
	if denied.Decision != OutcomeDeny || denied.Reason == nil || denied.Reason.Code != CodeJobSecrets || denied.Job != testJob {
		t.Errorf("the second fetch's event = %+v", denied)
	}
}

func TestAJobFetchesNothingForAnotherRequest(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)

	wrong := r.fetch(binding.Token, strings.Repeat("b", 64))
	if wrong.Code != http.StatusForbidden || !strings.Contains(wrong.Body.String(), "approved for") {
		t.Fatalf("a fetch for another request = %d: %s", wrong.Code, wrong.Body.String())
	}
	if ok := r.fetch(binding.Token, testJobRequest); ok.Code != http.StatusOK {
		t.Errorf("a wrong hash must not use the one fetch: the right one = %d: %s", ok.Code, ok.Body.String())
	}
	events := r.allEvents(t)
	if events[len(events)-2].Reason == nil || events[len(events)-2].Reason.Code != CodeJobHash {
		t.Errorf("the refusal's event = %+v", events[len(events)-2])
	}
}

func TestOnlyTheJobHoldsItsCredential(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	for _, token := range []string{"", "wrong", jobStandInFor(t, testJob, "echo")} {
		if got := r.fetch(token, testJobRequest); got.Code != http.StatusProxyAuthRequired {
			t.Errorf("fetch with token %q = %d, want 407", token, got.Code)
		}
	}
	// The job credential is no agent's: the agents' path does not know it.
	if profile, _ := r.proxy.authenticate(&Policy{Profiles: map[string]Profile{}}, testJob, binding.Token); profile != nil {
		t.Errorf("the agents' authenticate took a job credential: %v", profile)
	}
}

func TestAJobsStandInsAreForItsApprovedServicesOnly(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	standIns, ok := r.proxy.JobStandIns(testJob)
	if !ok || len(standIns) != 1 || standIns["echo"] != jobStandInFor(t, testJob, "echo") {
		t.Fatalf("JobStandIns = %v %v, want the approved echo service only", standIns, ok)
	}
	if _, ok := r.proxy.JobStandIns("01JBX7Q0000000000000000003"); ok {
		t.Error("an unknown job has no stand-ins")
	}

	client := r.client(testJob, binding.Token, r.ca.Cert)
	if got := r.sendHeader(client, "X-Egzo-Secret", standIns["echo"]); got != testServiceKey {
		t.Errorf("the job's stand-in for an approved service: upstream saw %q", got)
	}
	request, _ := http.NewRequest("GET", "https://example.com/v1", nil)
	request.Header.Set("X-Other", jobStandInFor(t, testJob, "other"))
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = body(t, response)
	if got := r.lastHeader().Get("X-Other"); got != jobStandInFor(t, testJob, "other") {
		t.Errorf("a service the job was not approved for was swapped: upstream saw %q", got)
	}
}

func TestAJobRunsUnderItsTemplatesProfileAndIsAuditedAsTheJob(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	client := r.client(testJob, binding.Token, r.ca.Cert)

	if got := r.sendHeader(client, "X-Egzo-Secret", jobStandInFor(t, testJob, "echo")); got != testServiceKey {
		t.Errorf("the job reached its profile's host: upstream saw %q", got)
	}
	events := r.allEvents(t)
	var connects []Event
	for _, event := range events {
		if event.Kind == KindConnect && event.Job == testJob {
			connects = append(connects, event)
		}
	}
	if len(connects) != 1 || connects[0].Decision != OutcomeAllow || connects[0].Profile != "jobnet" ||
		connects[0].JobTemplate != testJobTemplate || connects[0].Agent != "" {
		t.Fatalf("the job's connect events = %+v", connects)
	}
	if !strings.Contains(r.audit.String(), `"mode":"inject"`) {
		t.Errorf("the job's host is terminated to swap its stand-in:\n%s", r.audit.String())
	}
}

func TestRevokingAJobEndsItsCredential(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	if ids := r.proxy.BoundJobs(); !slices.Equal(ids, []string{testJob}) {
		t.Errorf("BoundJobs = %v", ids)
	}
	r.proxy.RevokeJob(testJob)
	if ids := r.proxy.BoundJobs(); len(ids) != 0 {
		t.Errorf("BoundJobs after revoke = %v", ids)
	}
	if got := r.fetch(binding.Token, testJobRequest); got.Code != http.StatusProxyAuthRequired {
		t.Errorf("a revoked credential fetches = %d, want 407", got.Code)
	}
	if _, ok := r.proxy.JobStandIns(testJob); ok {
		t.Error("a revoked job has no stand-ins")
	}
}

// TestRevokingAJobIsFinal: an id names one run. A revoke ends it, and the id is spent, so a link that retries an approval, or a
// bug that mints again after the end, cannot put a fresh credential and a fresh fetch back on an id that already ran.
func TestRevokingAJobIsFinal(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	r.proxy.RevokeJob(testJob)

	for name, request := range map[string]string{
		"the same approval again":    testJobRequest,
		"another request for the id": strings.Repeat("b", 64),
	} {
		_, err := r.proxy.BindJob(JobRequest{Job: testJob, Template: testJobTemplate, Request: request,
			Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"echo"}})
		if !errors.Is(err, ErrJobConflict) {
			t.Errorf("%s after the revoke = %v, want ErrJobConflict", name, err)
		}
	}
	if got := r.fetch(binding.Token, testJobRequest); got.Code != http.StatusProxyAuthRequired {
		t.Errorf("the old credential fetches after a refused re-mint = %d, want 407", got.Code)
	}
}

// TestAFetchCannotReadANewBindingForTheSameId is the race between the fetch and a re-mint of its id: the fetch authenticated one
// binding, and the one fetch must be that binding's, not whatever holds the id by the time it takes the lock.
func TestAFetchCannotReadANewBindingForTheSameId(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	policy := r.proxy.policy.Load()
	_, inFlight := r.proxy.jobFor(policy, testJob, binding.Token)
	if inFlight == nil {
		t.Fatal("the minted token does not authenticate")
	}

	// What a re-mint of the same id for another request would leave in the map. RevokeJob's tombstone refuses it through the
	// operator API; the lock must refuse it even if it were there.
	token, err := newJobToken()
	if err != nil {
		t.Fatal(err)
	}
	replacement := &JobBinding{ID: testJob, Template: testJobTemplate, Request: strings.Repeat("b", 64), Profile: "jobnet",
		Secrets: []string{"env/OTHER_KEY"}, Services: []string{"echo"}, Token: token, Expires: time.Now().Add(time.Hour), life: time.Hour}
	r.proxy.jobsMu.Lock()
	r.proxy.jobs[testJob] = replacement
	r.proxy.jobsMu.Unlock()

	values, reason := r.proxy.takeJobSecrets(policy, inFlight)
	if values != nil || reason == nil || reason.Code != CodeJob {
		t.Fatalf("the old credential's fetch = %v, %v: it must not read the new approval", values, reason)
	}
	if replacement.fetched {
		t.Error("the old credential used up the new approval's one fetch")
	}
	values, reason = r.proxy.takeJobSecrets(policy, replacement)
	if reason != nil || values["env/OTHER_KEY"] != testOtherSecret {
		t.Errorf("the new approval's own fetch = %v, %v", values, reason)
	}
}

// TestConcurrentFetchesServeTheSecretsOnce pins the one-fetch property under contention: the lock, not luck, decides the winner.
func TestConcurrentFetchesServeTheSecretsOnce(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	const fetches = 16
	codes := make([]int, fetches)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = r.fetch(binding.Token, testJobRequest).Code
		}(i)
	}
	wg.Wait()
	allowed := 0
	for _, code := range codes {
		if code == http.StatusOK {
			allowed++
		}
	}
	if allowed != 1 {
		t.Errorf("fetches = %v: exactly one wins, the rest are refused", codes)
	}
}

// TestARevokedJobsCredentialIsAuditedWithItsId is the trail an incident responder reads: a credential that keeps trying after its
// job ended, or one that never existed, is a denial that still says which job id the client named.
func TestARevokedJobsCredentialIsAuditedWithItsId(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	r.proxy.RevokeJob(testJob)
	const unknown = "01JBX7Q0000000000000000004"

	if got := r.fetch(binding.Token, testJobRequest); got.Code != http.StatusProxyAuthRequired {
		t.Errorf("a revoked credential fetches = %d, want 407", got.Code)
	}
	if got := r.connectAs(testJob, binding.Token); got != http.StatusProxyAuthRequired {
		t.Errorf("a revoked credential connects = %d, want 407", got)
	}
	if got := r.fetchAs(unknown, "nope", testJobRequest); got.Code != http.StatusProxyAuthRequired {
		t.Errorf("an unknown job fetches = %d, want 407", got.Code)
	}

	var denied []Event
	for _, event := range r.allEvents(t) {
		if event.Decision == OutcomeDeny {
			denied = append(denied, event)
		}
	}
	if len(denied) != 3 {
		t.Fatalf("denials = %+v, want the revoked fetch and connect and the unknown id", denied)
	}
	for _, event := range denied[:2] {
		if event.ClaimedJob != testJob || event.Job != "" || event.Agent != "" || event.Instance != "" {
			t.Errorf("the denial of a revoked credential = %+v: it names the claimed job id, and no proved one", event)
		}
	}
	if unknownEvent := denied[2]; unknownEvent.ClaimedJob != unknown || unknownEvent.Reason.Code != CodeJob {
		t.Errorf("the denial of an unknown job = %+v", unknownEvent)
	}
}

// TestAReloadDropsTheStandInOfAServiceTheJobTemplateNoLongerAllows: a mint fixes the approval, not what the live policy still
// allows, as takeJobSecrets re-checks the secrets; a reload that removes a service ends its stand-in at once.
func TestAReloadDropsTheStandInOfAServiceTheJobTemplateNoLongerAllows(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	reloaded := &Policy{
		Hash: "h2", Project: testProject, SecretKey: testSecretKey,
		Profiles: map[string]Profile{"jobnet": {Services: []Service{
			{Name: "echo", Hosts: []string{"example.com"}, Headers: []string{"X-Egzo-Secret"}, Secret: testServiceKey},
		}}},
		Jobs: map[string]JobPolicy{testJobTemplate: {
			Profile: "jobnet", TimeoutMs: (10 * time.Minute).Milliseconds(),
			Secrets: map[string]string{"env/DEPLOY_KEY": testJobSecret},
		}},
	}
	if err := r.proxy.SetPolicy(reloaded); err != nil {
		t.Fatal(err)
	}
	if standIns, ok := r.proxy.JobStandIns(testJob); !ok || len(standIns) != 0 {
		t.Errorf("JobStandIns after the reload = %v %v, want none: the job template no longer names echo", standIns, ok)
	}
	// The connect path filters with the same live services: no substitution, so the host is tunnelled and the credential stays put.
	live, known := liveJobServices(reloaded, &binding)
	if !known || len(live) != 0 {
		t.Errorf("liveJobServices after the reload = %v %v", live, known)
	}
	profile := reloaded.Profiles["jobnet"]
	if decision := approvedDecision(profile.Decide("example.com"), live); len(decision.Substitutions) != 0 || decision.Intercepted() {
		t.Errorf("the job would still have echo's credential swapped: %+v", decision)
	}
}

func TestAnExpiredJobCredentialIsRefused(t *testing.T) {
	r := jobRig(t)
	binding := r.mint(t, nil)
	r.proxy.jobsMu.Lock()
	r.proxy.jobs[testJob].Expires = time.Now().Add(-time.Second)
	r.proxy.jobsMu.Unlock()

	if got := r.fetch(binding.Token, testJobRequest); got.Code != http.StatusProxyAuthRequired {
		t.Errorf("an expired credential fetches = %d, want 407", got.Code)
	}
	if ids := r.proxy.BoundJobs(); len(ids) != 0 {
		t.Errorf("an expired credential stays bound: %v", ids)
	}
	events := r.allEvents(t)
	last := events[len(events)-1]
	if last.Kind != KindFetch || last.Decision != OutcomeDeny || last.Reason == nil || last.Reason.Code != CodeJob {
		t.Errorf("the refusal's event = %+v", last)
	}
	if last.ClaimedJob != testJob || last.Job != "" {
		t.Errorf("an expired credential's denial = %+v: it names the claimed job id", last)
	}
}

func TestAJobsDecisionKeepsOnlyItsApprovedServicesCredentials(t *testing.T) {
	profile := &Profile{Services: []Service{
		{Name: "echo", Hosts: []string{"example.com"}, Headers: []string{"X"}, Secret: "s"},
		{Name: "other", Hosts: []string{"example.com"}, Headers: []string{"X2"}, Secret: "s2"},
		{Name: "login", Hosts: []string{"example.com"}, OAuth: &OAuth{TokenURL: "https://example.com/token"}},
	}}
	decision := profile.Decide("example.com")
	if decision.OAuth == nil || len(decision.Substitutions) != 2 || len(decision.Endpoints) != 1 {
		t.Fatalf("the profile's decision = %+v", decision)
	}
	approved := approvedDecision(decision, []string{"echo"})
	if len(approved.Substitutions) != 1 || approved.Substitutions[0].Service != "echo" {
		t.Errorf("substitutions = %+v, want the approved echo only", approved.Substitutions)
	}
	if approved.OAuth != nil || len(approved.Endpoints) != 0 {
		t.Errorf("an unapproved OAuth service still injects: %+v", approved)
	}
	if len(decision.Substitutions) != 2 || decision.OAuth == nil {
		t.Errorf("the profile's decision was changed: %+v", decision)
	}
}

func TestAnExpiredCredentialIsSweptFromTheProxy(t *testing.T) {
	r := jobRig(t)
	r.mint(t, nil)
	r.proxy.jobsMu.Lock()
	r.proxy.jobs[testJob].Expires = time.Now().Add(-time.Second)
	r.proxy.jobsMu.Unlock()
	if ids := r.proxy.BoundJobs(); len(ids) != 0 {
		t.Errorf("an expired credential is still listed: %v", ids)
	}
	if _, ok := r.proxy.JobStandIns(testJob); ok {
		t.Error("an expired job still has stand-ins")
	}
}

// jobStandInFor is a job's stand-in for a service, under the rig's secret key: what the proxy swaps for the service's credential.
func jobStandInFor(t *testing.T, job, service string) string {
	t.Helper()
	return agentStandIn(job, service)
}
