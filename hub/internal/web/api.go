package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/hub"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/version"
)

// The JSON API under /api/v1. Every answer is JSON; every error is {"code", "message"} with a real status code. Times are RFC 3339.
// The shapes below are the contract with the front end (hub/web/src/lib/types.ts); docs/api.md describes them.

const apiPrefix = "/api/v1"

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (s *Server) apiFail(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, apiError{Code: code, Message: message})
}

// problem turns an error of the hub into an answer.
func (s *Server) problem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, hub.ErrNotFound):
		s.apiFail(w, http.StatusNotFound, "not_found", "There is nothing here, or you have no access to it.")
	case errors.Is(err, hub.ErrForbidden):
		s.apiFail(w, http.StatusForbidden, "forbidden", "You are not allowed to do that.")
	case errors.Is(err, hub.ErrLastOwner):
		s.apiFail(w, http.StatusConflict, "conflict", "A project keeps at least one owner. Make somebody else an owner first.")
	case errors.Is(err, hub.ErrOverQuota):
		s.apiFail(w, http.StatusConflict, "over_quota", "You have as many projects as your quota allows. An operator can raise it.")
	case errors.Is(err, hub.ErrBadQuota):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "A quota is zero or more.")
	case errors.Is(err, hub.ErrBadRole):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "That is not a role.")
	case errors.Is(err, hub.ErrBadInvite):
		s.apiFail(w, http.StatusNotFound, "bad_invite", inviteGone)
	case errors.Is(err, hub.ErrUsernameTaken):
		s.apiFail(w, http.StatusConflict, "conflict", "That username is taken. Pick another.")
	case errors.Is(err, hub.ErrBadUsername), errors.Is(err, hub.ErrWeakPassword):
		s.apiFail(w, http.StatusBadRequest, "bad_request", capitalize(err.Error())+".")
	case errors.Is(err, hub.ErrNoLocalLogin):
		s.apiFail(w, http.StatusNotFound, "not_found", "Signing in with a password is turned off.")
	case errors.Is(err, hub.ErrLastOperator):
		s.apiFail(w, http.StatusConflict, "conflict", "The last operator cannot be removed. Make somebody else an operator first.")
	case errors.Is(err, hub.ErrCannotDisable):
		s.apiFail(w, http.StatusConflict, "conflict", "An operator cannot be disabled. Remove operator first.")
	case errors.Is(err, hub.ErrDisabled):
		s.apiFail(w, http.StatusConflict, "conflict", "That user is disabled. Enable them first.")
	case errors.Is(err, hub.ErrLastWayIn):
		s.apiFail(w, http.StatusConflict, "conflict", "That is your last way to sign in: link another account first.")
	case errors.Is(err, hub.ErrTaskRunning):
		s.apiFail(w, http.StatusConflict, "conflict", "The task is still running: it ends on its own.")
	case errors.Is(err, hub.ErrNameRequired):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "Give the agent a name.")
	case errors.Is(err, hub.ErrTaskRequired):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "An unattended agent needs a task: nobody types into its terminal.")
	case errors.Is(err, hub.ErrTaskTooLong):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "The task is too long: at most 16 KB. Put the rest in a file of a workspace, and name the file.")
	case errors.Is(err, hub.ErrNoRichUI):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "This template has no Rich UI: its harness has none. Spawn it without.")
	case errors.Is(err, hub.ErrNotAHP):
		s.apiFail(w, http.StatusConflict, "no_rich_ui", "This agent was spawned without the Rich UI: it has a terminal only.")
	case errors.Is(err, hub.ErrBadName):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "That name is not valid: "+err.Error()+".")
	case errors.As(err, new(hub.GitIdentityError)):
		s.apiFail(w, http.StatusBadRequest, "bad_request", capitalize(err.Error())+".")
	case errors.As(err, new(hub.ExistsError)):
		s.apiFail(w, http.StatusConflict, "conflict", "There is already an agent named "+errorAs[hub.ExistsError](err).Agent+". Pick another name.")
	case errors.As(err, new(hub.BusyError)):
		t := errorAs[hub.BusyError](err).Task
		s.apiFail(w, http.StatusConflict, "busy", fmt.Sprintf("%s is being %s. Wait for it to end.", t.Name, beingDone[t.Verb]))
	case errors.Is(err, hub.ErrNotDisabled):
		s.apiFail(w, http.StatusConflict, "conflict", "Only a disabled user's account can be removed. Disable the user first.")
	case errors.Is(err, hub.ErrResolved), errors.Is(err, hub.ErrAnsweredAlready):
		s.apiFail(w, http.StatusConflict, "resolved", "That is resolved already: it is in the archive.")
	case errors.Is(err, hub.ErrNotAChoice):
		s.apiFail(w, http.StatusBadRequest, "bad_request", "That is not one of the choices.")
	case errors.Is(err, hub.ErrNotTurnedAway):
		s.apiFail(w, http.StatusConflict, "conflict", "Only a project that was refused or revoked can be forgotten. Revoke it first.")
	case errors.As(err, new(hub.ConflictError)):
		s.apiFail(w, http.StatusConflict, "conflict", errorAs[hub.ConflictError](err).Error())
	case errors.As(err, new(hub.PushFailureError)):
		s.apiFail(w, http.StatusBadGateway, "push_failed", errorAs[hub.PushFailureError](err).Error())
	case errors.Is(err, hub.ErrPushThrottled):
		w.Header().Set("Retry-After", "10")
		s.apiFail(w, http.StatusTooManyRequests, "too_many", "Wait 10 seconds before sending another test notification.")
	case errors.As(err, new(*hublink.Unsupported)):
		s.apiFail(w, http.StatusConflict, "feature_off", capitalize(err.Error())+".")
	case errors.As(err, new(hub.OfflineError)):
		s.apiFail(w, http.StatusConflict, "offline", "The project is offline: its link is not connected. Run egzo project up on its machine.")
	default:
		s.log.Error("request", "path", r.URL.Path, "err", err)
		s.apiFail(w, http.StatusBadGateway, "link_error", err.Error())
	}
}

func errorAs[E error](err error) E {
	var e E
	errors.As(err, &e)
	return e
}

// beingDone says what a task does to its agent: "agent-3 is being removed".
var beingDone = map[string]string{hub.VerbSpawn: "made", hub.VerbStart: "started", hub.VerbStop: "stopped", hub.VerbRm: "removed", hub.VerbPrune: "cleaned up"}

// decode reads a JSON body of a state-changing request.
func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "bad_request", Message: "The request body is not valid JSON."})
		return false
	}
	return true
}

// jsonOnly refuses a state-changing API request that is not JSON: a cross-site form cannot send that type without a preflight,
// which is a second wall behind the Origin check.
func (s *Server) jsonOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, apiPrefix+"/") && changesState(r.Method) {
			if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
				s.apiFail(w, http.StatusUnsupportedMediaType, "bad_request", "Send application/json.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func changesState(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete
}

// --- shapes ------------------------------------------------------------------------------------------------------------------

// userJSON is a person: the username the hub chose, then what their provider says (from the identity they signed in with most
// recently, display only).
type userJSON struct {
	ID            string `json:"id"`
	Username      string `json:"username"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailVerified"`
	Picture       string `json:"picture"`
	IsOperator    bool   `json:"isOperator"`
	Disabled      bool   `json:"disabled"`
	ProjectQuota  int    `json:"projectQuota"`
}

func userOf(u store.User) userJSON {
	return userJSON{ID: u.ID, Username: u.Username, Name: u.Name, Email: u.Email, EmailVerified: u.EmailVerified, Picture: safePicture(u.Picture),
		IsOperator: u.IsOperator, Disabled: u.Disabled(), ProjectQuota: u.ProjectQuota}
}

// safePicture keeps an avatar address only when it is https: the browser fetches it, never the hub (which could be made to
// reach what only it can reach).
func safePicture(p string) string {
	if u, err := url.Parse(p); err == nil && u.Scheme == "https" && u.Host != "" {
		return p
	}
	return ""
}

// identityJSON is one account at a provider. Current is false for an identity of another issuer than the configured one: it
// cannot sign in.
type identityJSON struct {
	ID          string    `json:"id"`
	Issuer      string    `json:"issuer"`
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	Current     bool      `json:"current"`
	LastLoginAt time.Time `json:"lastLoginAt"`
}

func (s *Server) identitiesOf(list []store.Identity) []identityJSON {
	issuer := s.hub.SignIn().Issuer
	out := []identityJSON{}
	for _, i := range list {
		out = append(out, identityJSON{ID: i.ID, Issuer: i.Issuer, Email: i.Email, Name: i.Name, Current: issuer != "" && i.Issuer == issuer, LastLoginAt: i.LastLoginAt})
	}
	return out
}

type agentJSON struct {
	ID       string `json:"id"` // what every reference and address of it is: a spawn that has not made it yet has none
	Name     string `json:"name"`
	Template string `json:"template"`
	State    string `json:"state"`
	Running  bool   `json:"running"`
	Activity string `json:"activity"`
	Status   string `json:"status"`
	Waiting  bool   `json:"waiting"`
	// BackgroundTasks is what an idle agent left running, where its harness reports it.
	BackgroundTasks []hublink.BackgroundTask `json:"backgroundTasks,omitempty"`
	Stale           bool                     `json:"stale"`
	Creator         actorJSON                `json:"creator"`
	CreatedAt       time.Time                `json:"createdAt"`
	CanOperate      bool                     `json:"canOperate"`
	// GitIdentity is the commit identity fixed at spawn, for the agent or only for those it spawns: read-only.
	GitIdentity *gitIdentityJSON `json:"gitIdentity,omitempty"`
	Holder      *actorJSON       `json:"holder"` // who holds its terminal, null when nobody
	Denied      int              `json:"denied"` // hosts the proxy refused it in the last hour, not reached since
	Previews    []previewJSON    `json:"previews"`
	// RichUI says the agent was spawned with the Rich UI: its chat opens (richChat).
	RichUI bool `json:"richUI"`
	// ImageRelease is the egzo release that built the agent's image, when the image says: the app points out one that is not the project's.
	ImageRelease string `json:"imageRelease,omitempty"`
	// Task is what the hub does on the agent, or the failure of what it did that nobody dismissed. An agent with a task and no state
	// is one the project does not have: a spawn that runs or failed, or a removal that is ending.
	Task *taskJSON `json:"task,omitempty"`
	// RemovedAt is when the project removed it: an agent read by its id after it is gone, for its history.
	RemovedAt *time.Time `json:"removedAt,omitempty"`
}

// richUIJSON is what a template's Rich UI keeps of the agent.
type richUIJSON struct {
	Terminal bool `json:"terminal"`
}

// gitIdentityJSON is an agent's fixed commit identity and whether its instructions let it add a Co-authored-by: trailer.
type gitIdentityJSON struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	CoAuthor bool   `json:"coAuthor"`
}

// feedJSON says how far the agents' activity can be trusted: live, connecting, stale, unavailable or offline, and why.
type feedJSON struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

func feedOf(f hub.Feed) feedJSON { return feedJSON{State: string(f.State), Message: f.Message} }

type serviceJSON struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Health string `json:"health,omitempty"`
}

type projectJSON struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Host      string       `json:"host"`
	Role      rbac.Role    `json:"role"` // overseer: an operator with no role on it
	Ownerless bool         `json:"ownerless,omitempty"`
	Offline   *time.Time   `json:"offlineSince"`
	Release   string       `json:"release"`
	Refused   *refusalJSON `json:"refused,omitempty"`
	// FeaturesOff is what is off between the hub and the project's link (docs/reference/hub-link.md, "Features").
	FeaturesOff []featureOffJSON `json:"featuresOff"`
	// Features is what the hub and the link both have, while it is connected (null while it is not): the app disables what needs another.
	Features  []string `json:"features"`
	Feed      feedJSON `json:"feed"`
	Up        bool     `json:"up"`
	Templates []string `json:"templates"`
	// SpecHash is the hash of the spec snapshot the latest `egzo project up` stored: when it changes, what is read from it is read again.
	SpecHash string `json:"specHash"`
	// RichUI is the templates that can be spawned with the Rich UI, and whether their agents keep a terminal then.
	RichUI     map[string]richUIJSON `json:"richUI"`
	Services   []serviceJSON         `json:"services"`
	Agents     []agentJSON           `json:"agents"`
	Denied     int                   `json:"denied"` // the sum of the agents' denied
	CanSpawn   bool                  `json:"canSpawn"`
	CanManage  bool                  `json:"canManage"`
	CanUnlink  bool                  `json:"canUnlink"`
	CanMembers bool                  `json:"canMembers"`
	CanAudit   bool                  `json:"canAudit"`
	// Ignored is what claims the project with labels egzo never writes, for whoever may audit it.
	Ignored []string `json:"ignored,omitempty"`
}

// taskJSON is one action of the hub on a project: state running, done, failed or interrupted (the hub stopped, or the link dropped, while
// it ran).
type taskJSON struct {
	ID        string     `json:"id"`
	Verb      string     `json:"verb"`  // spawn, start, stop, rm or prune
	Agent     actorJSON  `json:"agent"` // a spawn that has not made it yet, and a prune, have its name and no id
	Template  string     `json:"template,omitempty"`
	Creator   actorJSON  `json:"creator"` // who asked
	State     string     `json:"state"`
	Step      string     `json:"step,omitempty"`
	Error     string     `json:"error,omitempty"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	// CanDismiss: the user may take an ended one off its agent (who may operate the agent).
	CanDismiss bool `json:"canDismiss"`
}

func taskOf(t hub.Task, n *namer) taskJSON {
	agent := actorJSON{Kind: "agent", Name: t.Name}
	if t.AgentID != "" {
		agent = n.agent(t.Project, t.AgentID)
	}
	j := taskJSON{ID: t.ID, Verb: t.Verb, Agent: agent, Template: t.Template, Creator: n.ref(t.Project, t.Actor), State: t.State, Step: t.Step, Error: t.Err,
		StartedAt: t.Started}
	if !t.Ended.IsZero() {
		j.EndedAt = &t.Ended
	}
	return j
}

func (s *Server) agentOf(project string, a hub.AgentView, n *namer) agentJSON {
	j := agentJSON{ID: a.ID, Name: a.Name, Template: a.Template, State: a.State, Running: a.Running(), Activity: a.Activity, Status: a.Status,
		Waiting: a.Waiting, BackgroundTasks: a.BackgroundTasks, Stale: a.Stale, Creator: n.ref(project, a.Actor), CreatedAt: a.Created, CanOperate: a.CanOperate,
		Denied: a.Denied, Previews: previewsOf(a.Previews), Task: taskViewOf(a.Task, n), RichUI: a.AHP, ImageRelease: a.ImageRelease}
	if a.GitName != "" && a.GitEmail != "" {
		j.GitIdentity = &gitIdentityJSON{Name: a.GitName, Email: a.GitEmail, CoAuthor: a.GitCoAuthor}
	}
	if a.Holder != "" {
		holder := n.ref(project, a.Holder)
		j.Holder = &holder
	}
	if !a.Removed.IsZero() {
		j.RemovedAt = &a.Removed
	}
	return j
}

// previewJSON is a port an agent has open. Where says what Address is: `hub`, a preview to open, or `local`, a port on the project's machine.
type previewJSON struct {
	Port     int    `json:"port"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Where    string `json:"where"`
	Address  string `json:"address"`
}

func previewsOf(list []hub.PreviewView) []previewJSON {
	out := make([]previewJSON, 0, len(list))
	for _, p := range list {
		out = append(out, previewJSON(p))
	}
	return out
}

func taskViewOf(t *hub.TaskView, n *namer) *taskJSON {
	if t == nil {
		return nil
	}
	j := taskOf(t.Task, n)
	j.CanDismiss = t.CanDismiss
	return &j
}

// offlineOf is when a project went offline, for an answer: null while it is connected.
func offlineOf(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func (s *Server) projectOf(v hub.ProjectView, n *namer) projectJSON {
	p := projectJSON{ID: v.ID, Name: v.Project.Name, Host: v.Host, Role: v.Role, Ownerless: v.Ownerless, Offline: offlineOf(v.Offline), Release: v.Release, Refused: refusalOf(v.Refused), FeaturesOff: featuresOffOf(v.FeaturesOff), Features: v.Features, Feed: feedOf(v.Feed), Up: v.Project.Up, Templates: v.Project.Templates, SpecHash: v.Project.Spec,
		Services: []serviceJSON{}, Agents: []agentJSON{}, Denied: v.Denied, CanSpawn: v.CanSpawn, CanManage: v.CanManage, CanUnlink: v.CanUnlink, CanMembers: v.CanMembers, CanAudit: v.Role.AtLeast(rbac.Admin)}
	if p.Templates == nil {
		p.Templates = []string{}
	}
	p.RichUI = map[string]richUIJSON{}
	for name, mode := range v.Project.AHP {
		p.RichUI[name] = richUIJSON{Terminal: mode.Terminal}
	}
	for _, svc := range v.Project.Services {
		p.Services = append(p.Services, serviceJSON{Name: svc.Name, State: svc.State, Health: svc.Health})
	}
	for _, a := range v.Agents {
		p.Agents = append(p.Agents, s.agentOf(v.ID, a, n))
	}
	if p.CanAudit {
		p.Ignored = v.Project.Ignored
	}
	return p
}

// --- session -----------------------------------------------------------------------------------------------------------------

func (s *Server) whoami(w http.ResponseWriter, r *http.Request, user store.User) {
	identities, err := s.hub.Store().Identities(r.Context(), user.ID)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	connected, err := s.hub.Store().ConnectedProjects(r.Context(), user.ID)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	inbox, err := s.hub.InboxOpen(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	signIn := s.hub.SignIn()
	sso := ""
	if s.auth != nil {
		sso = s.opts.SSOName
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": userOf(user), "identities": s.identitiesOf(identities),
		"hasPassword": user.HasPassword && signIn.LocalLogin, "sso": sso, "issuer": signIn.Issuer, "hub": s.opts.LinkURL,
		"canLink": user.IsOperator || connected < user.ProjectQuota, "connectedProjects": connected, "version": version.Version,
		"inboxOpen": inbox})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	// The browser may name its push subscription, which is removed at sign-out. A malformed body still signs out.
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body)
	if c, err := s.readCookie(r, sessionCookie); err == nil {
		if body.Endpoint != "" {
			if user, err := s.hub.Store().SessionUser(r.Context(), c.Value); err == nil {
				_ = s.hub.Store().DeletePushSubscription(r.Context(), user.ID, body.Endpoint)
			}
		}
		_ = s.hub.Store().EndSession(r.Context(), c.Value)
		s.endTerminals([]string{store.HashToken(c.Value)})
	}
	http.SetCookie(w, s.cookie(r, sessionCookie, "", -time.Hour))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// unlink removes one of the signed-in user's own identities.
func (s *Server) unlink(w http.ResponseWriter, r *http.Request, user store.User) {
	ended, err := s.hub.UnlinkIdentity(r.Context(), user, r.PathValue("id"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	s.endTerminals(ended)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- the inbox ---------------------------------------------------------------------------------------------------------------

// inboxJSON is an item of the inbox, with who answered it as every page shows a person or an agent.
type inboxJSON struct {
	hub.InboxItem
	AnsweredBy *actorJSON `json:"answeredBy,omitempty"`
}

// inbox lists what agents asked the user and is open, or with ?archived=1, what was resolved.
func (s *Server) inbox(w http.ResponseWriter, r *http.Request, user store.User) {
	list, err := s.hub.Inbox(r.Context(), user, r.URL.Query().Get("archived") == "1")
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	items := make([]inboxJSON, 0, len(list))
	for _, i := range list {
		item := inboxJSON{InboxItem: i}
		if i.AnsweredBy != "" {
			by := n.ref(i.Project, i.AnsweredBy)
			item.AnsweredBy = &by
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string][]inboxJSON{"items": items})
}

// answer resolves one of them: {text, outcome} or {choice}.
func (s *Server) answer(w http.ResponseWriter, r *http.Request, user store.User) {
	var in hub.InboxAnswer
	if !decode(w, r, &in) {
		return
	}
	if err := s.hub.Answer(r.Context(), user, r.PathValue("project"), r.PathValue("id"), in); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// archiveInbox takes an inbox message out of the user's inbox and into the archive without answering the agent.
func (s *Server) archiveInbox(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.ArchiveInboxMessage(r.Context(), user, r.PathValue("project"), r.PathValue("id")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- projects ----------------------------------------------------------------------------------------------------------------

// projects lists what the user may see, with each agent's activity: it feeds the home page and the sidebar and asks no link anything.
func (s *Server) projects(w http.ResponseWriter, r *http.Request, user store.User) {
	refs, err := s.hub.Projects(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	type agent struct {
		ID              string                   `json:"id"`
		Name            string                   `json:"name"`
		Template        string                   `json:"template"`
		Running         bool                     `json:"running"`
		Activity        string                   `json:"activity"`
		Status          string                   `json:"status"`
		Waiting         bool                     `json:"waiting"`
		BackgroundTasks []hublink.BackgroundTask `json:"backgroundTasks,omitempty"`
		Task            *hub.TaskBrief           `json:"task,omitempty"` // the hub's open task on it, running or a failure not dismissed
	}
	type project struct {
		ID        string       `json:"id"`
		Name      string       `json:"name"`
		Host      string       `json:"host"`
		Role      rbac.Role    `json:"role"`
		Ownerless bool         `json:"ownerless,omitempty"`
		Offline   *time.Time   `json:"offlineSince"`
		Release   string       `json:"release"`
		Refused   *refusalJSON `json:"refused,omitempty"`
		Feed      feedJSON     `json:"feed"`
		Up        bool         `json:"up"`
		Templates []string     `json:"templates"`
		Agents    []agent      `json:"agents"`
		Denied    int          `json:"denied"` // hosts the proxy refused its agents the user may see the network of, in the last hour, not reached since
	}
	out := struct {
		Projects []project `json:"projects"`
	}{Projects: []project{}}
	for _, ref := range refs {
		p := project{ID: ref.ID, Name: ref.Project.Name, Host: ref.Host, Role: ref.Role, Ownerless: ref.Ownerless, Offline: offlineOf(ref.Offline), Release: ref.Release,
			Refused: refusalOf(ref.Refused), Feed: feedOf(ref.Feed), Up: ref.Project.Up, Templates: append([]string{}, ref.Project.Templates...), Agents: []agent{}, Denied: ref.Denied}
		tasks := map[string]*hub.TaskBrief{}
		for _, t := range ref.Tasks {
			if t.AgentID != "" {
				tasks[t.AgentID] = hub.TaskBriefOf(t)
			}
		}
		for _, a := range ref.Project.Agents {
			p.Agents = append(p.Agents, agent{ID: a.ID, Name: a.Name, Template: a.Template, Running: a.Running(), Activity: a.Activity, Status: a.Status, Waiting: a.Waiting,
				BackgroundTasks: a.BackgroundTasks, Task: tasks[a.ID]})
		}
		out.Projects = append(out.Projects, p)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) project(w http.ResponseWriter, r *http.Request, user store.User) {
	view, err := s.hub.Project(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.projectOf(view, s.namer(r.Context())))
}

func (s *Server) agent(w http.ResponseWriter, r *http.Request, user store.User) {
	view, agent, err := s.hub.Agent(r.Context(), user, r.PathValue("project"), r.PathValue("agent"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	p := s.projectOf(view, n)
	p.Agents = nil // the project carries the other agents; this answer is about one
	writeJSON(w, http.StatusOK, map[string]any{"project": p, "agent": s.agentOf(view.ID, agent, n)})
}

// spawn is answered at once: the task runs on in the hub, and the agent is in the project from now on (hub/internal/hub/tasks.go).
func (s *Server) spawn(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct {
		Template, Name, Task string
		Unattended           bool
		RichUI               bool
		GitName, GitEmail    string
		GitCoAuthor          bool
		Reuse                bool
	}
	if !decode(w, r, &body) {
		return
	}
	t, err := s.hub.StartSpawn(r.Context(), user, r.PathValue("project"), hub.Spawning{Template: strings.TrimSpace(body.Template),
		Name: strings.TrimSpace(body.Name), Task: strings.TrimSpace(body.Task), Unattended: body.Unattended, RichUI: body.RichUI,
		GitName: strings.TrimSpace(body.GitName), GitEmail: strings.TrimSpace(body.GitEmail), GitCoAuthor: body.GitCoAuthor, Reuse: body.Reuse})
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]taskJSON{"task": taskOf(t, s.namer(r.Context()))})
}

// operate starts, stops or removes an agent: answered at once, like spawn.
func (s *Server) operate(w http.ResponseWriter, r *http.Request, user store.User) {
	project, agent, verb := r.PathValue("project"), r.PathValue("agent"), r.PathValue("verb")
	if verb != hub.VerbStart && verb != hub.VerbStop && verb != hub.VerbRm {
		s.apiFail(w, http.StatusNotFound, "not_found", "There is nothing here.")
		return
	}
	var body struct {
		KeepData bool // rm
	}
	if !decode(w, r, &body) {
		return
	}
	t, err := s.hub.StartOperation(r.Context(), user, verb, project, agent, body.KeepData)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]taskJSON{"task": taskOf(t, s.namer(r.Context()))})
}

// tasks is the project's activity, or one agent's: the latest tasks, newest first.
func (s *Server) tasks(w http.ResponseWriter, r *http.Request, user store.User) {
	list, err := s.hub.Tasks(r.Context(), user, r.PathValue("project"), r.URL.Query().Get("agent"), 100)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	rows := make([]taskJSON, 0, len(list))
	for _, t := range list {
		rows = append(rows, taskOf(t, n))
	}
	writeJSON(w, http.StatusOK, map[string][]taskJSON{"tasks": rows})
}

// task is one task, which whoever asked for it follows until it ends.
func (s *Server) task(w http.ResponseWriter, r *http.Request, user store.User) {
	t, err := s.hub.TaskOf(r.Context(), user, r.PathValue("project"), r.PathValue("id"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]taskJSON{"task": taskOf(t, s.namer(r.Context()))})
}

// dismissTask takes an ended task off its agent.
func (s *Server) dismissTask(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.DismissTask(r.Context(), user, r.PathValue("project"), r.PathValue("id")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- network ---------------------------------------------------------------------------------------------------------------------

type reasonJSON struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// networkEventJSON is one event of a proxy's audit trail (docs/sandboxing.md, "See what happened"), in the web's spelling.
type networkEventJSON struct {
	Time        time.Time   `json:"time"`
	Conn        string      `json:"conn"`
	Protocol    string      `json:"protocol"`
	Event       string      `json:"event"`
	Decision    string      `json:"decision,omitempty"`
	Mode        string      `json:"mode,omitempty"`
	Agent       *actorJSON  `json:"agent,omitempty"` // who, once the proxy checked the credentials
	Profile     string      `json:"profile,omitempty"`
	Claimed     *actorJSON  `json:"claimedAgent,omitempty"` // the agent the client's credentials named, right or wrong
	Client      string      `json:"client,omitempty"`
	UserAgent   string      `json:"userAgent,omitempty"`
	Host        string      `json:"host,omitempty"`
	Service     string      `json:"service,omitempty"`
	Server      string      `json:"server,omitempty"`
	Method      string      `json:"method,omitempty"`
	Path        string      `json:"path,omitempty"`
	RawPath     string      `json:"rawPath,omitempty"`
	Status      int         `json:"status,omitempty"`
	Injected    string      `json:"injected,omitempty"`
	Substituted []string    `json:"substituted,omitempty"`
	Command     string      `json:"command,omitempty"`
	Reason      *reasonJSON `json:"reason,omitempty"`
	BytesUp     int64       `json:"bytesUp,omitempty"`
	BytesDown   int64       `json:"bytesDown,omitempty"`
	DurationMs  int64       `json:"durationMs,omitempty"`
}

type denialJSON struct {
	Agent     *actorJSON `json:"agent"`                  // null when the proxy could not tell who it was
	Claimed   *actorJSON `json:"claimedAgent,omitempty"` // the agent the client's proxy credentials named, proved or not
	Client    string     `json:"client,omitempty"`
	UserAgent string     `json:"userAgent,omitempty"`
	Creator   actorJSON  `json:"creator"`
	Protocol  string     `json:"protocol"`
	Host      string     `json:"host"`
	Server    string     `json:"server,omitempty"`
	Code      string     `json:"code"`
	Event     string     `json:"event"`
	Decision  string     `json:"decision"`
	Profile   string     `json:"profile"`
	Text      string     `json:"text"`
	Count     int        `json:"count"`
	First     time.Time  `json:"first"`
	Last      time.Time  `json:"last"`
	Fixed     *time.Time `json:"fixed"`
}

// network answers what the project's proxy recorded, or what it recorded for one agent with ?agent=: the groups of denials, the
// most recently seen first, and the latest events, newest first.
func (s *Server) network(w http.ResponseWriter, r *http.Request, user store.User) {
	view, err := s.hub.Network(r.Context(), user, r.PathValue("project"), r.URL.Query().Get("agent"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	denials := make([]denialJSON, 0, len(view.Denials))
	for _, d := range view.Denials {
		row := denialJSON{Agent: n.agentRef(d.Project, d.AgentID), Claimed: n.agentRef(d.Project, d.ClaimedAgentID), Client: d.Client, UserAgent: d.UserAgent, Creator: n.ref(d.Project, d.Actor), Protocol: d.Protocol, Host: d.Host, Server: d.Server,
			Code: d.Code, Event: d.Event, Decision: d.Decision, Profile: d.Profile, Text: d.Text, Count: d.Count, First: d.First, Last: d.Last}
		if !d.Fixed.IsZero() {
			fixed := d.Fixed
			row.Fixed = &fixed
		}
		denials = append(denials, row)
	}
	events := make([]networkEventJSON, 0, len(view.Events))
	for i := len(view.Events) - 1; i >= 0; i-- { // newest first
		e := view.Events[i]
		row := networkEventJSON{Time: e.Time, Conn: e.Conn, Protocol: string(e.Protocol), Event: string(e.Kind), Decision: string(e.Decision),
			Mode: string(e.Mode), Agent: n.agentRef(r.PathValue("project"), e.AgentID), Profile: e.Profile, Claimed: n.agentRef(r.PathValue("project"), e.ClaimedAgentID), Client: e.Client,
			UserAgent: e.UserAgent, Host: e.Host, Service: e.Service, Server: e.Server, Method: e.Method,
			Path: e.Path, RawPath: e.RawPath, Status: e.Status, Injected: e.Injected, Substituted: e.Substituted, Command: e.Command, BytesUp: e.BytesUp, BytesDown: e.BytesDown, DurationMs: e.DurationMs}
		if e.Reason != nil {
			row.Reason = &reasonJSON{Code: string(e.Reason.Code), Text: e.Reason.Text}
		}
		events = append(events, row)
	}
	body := map[string]any{"feed": feedOf(view.Feed), "denials": denials, "events": events}
	if view.Ignored > 0 {
		body["ignored"] = map[string]any{"count": view.Ignored, "last": view.IgnoredWhy}
	}
	writeJSON(w, http.StatusOK, body)
}

// graph is the project as the Graph tab draws it: people, agents, message counts and hosts.
func (s *Server) graph(w http.ResponseWriter, r *http.Request, user store.User) {
	g, err := s.hub.Graph(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request, user store.User) {
	out, err := s.hub.Logs(r.Context(), user, r.PathValue("project"), r.PathValue("agent"), 400)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": out})
}

func (s *Server) spec(w http.ResponseWriter, r *http.Request, user store.User) {
	spec, err := s.hub.Spec(r.Context(), user, r.PathValue("project"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": string(spec)})
}

// --- members and audit -------------------------------------------------------------------------------------------------------

func (s *Server) members(w http.ResponseWriter, r *http.Request, user store.User) {
	project := r.PathValue("project")
	members, err := s.hub.Members(r.Context(), user, project)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	var candidates []store.User
	if user.IsOperator {
		candidates, _ = s.hub.Candidates(r.Context(), user, project)
	}
	type member struct {
		User        userJSON  `json:"user"`
		Role        rbac.Role `json:"role"`
		PushDevices int       `json:"pushDevices"`
	}
	out := struct {
		Members    []member    `json:"members"`
		Candidates []userJSON  `json:"candidates"`
		Roles      []rbac.Role `json:"roles"`
		Me         string      `json:"me"`
	}{Members: []member{}, Candidates: []userJSON{}, Roles: rbac.Roles, Me: user.ID}
	pushCounts, err := s.hub.Store().PushSubscriptionCounts(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	for _, m := range members {
		out.Members = append(out.Members, member{User: userOf(m.User), Role: m.Role, PushDevices: pushCounts[m.User.ID]})
	}
	for _, c := range candidates {
		out.Candidates = append(out.Candidates, userOf(c))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) setRole(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct {
		User string
		Role string // a role, or "none" to remove
	}
	if !decode(w, r, &body) {
		return
	}
	role := rbac.Role(body.Role)
	if body.Role == "none" {
		role = rbac.None
	}
	err := s.hub.SetRole(r.Context(), user, r.PathValue("project"), body.User, role)
	if errors.Is(err, hub.ErrForbidden) && body.User == user.ID {
		s.apiFail(w, http.StatusForbidden, "forbidden", "An owner cannot remove or lower themselves.")
		return
	}
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// auditJSON is one entry of the audit log. ID, Project and ProjectName are in the hub's log, which spans the projects; ProjectName is empty for a
// project that is gone, whose name is in the entry that says so.
type auditJSON struct {
	ID          int64      `json:"id,omitempty"`
	At          time.Time  `json:"at"`
	Actor       actorJSON  `json:"actor"`
	Action      string     `json:"action"`
	Project     string     `json:"project,omitempty"`
	ProjectName string     `json:"projectName,omitempty"`
	Agent       *actorJSON `json:"agent"`  // null when it is about no agent
	Detail      []any      `json:"detail"` // text, and the people in it as actors (namer.detail)
	Allowed     bool       `json:"allowed"`
	Client      string     `json:"client,omitempty"`
}

func auditOf(e store.AuditEntry, n *namer) auditJSON {
	return auditJSON{At: e.At, Actor: n.ref(e.Project, e.Actor), Action: e.Action, Agent: n.agentRef(e.Project, e.AgentID), Detail: n.detail(e.Detail), Allowed: e.Allowed, Client: e.Client}
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request, user store.User) {
	entries, err := s.hub.Audit(r.Context(), user, r.PathValue("project"), 100)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	rows := make([]auditJSON, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, auditOf(e, n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": rows})
}

// hubAudit is the audit log of the whole hub, newest first; ?before= goes on from an entry's id.
func (s *Server) hubAudit(w http.ResponseWriter, r *http.Request, user store.User) {
	limit := 100
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 500 {
		limit = v
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	entries, err := s.hub.HubAudit(r.Context(), user, before, limit)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	projects, err := s.hub.Store().Registrations(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	names := map[string]string{}
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	n := s.namer(r.Context())
	rows := make([]auditJSON, 0, len(entries))
	for _, e := range entries {
		row := auditOf(e, n)
		row.ID, row.Project, row.ProjectName = e.ID, e.Project, names[e.Project]
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": rows})
}

// namer names who did something, for people: the users of the hub, and the agents of the projects, removed ones included, read from the
// database once per answer.
type namer struct {
	ctx    context.Context
	store  *store.Store
	users  map[string]string                 // id -> username
	agents map[string]map[string]store.Agent // project -> id -> agent, read when a project's is first needed
}

func (s *Server) namer(ctx context.Context) *namer {
	n := &namer{ctx: ctx, store: s.hub.Store(), users: map[string]string{}, agents: map[string]map[string]store.Agent{}}
	users, _ := n.store.Users(ctx)
	for _, u := range users {
		n.users[u.ID] = u.Username
	}
	return n
}

// A person in the detail of an audit entry: user:<id>.
var inDetail = regexp.MustCompile(`\buser:u[0-9a-f]{12}\b`)

// detail is the detail of an audit entry in parts: text, and an actor for each person in it, which a page links.
func (n *namer) detail(text string) []any {
	parts, from := []any{}, 0
	for _, at := range inDetail.FindAllStringIndex(text, -1) {
		if at[0] > from {
			parts = append(parts, text[from:at[0]])
		}
		parts, from = append(parts, n.ref("", text[at[0]:at[1]])), at[1]
	}
	if from < len(text) {
		parts = append(parts, text[from:])
	}
	return parts
}

// actorJSON is who did something, as every page shows it, so that a person and an agent can never be taken for one another, whatever
// their names: a user by id, an agent by its id (the names are read now, so a rename follows), the CLI, or the hub.
type actorJSON struct {
	Kind    string `json:"kind"`              // user, agent, cli, hub, or unknown: a user the hub does not know
	ID      string `json:"id,omitempty"`      // a user's id, an agent's id
	Name    string `json:"name,omitempty"`    // a user's username, an agent's name
	Removed bool   `json:"removed,omitempty"` // an agent the project no longer has: its page shows its history
}

// ref is an actor (rbac.Actor, agent:<id>, operator or hub) of a project, for people.
func (n *namer) ref(project, actor string) actorJSON {
	switch {
	case actor == "" || actor == rbac.CLI:
		return actorJSON{Kind: "cli"}
	case actor == "hub":
		return actorJSON{Kind: "hub"}
	}
	if id, ok := rbac.UserOf(actor); ok {
		if name, ok := n.users[id]; ok {
			return actorJSON{Kind: "user", ID: id, Name: name}
		}
		return actorJSON{Kind: "unknown", ID: id}
	}
	if id, ok := strings.CutPrefix(actor, "agent:"); ok && id != "" {
		return n.agent(project, id)
	}
	return actorJSON{Kind: "unknown", Name: actor}
}

// agent is an agent of a project, by its id, for people.
func (n *namer) agent(project, id string) actorJSON {
	agents, ok := n.agents[project]
	if !ok {
		agents, _ = n.store.AgentsOf(n.ctx, project)
		n.agents[project] = agents
	}
	a, ok := agents[id]
	if !ok { // never seen by the hub: an agent still, by the only name it has, and no page to link to
		return actorJSON{Kind: "agent", Name: id, Removed: true}
	}
	return actorJSON{Kind: "agent", ID: id, Name: a.Name, Removed: a.Gone()}
}

// agentRef is an agent of a project by its id, for people; nil for none.
func (n *namer) agentRef(project, id string) *actorJSON {
	if id == "" {
		return nil
	}
	a := n.agent(project, id)
	return &a
}

// --- users -------------------------------------------------------------------------------------------------------------------

type userRowJSON struct {
	userJSON
	CreatedAt   time.Time      `json:"createdAt"`
	LastLoginAt *time.Time     `json:"lastLoginAt"`
	HasPassword bool           `json:"hasPassword"`
	Identities  []identityJSON `json:"identities"`
	Projects    int            `json:"projects"`    // the projects they connected, which their quota is measured against
	Roles       []heldRoleJSON `json:"roles"`       // the role they hold on each connected project, by project name
	PushDevices int            `json:"pushDevices"` // subscribed notification devices; only staff views read it
}

// heldRoleJSON is one role a person holds, with the project's name: two projects may have the same name, so the host goes with it.
type heldRoleJSON struct {
	Project string    `json:"project"`
	Name    string    `json:"name"`
	Host    string    `json:"host"`
	Role    rbac.Role `json:"role"`
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, user store.User) {
	users, err := s.hub.Users(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	identities, err := s.hub.Store().Identities(r.Context(), "")
	if err != nil {
		s.problem(w, r, err)
		return
	}
	byUser := map[string][]store.Identity{}
	for _, i := range identities {
		byUser[i.UserID] = append(byUser[i.UserID], i)
	}
	local := s.hub.SignIn().LocalLogin
	pushCounts, err := s.hub.Store().PushSubscriptionCounts(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	rows := make([]userRowJSON, 0, len(users))
	for _, u := range users {
		row := userRowJSON{userJSON: userOf(u.User), CreatedAt: u.CreatedAt, HasPassword: u.HasPassword && local, Identities: s.identitiesOf(byUser[u.ID]), Projects: u.Projects, PushDevices: pushCounts[u.ID]}
		row.Roles = make([]heldRoleJSON, 0, len(u.Roles))
		for _, h := range u.Roles {
			row.Roles = append(row.Roles, heldRoleJSON{Project: h.Project, Name: h.Name, Host: h.Host, Role: h.Role})
		}
		if !u.LastLoginAt.IsZero() {
			row.LastLoginAt = &u.LastLoginAt
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": rows, "me": user.ID})
}

// updateUser makes a user an operator or takes it away ({"isOperator"}), disables or enables them ({"disabled"}), or sets their quota
// ({"projectQuota"}): one at a time.
func (s *Server) updateUser(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct {
		IsOperator   *bool `json:"isOperator"`
		Disabled     *bool `json:"disabled"`
		ProjectQuota *int  `json:"projectQuota"`
	}
	if !decode(w, r, &body) {
		return
	}
	said := 0
	for _, given := range []bool{body.IsOperator != nil, body.Disabled != nil, body.ProjectQuota != nil} {
		if given {
			said++
		}
	}
	if said != 1 {
		s.apiFail(w, http.StatusBadRequest, "bad_request", "Say one of isOperator, disabled or projectQuota.")
		return
	}
	var err error
	switch {
	case body.IsOperator != nil:
		err = s.hub.SetOperator(r.Context(), user, r.PathValue("id"), *body.IsOperator)
	case body.ProjectQuota != nil:
		err = s.hub.SetProjectQuota(r.Context(), user, r.PathValue("id"), *body.ProjectQuota)
	default:
		var ended []string
		ended, err = s.hub.SetDisabled(r.Context(), user, r.PathValue("id"), *body.Disabled)
		s.endTerminals(ended)
	}
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// removeIdentity takes an account at a provider from a disabled user, so it can be linked to somebody else.
func (s *Server) removeIdentity(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.RemoveIdentity(r.Context(), user, r.PathValue("id"), r.PathValue("identity")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- operators -------------------------------------------------------------------------------------------------------------------

func (s *Server) operatorOnly(next authedHandler) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, user store.User) {
		if err := s.hub.RequireOperator(r.Context(), user, r.Pattern); err != nil {
			s.problem(w, r, err)
			return
		}
		next(w, r, user)
	}
}
