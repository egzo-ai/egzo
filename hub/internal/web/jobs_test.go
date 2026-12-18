package web_test

import (
	"net/http"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func jobEvent(kind, id, agent, actor, state, reason string) links.Event {
	job := &hublink.JobEvent{
		Template: "prod-deploy", Image: "docker.io/library/alpine:3", Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Request: "the-request-hash", Egress: "prod", Timeout: "10m", Runtime: "kata",
		Resources: config.Resources{CPUs: 1.5, Memory: "512m", Pids: 64}, Command: []string{"./deploy.sh"},
		Files: []string{"deploy.sh"}, Secrets: []string{"env/DEPLOY_KEY"}, Services: []string{"db"}, State: state,
		Description: "deploy the release",
	}
	if kind == "job.denied" {
		job.DeniedReason = reason
	} else {
		job.Reason = reason
	}
	return links.Event{Type: kind, ID: id, AgentID: fake.IDOf(agent), AgentName: agent, Actor: actor, Job: job}
}

func TestTheJobsAPIApprovesDeniesAndKillsForAdminsAndOwnersOnly(t *testing.T) {
	r := newRig(t)
	web := r.link("web", "coder")
	web.SetAgent(agent("coder-1", "operator"))
	admin := r.browser()
	admin.signIn("admin")
	alice := r.browser()
	alice.signIn("alice")
	r.store.SetRole(ctx, r.id("web"), r.userID("alice"), rbac.User)

	ev := jobEvent("job.request", "j1", "coder-1", "agent:"+fake.IDOf("coder-1"), "pending", "")
	files := map[string]string{"deploy.sh": "#!/bin/sh\necho hi\n"}
	ev.Job.Bundle = files
	ev.Job.Request = hublink.JobEventHash(*ev.Job, files)
	request := ev.Job.Request
	web.SetJob("coder-1", "j1", *ev.Job)
	web.PushEvent(ev)
	r.waitFor("the inbox to count the job", func() bool {
		_, s := admin.get("/session")
		return s["inboxOpen"] == float64(1)
	})
	_, inbox := admin.get("/inbox")
	items := list(inbox, "items")
	if len(items) != 1 || items[0]["kind"] != "job" || items[0]["id"] != "j1" || at(json_(items[0]), "job", "template") != "prod-deploy" {
		t.Fatalf("inbox = %v", inbox)
	}
	if _, userInbox := alice.get("/inbox"); len(list(userInbox, "items")) != 0 {
		t.Errorf("a user's inbox = %v", userInbox)
	}

	path := "/p/" + r.id("web") + "/jobs"
	if code, _ := alice.get(path + "/j1"); code != http.StatusForbidden {
		t.Errorf("a user reading the approval view = %d", code)
	}
	code, out := admin.get(path + "/j1")
	if code != http.StatusOK {
		t.Fatalf("the approval view = %d %v", code, out)
	}
	job, _ := at(out, "job").(map[string]any)
	if at(json_(job), "bundle", "deploy.sh") != "#!/bin/sh\necho hi\n" || at(json_(job), "secretDescriptions", "env/DEPLOY_KEY") != "SSH private key for deploy@prod, PEM" ||
		at(json_(job), "serviceDescriptions", "db") != "the production database" {
		t.Errorf("the approval view = %v", job)
	}
	if at(json_(job), "description") != "deploy the release" {
		t.Errorf("description = %v", at(json_(job), "description"))
	}
	if at(json_(job), "resources", "cpus") != 1.5 || at(json_(job), "resources", "memory") != "512m" || at(json_(job), "resources", "pids") != float64(64) {
		t.Errorf("resources = %v", at(json_(job), "resources"))
	}
	if hosts, _ := at(json_(job), "allowedHosts").([]any); len(hosts) != 4 || hosts[0] != "db.example.com" || hosts[1] != "prod.example.com" || hosts[2] != "github.com" || hosts[3] != "api.github.com" {
		t.Errorf("allowed hosts = %v", at(json_(job), "allowedHosts"))
	}
	if servers, _ := at(json_(job), "sshServers").([]any); len(servers) != 1 {
		t.Errorf("ssh servers = %v", at(json_(job), "sshServers"))
	} else if server, _ := servers[0].(map[string]any); server["name"] != "prod" || server["user"] != "deploy" || server["host"] != "prod.example.com" {
		t.Errorf("ssh server = %v", server)
	}
	if serviceHosts, _ := at(json_(job), "serviceHosts").(map[string]any); len(serviceHosts["github"].([]any)) != 2 {
		t.Errorf("service hosts = %v", at(json_(job), "serviceHosts"))
	}
	if code, _ := admin.post(path+"/j1/approve", map[string]string{"request": "wrong"}); code != http.StatusConflict {
		t.Errorf("approving with a wrong hash = %d", code)
	}
	if err := r.store.SetRole(ctx, r.id("web"), r.userID("alice"), rbac.User); err != nil {
		t.Fatal(err)
	}
	if code, _ := alice.post(path+"/j1/approve", map[string]string{"request": request}); code != http.StatusForbidden {
		t.Errorf("a user approving = %d", code)
	}
	if code, out := admin.post(path+"/j1/approve", map[string]string{"request": request}); code != http.StatusOK {
		t.Fatalf("approve = %d %v", code, out)
	}
	_, listed := admin.get(path)
	jobs := list(listed, "jobs")
	if len(jobs) != 1 || jobs[0]["state"] != "approved" || jobs[0]["actor"] == "" || jobs[0]["decidedAt"] == nil {
		t.Errorf("jobs = %v", listed)
	}
	if calls := web.Calls(); calls[len(calls)-1] != "approve_job j1 "+request+" user:"+r.userID("admin") {
		t.Errorf("the link heard %q", calls)
	}

	// Deny the next request with an optional reason.
	ev2 := jobEvent("job.request", "j2", "coder-1", "agent:"+fake.IDOf("coder-1"), "pending", "")
	web.SetJob("coder-1", "j2", *ev2.Job)
	web.PushEvent(ev2)
	r.waitFor("the second job", func() bool {
		_, l := admin.get(path)
		return len(list(l, "jobs")) == 2
	})
	if code, out := admin.post(path+"/j2/deny", map[string]string{"request": "the-request-hash", "denied_reason": "not today"}); code != http.StatusOK {
		t.Fatalf("deny = %d %v", code, out)
	}
	if calls := web.Calls(); calls[len(calls)-1] != "deny_job j2 the-request-hash user:"+r.userID("admin")+" not today" {
		t.Errorf("the link heard %q", calls)
	}

	// Kill only a running job.
	ev3 := jobEvent("job.running", "j3", "coder-1", "egzo", "running", "")
	web.SetJob("coder-1", "j3", *ev3.Job)
	web.PushEvent(ev3)
	r.waitFor("the running job", func() bool {
		_, out := admin.get(path + "/j3")
		return at(out, "job", "state") == "running"
	})
	if code, _ := admin.post(path+"/j2/kill", map[string]string{"request": "the-request-hash"}); code != http.StatusConflict {
		t.Errorf("killing a denied job = %d", code)
	}
	if code, out := admin.post(path+"/j3/kill", map[string]string{"request": "the-request-hash"}); code != http.StatusOK {
		t.Fatalf("kill = %d %v", code, out)
	}
	if calls := web.Calls(); calls[len(calls)-1] != "kill_job j3 the-request-hash user:"+r.userID("admin") {
		t.Errorf("the link heard %q", calls)
	}
	if code, out := admin.get(path + "/j3"); code != http.StatusOK || at(out, "job", "killedBy") != "user:"+r.userID("admin") || at(out, "job", "killedAt") == nil {
		t.Errorf("the killed job = %d %v", code, out)
	}
}

func TestJobEventsOfALinkWithoutJobsAreNotListed(t *testing.T) {
	r := newRig(t)
	f := fake.New("off", "laptop", "coder")
	f.SetFeaturesOff([]string{"jobs"})
	r.adopt(f)
	f.SetAgent(agent("coder-1", "operator"))
	b := r.browser()
	b.signIn("admin")
	f.PushEvent(jobEvent("job.request", "j1", "coder-1", "agent:"+fake.IDOf("coder-1"), "pending", ""))
	path := "/p/" + r.id("off") + "/jobs"
	if code, out := b.get(path); code != http.StatusOK || len(list(out, "jobs")) != 0 {
		t.Errorf("a job event from a link without jobs was listed: %d %v", code, out)
	}
	if code, out := b.get(path + "/j1"); code != http.StatusNotFound {
		t.Errorf("the approval view of an ignored job = %d %v", code, out)
	}
}
