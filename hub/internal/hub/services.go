package hub

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/proxy"
)

// A project's services, and whether their credentials work (docs/hub.md, "Services"). The project says what each service is, the
// credential it uses and the state of each sign-in (the services verb); the hub adds how each credential went, from the proxy's audit
// trail: every request the proxy set a credential on, or swapped a placeholder in, and the status it got back. A 401 or a 403 is a
// rejection: "rejected", not "bad", since a 403 can be a permission the credential lacks.

// The states of a service, as the page shows them.
const (
	ServiceOK        = "ok"         // its credential went through, and nothing was rejected since
	ServiceUsed      = "used"       // it went with requests that got neither a success nor a rejection
	ServiceRejected  = "rejected"   // the last 401 or 403 is newer than the last success
	ServiceUnused    = "unused"     // nothing went through it since the hub keeps count
	ServiceLive      = "live"       // a sign-in that is live, and nothing rejected since the last success
	ServiceSignedOut = "signed-out" // nobody signed in: new agents ask to sign in
	ServiceEnded     = "ended"      // the sign-in ended: new agents ask to sign in
	ServiceUnknown   = "unknown"    // the proxy could not say how its sign-in stands
	ServiceNone      = "none"       // no credential: an allow entry
)

// ServiceView is one service with what the hub knows of how its credential went.
type ServiceView struct {
	links.ServiceInfo
	// Templates are the templates whose profile has it.
	Templates []string
	// Use is how its credential went, as the proxy's audit trail said; nil when nothing went through it.
	Use   *store.ServiceUse
	State string
	// Text says the state in words.
	Text string
}

// TemplateServicesView is what a template reaches services with, and what a new agent of it will find.
type TemplateServicesView struct {
	Name string
	links.TemplateServices
	// SignIn is set when the model credential is a sign-in that is not live: ServiceSignedOut or ServiceEnded. New agents will ask to sign
	// in.
	SignIn string
}

// ServicesView is the project's services and its templates' credentials.
type ServicesView struct {
	Services    []ServiceView
	Templates   []TemplateServicesView
	SignInError string
}

// used notes how a request with a credential went: the service the proxy set the credential of, and the ones whose placeholder it
// swapped. Caller holds the manager's lock.
func (f *auditFollower) used(project string, e links.AuditEvent) {
	if e.Kind != proxy.KindRequest || e.Decision != proxy.OutcomeAllow || e.Status == 0 {
		return
	}
	services := slices.Clone(e.Substituted)
	if e.Injected != "" && !slices.Contains(services, e.Injected) {
		services = append(services, e.Injected)
	}
	for _, service := range services {
		u := f.uses[service]
		if u == nil {
			u = &store.ServiceUse{Project: project, Service: service}
			f.uses[service] = u
		}
		if e.Time.After(u.LastUsed) {
			u.LastUsed = e.Time
		}
		switch {
		case e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden:
			if e.Time.After(u.LastRejected) {
				u.LastRejected, u.RejectedStatus = e.Time, e.Status
			}
		case e.Status < 400 && e.Time.After(u.LastOK):
			u.LastOK = e.Time
		}
	}
}

// Services is a project's services: what the project says of them, and how each credential went.
func (h *Hub) Services(ctx context.Context, user store.User, project string) (ServicesView, error) {
	if _, err := h.inspect(ctx, user, project); err != nil {
		return ServicesView{}, err
	}
	var said links.Services
	readCtx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	err := h.call(readCtx, project, func(ctx context.Context, e links.Engine) (err error) {
		said, err = e.Services(ctx)
		return err
	})
	if err != nil {
		return ServicesView{}, err
	}
	// what the follower heard and has not written yet is written first, as for the network view
	m := h.feeds
	m.mu.Lock()
	f := m.audits[project]
	m.mu.Unlock()
	if f != nil {
		m.flushAudit(context.WithoutCancel(ctx), project, f)
	}
	uses, err := h.store.ServiceUses(ctx, project)
	if err != nil {
		return ServicesView{}, err
	}
	return servicesView(said, uses), nil
}

// servicesView joins what the project said with how each credential went.
func servicesView(said links.Services, uses map[string]store.ServiceUse) ServicesView {
	out := ServicesView{Services: []ServiceView{}, Templates: []TemplateServicesView{}, SignInError: said.SignInError}
	templates := make([]string, 0, len(said.Templates))
	for name := range said.Templates {
		templates = append(templates, name)
	}
	slices.Sort(templates)
	byName := map[string]ServiceView{}
	for _, s := range said.Services {
		v := ServiceView{ServiceInfo: s, Templates: []string{}}
		for _, t := range templates {
			if ts := said.Templates[t]; slices.Contains(s.Profiles, ts.Profile) && slices.Contains(ts.Services, s.Name) {
				v.Templates = append(v.Templates, t)
			}
		}
		if u, ok := uses[s.Name]; ok {
			v.Use = &u
		}
		v.State, v.Text = serviceState(v, said.SignInError)
		out.Services = append(out.Services, v)
		byName[s.Name] = v
	}
	for _, t := range templates {
		ts := said.Templates[t]
		view := TemplateServicesView{Name: t, TemplateServices: ts}
		for _, model := range ts.Model {
			if s := byName[model]; s.Kind == hublink.CredentialOAuth && (s.State == ServiceSignedOut || s.State == ServiceEnded) {
				view.SignIn = s.State
			}
		}
		out.Templates = append(out.Templates, view)
	}
	return out
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// serviceState says how a service stands, and why, in words.
func serviceState(s ServiceView, signInError string) (string, string) {
	u := s.Use
	rejected := u != nil && !u.LastRejected.IsZero() && u.LastRejected.After(u.LastOK)
	rejection := ""
	if rejected {
		rejection = fmt.Sprintf("the service answered %d at %s, after the last success: the credential may be wrong, expired or lack a permission", u.RejectedStatus, stamp(u.LastRejected))
	}
	switch s.Kind {
	case hublink.CredentialNone:
		return ServiceNone, "no credential: the agents may reach its hosts, with nothing set on their requests"
	case hublink.CredentialOAuth:
		switch {
		case s.SignIn == nil:
			text := "the proxy could not say how the sign-in stands"
			if signInError != "" {
				text += ": " + signInError
			}
			return ServiceUnknown, text
		case s.SignIn.State == "ended":
			text := "the sign-in ended: new agents will ask to sign in"
			if s.SignIn.Ended != "" {
				text = "the sign-in ended (" + s.SignIn.Ended + "): new agents will ask to sign in"
			}
			return ServiceEnded, text
		case s.SignIn.State != "live":
			return ServiceSignedOut, "nobody signed in: new agents will ask to sign in, and the first sign-in serves every agent"
		case rejected:
			return ServiceRejected, rejection
		}
		text := "signed in; the proxy renews the token"
		if !s.SignIn.Expires.IsZero() {
			text += ", which expires at " + stamp(s.SignIn.Expires)
		}
		return ServiceLive, text
	}
	switch {
	case rejected:
		return ServiceRejected, rejection
	case u != nil && !u.LastOK.IsZero():
		return ServiceOK, "last success at " + stamp(u.LastOK)
	case u != nil && !u.LastUsed.IsZero():
		return ServiceUsed, "used at " + stamp(u.LastUsed) + ", with no success and no rejection yet"
	}
	return ServiceUnused, "no request has carried its credential since the hub keeps count"
}
