package web_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/internal/proxy"
)

func TestTheServicesOfAProjectSayTheirCredentialByNameAndWhetherItWorks(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder", "reviewer")
	a := agent("coder-1", "operator")
	a.ID = "01JBX7Q0000000000000000000"
	r.fakes["web"].SetAgent(a)
	r.fakes["web"].AddAudit(links.AuditEvent{Time: time.Now().UTC(), Conn: "00000000000000c1", Protocol: proxy.HTTPS, Kind: proxy.KindRequest,
		Decision: proxy.OutcomeAllow, Agent: "coder-1", Instance: a.ID, Host: "api.github.com", Method: "GET", Path: "/user", Status: 401, Injected: "github"})
	b := r.browser()
	b.signIn("admin")
	var page json_
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, page = b.get("/p/" + r.id("web") + "/services"); len(list(page, "services")) == 3 && list(page, "services")[2]["state"] == "rejected" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	services := list(page, "services")
	if len(services) != 3 {
		t.Fatalf("services = %v", page)
	}
	github := services[2]
	if github["name"] != "github" || github["kind"] != "placeholder" || github["secret"] != "main/github/token" || github["state"] != "rejected" ||
		at(github, "use", "rejectedStatus") != float64(401) || !strings.Contains(github["text"].(string), "401") {
		t.Errorf("github = %v", github)
	}
	if claude := services[1]; claude["kind"] != "oauth" || at(claude, "signIn", "state") != "live" || claude["state"] != "live" {
		t.Errorf("claude = %v", claude)
	}
	templates := list(page, "templates")
	if len(templates) != 2 || templates[0]["name"] != "coder" || templates[0]["profile"] != "default" || templates[0]["signIn"] != nil {
		t.Errorf("templates = %v", templates)
	}

	r.fakes["web"].SetSignIn("claude", links.SignInStatus{State: "ended", Ended: "refused"})
	_, page = b.get("/p/" + r.id("web") + "/services")
	if got := list(page, "templates")[0]["signIn"]; got != "ended" {
		t.Errorf("a template whose sign-in ended: %v", got)
	}

	other := r.browser()
	other.signIn("mallory")
	if code, _ := other.get("/p/" + r.id("web") + "/services"); code != 404 {
		t.Errorf("a stranger: %d", code)
	}
}
