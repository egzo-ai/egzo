package web_test

import (
	"slices"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func TestTheResourcesOfAProjectsAgentsSayTheirRuntimeLimitsAndUsage(t *testing.T) {
	r := newRig(t)
	f := r.link("web", "coder")
	cpus := 0.4
	for _, name := range []string{"coder-1", "coder-2", "coder-3"} {
		f.SetAgent(links.Agent{Name: name, Template: "coder", State: "running", Actor: "operator"})
	}
	f.SetResources(
		links.Resources{AgentID: fake.IDOf("coder-1"), AgentName: "coder-1", Runtime: "docker/runc", Memory: 4 << 30, CPUs: 2, Usage: &links.Usage{Memory: 312 << 20, CPUs: &cpus}},
		links.Resources{AgentID: fake.IDOf("coder-2"), AgentName: "coder-2", Runtime: "docker/kata\x1b[31m"},
		links.Resources{AgentID: fake.IDOf("coder-3"), AgentName: "coder-3", Runtime: "podman", Memory: -1, Usage: &links.Usage{Memory: 1 << 20}},
	)
	b := r.browser()
	b.signIn("admin")
	var code int
	var page json_
	r.waitFor("the hub to hear of the agents", func() bool {
		code, page = b.get("/p/" + r.id("web") + "/resources")
		return len(list(page, "resources")) == 3
	})
	rows := list(page, "resources")
	if code != 200 || len(rows) != 3 {
		t.Fatalf("%d %v", code, page)
	}
	if a := rows[0]; a["agent"] != fake.IDOf("coder-1") || a["runtime"] != "docker/runc" || a["memory"] != float64(4<<30) || a["cpus"] != float64(2) ||
		at(a, "usage", "memory") != float64(312<<20) || at(a, "usage", "cpus") != 0.4 {
		t.Errorf("a running agent: %v", a)
	}
	if a := rows[1]; a["usage"] != nil || a["memory"] != float64(0) || a["runtime"] == "docker/kata\x1b[31m" {
		t.Errorf("a stopped agent, with no limit and a runtime that is not text: %v", a)
	}
	if a := rows[2]; a["memory"] != float64(0) || at(a, "usage", "cpus") != nil {
		t.Errorf("what a link may not say, and a usage with no CPU (Podman): %v", a)
	}

	other := r.browser()
	other.signIn("mallory")
	if code, _ := other.get("/p/" + r.id("web") + "/resources"); code != 404 {
		t.Errorf("a stranger: %d", code)
	}
}

func TestALinkWithoutResourcesIsNotAskedForThem(t *testing.T) {
	r := newRig(t)
	f := fake.New("old", "laptop", "coder")
	f.SetFeatures(slices.DeleteFunc(slices.Clone(hublink.Features), func(name string) bool { return name == hublink.FeatureResources }))
	r.adopt(f)
	b := r.browser()
	b.signIn("admin")
	if code, page := b.get("/p/" + r.id("old") + "/resources"); code != 409 || page["code"] != "feature_off" {
		t.Errorf("%d %v", code, page)
	}
}
