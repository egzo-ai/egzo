package hub

import (
	"strings"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/proxy"
)

func (r *rig) servicesOf(user store.User) ServicesView {
	r.t.Helper()
	view, err := r.hub.Services(ctx, user, r.id("web"))
	if err != nil {
		r.t.Fatal(err)
	}
	return view
}

func serviceNamed(view ServicesView, name string) ServiceView {
	for _, s := range view.Services {
		if s.Name == name {
			return s
		}
	}
	return ServiceView{}
}

func (t *trail) request(service string, status int) links.AuditEvent {
	return t.next(links.AuditEvent{Kind: proxy.KindRequest, Decision: proxy.OutcomeAllow, Host: "api.example.com", Method: "GET", Path: "/",
		Status: status, Injected: service})
}

func TestEachServiceSaysWhetherItsCredentialWorksFromTheRequestsItWentWith(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder", "reviewer")
	op := r.operator()
	if err := r.hub.Spawn(ctx, op, r.id("web"), "coder", "coder-1"); err != nil {
		t.Fatal(err)
	}
	view := r.servicesOf(op)
	for _, s := range view.Services {
		want := map[string]string{"anthropic": ServiceUnused, "github": ServiceUnused, "claude": ServiceLive}[s.Name]
		if s.State != want {
			t.Errorf("%s: %s, want %s", s.Name, s.State, want)
		}
	}
	if g := serviceNamed(view, "github"); g.Secret != "main/github/token" || strings.Join(g.Templates, ",") != "coder" {
		t.Errorf("github: %+v", g)
	}
	if a := serviceNamed(view, "anthropic"); strings.Join(a.Templates, ",") != "reviewer" {
		t.Errorf("anthropic is the reviewer's: %+v", a.Templates)
	}

	a := trailOf(r.agentNamed("web", "coder-1"))
	ok, rejected := a.request("github", 200), a.request("github", 403)
	placeholder := a.request("", 200)
	placeholder.Substituted = []string{"anthropic"}
	r.fakes["web"].AddAudit(ok, rejected, placeholder, a.request("claude", 404))
	eventually(t, "the last request", func() bool { return serviceNamed(r.servicesOf(op), "claude").Use != nil })
	view = r.servicesOf(op)
	g := serviceNamed(view, "github")
	if g.Use == nil || g.Use.RejectedStatus != 403 || !g.Use.LastRejected.After(g.Use.LastOK) || g.State != ServiceRejected {
		t.Errorf("github: %+v", g)
	}
	if s := serviceNamed(view, "anthropic"); s.State != ServiceOK {
		t.Errorf("a swapped placeholder that got a 200 is a success: %s", s.State)
	}
	if s := serviceNamed(view, "claude"); s.State != ServiceLive || s.Use == nil || !s.Use.LastOK.IsZero() {
		t.Errorf("a 404 is neither a success nor a rejection: %+v", s)
	}

	// it works again
	r.fakes["web"].AddAudit(a.request("github", 200))
	eventually(t, "the success", func() bool { return serviceNamed(r.servicesOf(op), "github").State == ServiceOK })
}

func TestATemplateWhoseModelSignInIsNotLiveSaysNewAgentsWillAskToSignIn(t *testing.T) {
	r := newRig(t)
	f := r.link("web", "coder", "reviewer")
	op := r.operator()
	view := r.servicesOf(op)
	if len(view.Templates) != 2 || view.Templates[0].Name != "coder" || view.Templates[0].SignIn != "" || strings.Join(view.Templates[0].Model, ",") != "claude" {
		t.Fatalf("templates: %+v", view.Templates)
	}
	f.SetSignIn("claude", links.SignInStatus{State: "ended", Ended: "the provider refused the refresh"})
	view = r.servicesOf(op)
	if view.Templates[0].SignIn != ServiceEnded || view.Templates[1].SignIn != "" {
		t.Errorf("templates: %+v", view.Templates)
	}
	if c := serviceNamed(view, "claude"); c.State != ServiceEnded || c.SignIn == nil || c.SignIn.Ended != "the provider refused the refresh" {
		t.Errorf("claude: %+v", c)
	}
	f.SetSignIn("claude", links.SignInStatus{State: "none"})
	if view = r.servicesOf(op); view.Templates[0].SignIn != ServiceSignedOut {
		t.Errorf("templates: %+v", view.Templates)
	}
}

func TestServiceStateWithoutTheProxySaysWhy(t *testing.T) {
	view := servicesView(links.Services{SignInError: "the proxy is not running", Services: []links.ServiceInfo{{Name: "claude", Kind: "oauth"}, {Name: "docs", Kind: "none"}},
		Templates: map[string]links.TemplateServices{}}, nil)
	if s := view.Services[0]; s.State != ServiceUnknown || view.SignInError != "the proxy is not running" {
		t.Errorf("claude: %+v", s)
	}
	if s := view.Services[1]; s.State != ServiceNone {
		t.Errorf("docs: %+v", s)
	}
}
