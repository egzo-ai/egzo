// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package access

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/internal/config"
)

func sample() Access {
	return Access{
		Profile: "team", Allow: []string{"example.com"}, OtherHosts: OtherHosts,
		Services: []Service{
			{Name: "github", Hosts: []string{"github.com", "api.github.com"}, Credential: Placeholder, Variable: "GH_TOKEN", Headers: []string{"Authorization"},
				GitCredentialHelper: true, How: How(Service{Name: "github", Credential: Placeholder, Variable: "GH_TOKEN", Headers: []string{"Authorization"}, GitCredentialHelper: true})},
			{Name: "site", Hosts: []string{"httpbin.org"}, Credential: Placeholder, Variable: "SITE_PASSWORD", Fields: []string{"password"},
				How: How(Service{Name: "site", Credential: Placeholder, Variable: "SITE_PASSWORD", Fields: []string{"password"}})},
		},
		SSH: []string{"prod"},
	}
}

func TestChangesSaysWhatWasAddedAndTakenAway(t *testing.T) {
	before := sample()
	after := sample()
	after.Allow = append(after.Allow, "pypi.org")
	after.SSH = nil
	after.Services = after.Services[:1]
	got := Changes(before, after)
	for _, want := range []string{"hosts now allowed: pypi.org", "ssh servers no longer allowed: prod", "services no longer allowed: site (httpbin.org)"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not say %q", got, want)
		}
	}
	if Changes(before, sample()) != "" {
		t.Error("nothing changed, nothing said")
	}
	moved := sample()
	moved.Services[1].Fields = []string{"pass"}
	if Equal(before, moved) || !strings.Contains(How(moved.Services[1]), "field pass") {
		t.Error("a placeholder that goes in another field is a change the agent is told of")
	}
	other := sample()
	other.Services[1].Paths = []string{"/api/"}
	if Changes(before, other) == "" || Equal(before, other) {
		t.Error("a service whose paths changed is a change the agent is told of")
	}
}

func TestTextNamesEverythingAndNeverASecretReference(t *testing.T) {
	text := sample().Text()
	for _, want := range []string{"egress profile: team", "example.com", "github.com", "$GH_TOKEN", "credential helper", "$SITE_PASSWORD", "ssh servers: prod", OtherHosts} {
		if !strings.Contains(text, want) {
			t.Errorf("the text lacks %q:\n%s", want, text)
		}
	}
}

func jobProfile() *config.ResolvedProfile {
	return &config.ResolvedProfile{
		Allow: []string{"example.com"},
		Services: map[string]*config.ResolvedService{
			"github": {Hosts: []string{"github.com", "api.github.com"}, Placeholder: "GH_TOKEN", Headers: []string{"Authorization"},
				Credential:          &config.Credential{Method: config.MethodSecret, Secret: "env/GH_TOKEN"},
				GitCredentialHelper: &config.GitCredentialHelper{Username: "x-access-token"}},
			"site": {Hosts: []string{"httpbin.org"}, Placeholder: "SITE_PASSWORD", Fields: []string{"password"},
				Credential: &config.Credential{Method: config.MethodSecret, Secret: "env/SITE_PASSWORD"}},
			"docs":  {Hosts: []string{"docs.example.com"}, Inspect: true},
			"login": {Hosts: []string{"example.org"}, Credential: &config.Credential{Method: config.MethodOAuth, TokenURL: "https://example.org/token"}},
		},
		SSH: map[string]*config.ResolvedSSH{
			"prod":    {Host: "prod.example.com", Port: 22, User: "deploy", Key: "env/PROD_SSH_KEY", HostKey: "SHA256:" + strings.Repeat("a", 43)},
			"staging": {Host: "staging.example.com", Port: 22, User: "deploy", Key: "env/PROD_SSH_KEY", HostKey: "SHA256:" + strings.Repeat("a", 43)},
		},
	}
}

func TestJobOfMarksRequestableServicesAndDescribesHowAJobUsesThem(t *testing.T) {
	profile := jobProfile()
	view := JobOf("prod", profile, map[string]string{"github": "push to the deploy repo"})
	if view.Profile != "prod" || !slices.Equal(view.Allow, []string{"example.com"}) || view.OtherHosts != OtherHosts {
		t.Errorf("profile = %+v", view)
	}
	if !slices.Equal(view.SSH, []string{"prod", "staging"}) {
		t.Errorf("ssh = %v", view.SSH)
	}
	if len(view.Services) != 4 {
		t.Fatalf("services = %+v", view.Services)
	}
	byName := map[string]JobService{}
	for _, s := range view.Services {
		byName[s.Name] = s
	}
	github := byName["github"]
	if !github.Requestable || github.Description != "push to the deploy repo" || github.Credential != Placeholder || github.Variable != "GH_TOKEN" ||
		!slices.Equal(github.Headers, []string{"Authorization"}) || github.GitCredentialHelper {
		t.Errorf("the requestable service = %+v", github)
	}
	for _, want := range []string{"$GH_TOKEN", "job's stand-in", "made for this job alone", "request names this service", "person approves", "header Authorization"} {
		if !strings.Contains(github.How, want) {
			t.Errorf("the job's how lacks %q: %q", want, github.How)
		}
	}
	if strings.Contains(github.How, "your requests") || strings.Contains(github.How, "credential helper") {
		t.Errorf("the job's how speaks of an agent: %q", github.How)
	}
	site := byName["site"]
	if site.Requestable || site.Credential != None || site.Variable != "" || len(site.Fields) != 0 || len(site.Description) != 0 {
		t.Errorf("a service outside the job's allowlist is not requestable: %+v", site)
	}
	for _, want := range []string{"reachable", "no credential", `` + `"site"`} {
		if !strings.Contains(site.How, want) {
			t.Errorf("how the job sees a service it cannot request lacks %q: %q", want, site.How)
		}
	}
	if docs := byName["docs"]; docs.Requestable || docs.Credential != None || !strings.Contains(docs.How, "no credential") {
		t.Errorf("a bare host outside the allowlist = %+v", docs)
	}
	if login := byName["login"]; login.Requestable || login.Credential != None || strings.Contains(login.How, "sign in") {
		t.Logf("the sign-in service outside the allowlist = %+v", login)
	}

	raw, _ := json.Marshal(view)
	for _, secret := range []string{"env/", "GH_TOKEN=", "SITE_PASSWORD=", "PROD_SSH_KEY", "PRIVATE KEY"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the job view carries %q: %s", secret, raw)
		}
	}
}

func TestJobAndAgentViewsAndHubHostsComeFromOneDescription(t *testing.T) {
	profile := jobProfile()
	agentView := Of("prod", profile)
	jobView := JobOf("prod", profile, map[string]string{"github": "push to the deploy repo"})
	if agentView.Profile != jobView.Profile || !slices.Equal(agentView.Allow, jobView.Allow) || agentView.OtherHosts != jobView.OtherHosts ||
		!slices.Equal(agentView.SSH, jobView.SSH) {
		t.Errorf("the agent's view %+v and the job's %+v disagree on the profile", agentView, jobView)
	}
	if len(agentView.Services) != len(jobView.Services) {
		t.Fatalf("service lists differ: %+v / %+v", agentView.Services, jobView.Services)
	}
	for i := range agentView.Services {
		a, j := agentView.Services[i], jobView.Services[i]
		if a.Name != j.Name || !slices.Equal(a.Hosts, j.Service.Hosts) || !slices.Equal(a.Paths, j.Service.Paths) || a.Inspect != j.Service.Inspect {
			t.Errorf("service %d differs: agent %+v, job %+v", i, a, j)
		}
	}
	allowed, serviceHosts := ReachableHosts(agentView, profile)
	wantAllowed := []string{"example.com", "prod.example.com", "staging.example.com", "docs.example.com", "github.com", "api.github.com", "example.org", "httpbin.org"}
	if !slices.Equal(allowed, wantAllowed) {
		t.Errorf("allowed hosts = %v, want %v", allowed, wantAllowed)
	}
	for _, s := range jobView.Services {
		if !slices.Equal(serviceHosts[s.Name], s.Hosts) {
			t.Errorf("hosts of %s: hub %v, job view %v", s.Name, serviceHosts[s.Name], s.Hosts)
		}
		for _, host := range s.Hosts {
			if !slices.Contains(allowed, host) {
				t.Errorf("host %q of service %s is not an allowed host of the approval view: %v", host, s.Name, allowed)
			}
		}
	}
	// The job view and the agent's hosts come from the job's profile too: a change reaches both.
	profile.Allow = append(profile.Allow, "new.example.com")
	changed := JobOf("prod", profile, map[string]string{"github": "push to the deploy repo"})
	if changedSlices := changed.Allow; !slices.Equal(changedSlices, []string{"example.com", "new.example.com"}) {
		t.Errorf("an up that changed the profile did not reach the job view: %v", changedSlices)
	}
	changedAgent := Of("prod", profile)
	changedAllowed, _ := ReachableHosts(changedAgent, profile)
	if !slices.Contains(changedAllowed, "new.example.com") {
		t.Errorf("the approval view did not follow the profile: %v", changedAllowed)
	}
}
