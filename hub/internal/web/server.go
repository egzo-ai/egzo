// Package web is the hub's HTTP side: login, the JSON API under /api/v1, the terminal websocket, the link endpoint, and the single-page
// app (built in hub/web, embedded here) that is served for every address that is not the API.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egzo-ai/egzo/hub/internal/auth"
	"github.com/egzo-ai/egzo/hub/internal/hub"
	"github.com/egzo-ai/egzo/hub/internal/publicurl"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

//go:embed all:dist
var distFiles embed.FS

// Authenticator is the single sign-on provider.
type Authenticator interface {
	AuthCodeURL(ctx context.Context, redirect, state, nonce, verifier string) (string, error)
	Complete(ctx context.Context, redirect, code, nonce, verifier string) (auth.Claims, error)
}

// Options are the parts of the sign-in the server shows.
type Options struct {
	// SSOName is what the single sign-on button says ("SSO" when empty).
	SSOName string
	// LinkURL is the address projects name in `hub:`, which is what their proof is for (EGZO_LINK_URL). It is never taken from a request:
	// a hub that a link trusts could pass its challenge on, and name itself.
	LinkURL string
	// OwnLink says the link endpoint has a listener of its own (LinkHandler), and is not on the UI's.
	OwnLink bool
	// PreviewDomain and PreviewScheme are where previews are served; an empty domain: nowhere.
	PreviewDomain, PreviewScheme string
}

// Server is the hub's web application.
type Server struct {
	hub     *hub.Hub
	auth    Authenticator // nil without single sign-on
	opts    Options
	urls    *publicurl.Resolver
	log     *slog.Logger
	static  fs.FS
	session time.Duration
	limit   *throttle
	greeted chan struct{} // links in their handshake, when anyone may be one
	gate    *linkGate     // what one address may try on the link endpoint

	termMu    sync.Mutex
	terminals map[string]map[*int]context.CancelFunc // open terminals by the hash of the session that opened them

	filesState filesState
}

const (
	sessionCookie = "egzo_session"
	loginCookie   = "egzo_login"
	// hostOnly is the prefix of the cookies over https. A browser takes a __Host- cookie only from the host itself, Secure, with
	// Path=/ and no Domain, so another host of the site cannot plant or overwrite one. Plain http cannot have it.
	hostOnly = "__Host-"
)

// New builds the server. a is nil without single sign-on. The hub's sign-in must be set up first (hub.SetupSignIn).
func New(h *hub.Hub, a Authenticator, opts Options, urls *publicurl.Resolver, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if opts.SSOName == "" {
		opts.SSOName = "SSO"
	}
	s := &Server{hub: h, auth: a, opts: opts, urls: urls, log: log, session: 12 * time.Hour, limit: newThrottle(),
		greeted: make(chan struct{}, maxHandshakes), gate: newLinkGate(), terminals: map[string]map[*int]context.CancelFunc{}}
	var err error
	if s.static, err = fs.Sub(distFiles, "dist"); err != nil {
		return nil, err
	}
	return s, nil
}

// UseApp replaces the embedded app with another file system (index.html and assets/...), for tests of the server.
func (s *Server) UseApp(fsys fs.FS) { s.static = fsys }

// Handler is the whole application.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /login/start", s.loginStart)
	mux.HandleFunc("GET /auth/callback", s.loginCallback)
	mux.HandleFunc("POST /auth/login", s.passwordLogin)
	mux.HandleFunc("GET "+apiPrefix+"/signin", s.signInOptions)

	api := func(pattern string, h authedHandler) { mux.HandleFunc(pattern, s.authed(h)) }
	api("GET "+apiPrefix+"/session", s.whoami)
	mux.HandleFunc("POST "+apiPrefix+"/logout", s.logout)
	api("POST "+apiPrefix+"/me/link", s.linkStart)
	api("DELETE "+apiPrefix+"/me/identities/{id}", s.unlink)
	api("GET "+apiPrefix+"/me/push", s.pushOptions)
	api("POST "+apiPrefix+"/me/push/status", s.pushStatus)
	api("POST "+apiPrefix+"/me/push", s.subscribePush)
	api("DELETE "+apiPrefix+"/me/push", s.unsubscribePush)
	api("GET "+apiPrefix+"/me/push/devices", s.pushDevices)
	api("POST "+apiPrefix+"/me/push/devices", s.pushDevicesMarked)
	api("DELETE "+apiPrefix+"/me/push/devices/{id}", s.deletePushDevice)
	api("POST "+apiPrefix+"/me/push/devices/{id}/test", s.testPushDevice)
	api("GET "+apiPrefix+"/projects", s.projects)
	api("GET "+apiPrefix+"/inbox", s.inbox)
	api("POST "+apiPrefix+"/inbox/{project}/{id}", s.answer)
	api("POST "+apiPrefix+"/inbox/{project}/{id}/archive", s.archiveInbox)
	api("GET "+apiPrefix+"/links", s.operatorOnly(s.listLinks))
	api("POST "+apiPrefix+"/links/codes", s.createLinkCode)
	api("GET "+apiPrefix+"/links/codes", s.listLinkCodes)
	api("GET "+apiPrefix+"/links/codes/{id}", s.linkCodeProject)
	api("DELETE "+apiPrefix+"/links/codes/{id}", s.cancelLinkCode)
	api("POST "+apiPrefix+"/links/{id}/revoke", s.operatorOnly(s.revokeLink))
	api("DELETE "+apiPrefix+"/links/{id}", s.operatorOnly(s.forgetLink))
	api("GET "+apiPrefix+"/audit", s.operatorOnly(s.hubAudit))
	api("GET "+apiPrefix+"/users", s.operatorOnly(s.listUsers))
	api("GET "+apiPrefix+"/users/{id}", s.profile)
	api("PUT "+apiPrefix+"/users/{id}", s.operatorOnly(s.updateUser))
	api("DELETE "+apiPrefix+"/users/{id}/identities/{identity}", s.operatorOnly(s.removeIdentity))
	api("GET "+apiPrefix+"/invites", s.operatorOnly(s.listInvites))
	api("POST "+apiPrefix+"/invites", s.operatorOnly(s.createHubInvite))
	api("DELETE "+apiPrefix+"/invites/{id}", s.revokeInvite)
	mux.HandleFunc("POST "+apiPrefix+"/invites/peek", s.peekInvite)
	mux.HandleFunc("POST "+apiPrefix+"/invites/register", s.registerInvite)
	mux.HandleFunc("POST "+apiPrefix+"/invites/sso", s.inviteSSO)
	api("POST "+apiPrefix+"/invites/accept", s.acceptInvite)

	const project = apiPrefix + "/p/{project}"
	api("GET "+project, s.project)
	api("POST "+project+"/spawn", s.spawn)
	api("GET "+project+"/tasks", s.tasks)
	api("GET "+project+"/tasks/{id}", s.task)
	api("DELETE "+project+"/tasks/{id}", s.dismissTask)
	api("GET "+project+"/spec", s.spec)
	api("GET "+project+"/templates", s.templates)
	api("GET "+project+"/services", s.services)
	api("GET "+project+"/resources", s.resources)
	api("GET "+project+"/removed", s.removed)
	api("DELETE "+project+"/removed/{name}", s.prune)
	api("GET "+project+"/members", s.members)
	api("POST "+project+"/members", s.setRole)
	api("GET "+project+"/invites", s.projectInvites)
	api("POST "+project+"/invites", s.createProjectInvite)
	api("POST "+project+"/unlink", s.unlinkProject)
	api("GET "+project+"/audit", s.audit)
	api("GET "+project+"/network", s.network)
	api("GET "+project+"/graph", s.graph)
	api("GET "+project+"/jobs", s.jobs)
	api("GET "+project+"/jobs/{job}", s.job)
	api("POST "+project+"/jobs/{job}/approve", s.approveJob)
	api("POST "+project+"/jobs/{job}/deny", s.denyJob)
	api("POST "+project+"/jobs/{job}/kill", s.killJob)
	api("GET "+project+"/a/{agent}", s.agent)
	api("POST "+project+"/a/{agent}/{verb}", s.operate)
	api("GET "+project+"/a/{agent}/logs", s.logs)
	api("GET "+project+"/a/{agent}/terminal", s.terminal)
	api("GET "+project+"/a/{agent}/chat", s.richChat)
	api("GET "+project+"/a/{agent}/messages", s.agentMessages)
	api("GET "+project+"/a/{agent}/messages/{id}", s.chatMessage)
	api("GET "+project+"/workspaces", s.workspaces)
	api("GET "+project+"/files/{workspace}/{path...}", s.files)
	api("GET "+project+"/worktrees/{workspace}/{instance}/{path...}", s.files)
	if !s.opts.OwnLink {
		mux.HandleFunc("GET "+hublink.Path, s.link)
	}
	if s.opts.PreviewDomain != "" {
		mux.HandleFunc("GET /preview/{host}", s.previewStart)
	}
	app := s.appHandler()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, apiPrefix+"/"):
			s.apiFail(w, http.StatusNotFound, "not_found", "There is no such API call.")
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			app.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	return s.withClient(s.sameOrigin(s.jsonOnly(securityHeaders(mux))))
}

// withClient gives what a request does its address, for the audit log.
func (s *Server) withClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(s.clientContext(r.Context(), r)))
	})
}

func (s *Server) clientContext(ctx context.Context, r *http.Request) context.Context {
	if client := s.urls.ClientIP(r); client.IsValid() {
		return store.WithClient(ctx, client.String())
	}
	return ctx
}

// LinkHandler is the link endpoint alone, for a listener of its own: all that has to be reachable by the projects. It serves registered
// keys and links that present a code, and no page of the hub.
func (s *Server) LinkHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET "+hublink.Path, s.link)
	return mux
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' ws: wss:; img-src 'self' data: https:; font-src 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin refuses a state-changing request that does not come from the hub's own pages: the session cookie is SameSite=Lax,
// and this is the second wall.
func (s *Server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if changesState(r.Method) {
			origin := r.Header.Get("Origin")
			if origin == "" || origin != s.urls.Base(r) {
				s.apiFail(w, http.StatusForbidden, "forbidden", "Cross-site request refused.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// appHandler serves the built app: a file of it when the address names one, and index.html for every other address, so the app's own
// routes (/p/p1a2b3c4d5e6, /settings/links) survive a reload. Built files carry a hash in their name and may be cached for good.
func (s *Server) appHandler() http.Handler {
	files := http.FileServerFS(s.static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if info, err := fs.Stat(s.static, name); name != "" && err == nil && !info.IsDir() && name != "index.html" {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			switch name {
			case "manifest.webmanifest":
				w.Header().Set("Content-Type", "application/manifest+json")
			case "sw.js":
				w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
				w.Header().Set("Service-Worker-Allowed", "/")
			}
			files.ServeHTTP(w, r)
			return
		}
		// A missing hashed asset is a 404, never index.html: the service worker caches /assets/ and must not cache HTML there.
		if name == "assets" || strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
		index, err := fs.ReadFile(s.static, "index.html")
		if err != nil {
			http.Error(w, "the web app is not built into this binary (make hub-web)", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(index) // the client went away: nothing to tell it
	})
}

// --- login ---------------------------------------------------------------------------------------------------------------------

func (s *Server) cookie(r *http.Request, name, value string, ttl time.Duration) *http.Cookie {
	return &http.Cookie{Name: s.cookieName(r, name), Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.urls.Secure(r), MaxAge: int(ttl.Seconds())}
}

// cookieName is the name a cookie has on this request. Over https only the prefixed one is read: an unprefixed cookie of the same
// name is somebody else's, however valid its value.
func (s *Server) cookieName(r *http.Request, name string) string {
	if s.urls.Secure(r) {
		return hostOnly + name
	}
	return name
}

// readCookie finds one of the hub's own cookies on a request.
func (s *Server) readCookie(r *http.Request, name string) (*http.Cookie, error) {
	return r.Cookie(s.cookieName(r, name))
}

// safeNext only lets a path of this hub through: a login link must not become an open redirect. Control characters are refused
// as well as backslashes: browsers drop tabs and newlines from a URL, so "/<tab>/evil.example" would be "//evil.example" to them.
func safeNext(next string) string {
	if len(next) > 1 && next[0] == '/' && next[1] != '/' && next[1] != '\\' &&
		!strings.Contains(next, "\\") && strings.IndexFunc(next, unicode.IsControl) < 0 {
		if u, err := url.Parse(next); err == nil && u.Scheme == "" && u.Host == "" {
			return next
		}
	}
	return "/"
}

// signInOptions tells the sign-in page which ways in exist; it needs no session.
func (s *Server) signInOptions(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"local": s.hub.SignIn().LocalLogin, "sso": ""}
	if s.auth != nil {
		out["sso"] = s.opts.SSOName
	}
	writeJSON(w, http.StatusOK, out)
}

// passwordLogin signs in with the starter account's username and password. Every failure answers the same, and an account that
// failed several times in a row waits longer and longer before the next try.
func (s *Server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		s.apiFail(w, http.StatusUnsupportedMediaType, "bad_request", "Send application/json.")
		return
	}
	var body struct{ Username, Password string }
	if !decode(w, r, &body) {
		return
	}
	if !s.hub.SignIn().LocalLogin {
		s.apiFail(w, http.StatusNotFound, "not_found", "Signing in with a password is turned off.")
		return
	}
	key := strings.ToLower(strings.TrimSpace(body.Username))
	if wait := s.limit.try(key); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+1)))
		s.apiFail(w, http.StatusTooManyRequests, "too_many", fmt.Sprintf("Too many failed sign-ins. Try again in %d seconds.", int(wait.Seconds()+1)))
		return
	}
	user, err := s.hub.PasswordLogin(r.Context(), strings.TrimSpace(body.Username), body.Password)
	if err != nil {
		if errors.Is(err, hub.ErrBadLogin) {
			s.apiFail(w, http.StatusUnauthorized, "bad_login", "Wrong username or password.")
			return
		}
		s.problem(w, r, err)
		return
	}
	s.limit.reset(key)
	token, err := s.hub.Store().NewSession(r.Context(), user.ID, store.MethodPassword, "", s.session)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	http.SetCookie(w, s.cookie(r, sessionCookie, token, s.session))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// loginState is what the login cookie keeps between the redirect to the provider and the callback. link is the user an identity
// is being linked to; empty for a sign-in. invite is the code a sign-in came with: the cookie is HttpOnly, and goes with the callback.
type loginState struct {
	state, nonce, verifier, next, link, invite string
}

func (l loginState) encode() string {
	parts := []string{l.state, l.nonce, l.verifier, l.next, l.link, l.invite}
	for i := range parts {
		parts[i] = url.QueryEscape(parts[i])
	}
	return strings.Join(parts, "|")
}

func decodeLoginState(v string) (loginState, bool) {
	parts := strings.Split(v, "|")
	if len(parts) != 6 {
		return loginState{}, false
	}
	for i := range parts {
		parts[i], _ = url.QueryUnescape(parts[i])
	}
	return loginState{state: parts[0], nonce: parts[1], verifier: parts[2], next: parts[3], link: parts[4], invite: parts[5]}, true
}

// providerURL is where to send the browser to sign in at the provider (or link an account there), with the login cookie set.
func (s *Server) providerURL(w http.ResponseWriter, r *http.Request, next, link, invite string) (string, error) {
	l := loginState{state: auth.Random(), nonce: auth.Random(), verifier: auth.NewVerifier(), next: safeNext(next), link: link, invite: invite}
	target, err := s.auth.AuthCodeURL(r.Context(), s.urls.Base(r)+"/auth/callback", l.state, l.nonce, l.verifier)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, s.cookie(r, loginCookie, l.encode(), 10*time.Minute))
	return target, nil
}

func (s *Server) loginStart(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		s.loginFail(w, r, failNoSSO)
		return
	}
	target, err := s.providerURL(w, r, r.URL.Query().Get("next"), "", "")
	if err != nil {
		s.log.Error("login", "err", err)
		s.loginFail(w, r, failLogin)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// linkStart begins linking an identity at the provider to the signed-in user. It is a POST, so no other page can start it for
// them; the app sends the browser to the address it answers.
func (s *Server) linkStart(w http.ResponseWriter, r *http.Request, user store.User) {
	if s.auth == nil {
		s.apiFail(w, http.StatusNotFound, "not_found", "Single sign-on is not configured.")
		return
	}
	target, err := s.providerURL(w, r, "/settings/account", user.ID, "")
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": target})
}

func (s *Server) loginCallback(w http.ResponseWriter, r *http.Request) {
	c, err := s.readCookie(r, loginCookie)
	if err != nil || s.auth == nil {
		s.loginFail(w, r, failNotStarted)
		return
	}
	http.SetCookie(w, s.cookie(r, loginCookie, "", -time.Hour))
	l, ok := decodeLoginState(c.Value)
	if !ok {
		s.loginFail(w, r, failState)
		return
	}
	if r.URL.Query().Get("state") != l.state || l.state == "" {
		s.loginFail(w, r, failState)
		return
	}
	fail := s.loginFail
	if l.link != "" {
		fail = func(w http.ResponseWriter, r *http.Request, code string) {
			http.Redirect(w, r, "/settings/account?error="+code, http.StatusSeeOther)
		}
	}
	if e := r.URL.Query().Get("error"); e != "" {
		s.log.Warn("the login provider refused", "error", e, "description", r.URL.Query().Get("error_description"))
		fail(w, r, failProvider)
		return
	}
	claims, err := s.auth.Complete(r.Context(), s.urls.Base(r)+"/auth/callback", r.URL.Query().Get("code"), l.nonce, l.verifier)
	if err != nil {
		s.log.Warn("login failed", "err", err)
		fail(w, r, failLogin)
		return
	}
	profile := store.Profile{Email: claims.Email, EmailVerified: claims.EmailVerified, Name: claims.Name, PreferredUsername: claims.PreferredUsername, Picture: claims.Picture}
	if l.link != "" {
		s.linkCallback(w, r, l, claims, profile, fail)
		return
	}
	user, identityID, unspent, err := s.hub.IdentityLogin(r.Context(), claims.Issuer, claims.Subject, profile, l.invite)
	switch {
	case errors.Is(err, hub.ErrNoInvite):
		fail(w, r, failNoInvite)
		return
	case errors.Is(err, hub.ErrBadInvite):
		fail(w, r, failBadInvite)
		return
	case errors.Is(err, hub.ErrSignInRefused):
		fail(w, r, failRefused)
		return
	case err != nil:
		s.log.Warn("login failed", "err", err)
		fail(w, r, failLogin)
		return
	}
	token, err := s.hub.Store().NewSession(r.Context(), user.ID, store.MethodIdentity, identityID, s.session)
	if err != nil {
		s.log.Error("login", "err", err)
		fail(w, r, failLogin)
		return
	}
	http.SetCookie(w, s.cookie(r, sessionCookie, token, s.session))
	if unspent {
		if _, err := s.hub.AcceptInvite(r.Context(), user, l.invite); err != nil {
			http.Redirect(w, r, "/?invite=gone", http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, safeNext(l.next), http.StatusSeeOther)
}

// linkCallback adds the identity to the user who started the link, if they are still the one signed in. No session is made.
func (s *Server) linkCallback(w http.ResponseWriter, r *http.Request, l loginState, claims auth.Claims, profile store.Profile, fail func(http.ResponseWriter, *http.Request, string)) {
	var user store.User
	c, err := s.readCookie(r, sessionCookie)
	if err == nil {
		user, err = s.hub.Store().SessionUser(r.Context(), c.Value)
	}
	if err != nil || user.ID != l.link {
		s.loginFail(w, r, failLinkStale)
		return
	}
	if _, err := s.hub.LinkIdentity(r.Context(), user, claims.Issuer, claims.Subject, profile); err != nil {
		switch {
		case errors.As(err, new(*store.IdentityTakenError)):
			fail(w, r, failIdentityTaken)
		case errors.Is(err, hub.ErrIssuerLinked):
			fail(w, r, failIssuerLinked)
		default:
			s.log.Warn("linking failed", "err", err)
			fail(w, r, failLink)
		}
		return
	}
	http.Redirect(w, r, "/settings/account?linked=1", http.StatusSeeOther)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Why a sign-in or a link failed, as the app hears it in the address. An address can be written by anybody, so what it shows is never taken from
// one: it has words for these codes (hub/web/src/lib/signin.ts) and for nothing else, and the details are in the hub's log.
const (
	failNoSSO         = "no_sso"
	failNotStarted    = "not_started"
	failState         = "bad_state"
	failProvider      = "provider_refused"
	failLogin         = "login_failed"
	failNoInvite      = "no_invite"
	failBadInvite     = "bad_invite"
	failRefused       = "refused"
	failLinkStale     = "link_stale"
	failIdentityTaken = "identity_taken"
	failIssuerLinked  = "issuer_linked"
	failLink          = "link_failed"
)

// loginFail sends the browser back to the sign-in screen with the code of what went wrong.
func (s *Server) loginFail(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/login?error="+code, http.StatusSeeOther)
}

// --- terminals of a session --------------------------------------------------------------------------------------------------

// trackTerminal registers an open terminal under the session that opened it; the returned func forgets it.
func (s *Server) trackTerminal(sessionHash string, cancel context.CancelFunc) func() {
	key := new(int)
	s.termMu.Lock()
	if s.terminals[sessionHash] == nil {
		s.terminals[sessionHash] = map[*int]context.CancelFunc{}
	}
	s.terminals[sessionHash][key] = cancel
	s.termMu.Unlock()
	return func() {
		s.termMu.Lock()
		delete(s.terminals[sessionHash], key)
		if len(s.terminals[sessionHash]) == 0 {
			delete(s.terminals, sessionHash)
		}
		s.termMu.Unlock()
	}
}

// endTerminals closes the terminals of sessions that ended: a session's end is the end of what it opened.
func (s *Server) endTerminals(sessionHashes []string) {
	s.termMu.Lock()
	defer s.termMu.Unlock()
	for _, h := range sessionHashes {
		for _, cancel := range s.terminals[h] {
			cancel()
		}
	}
}

type authedHandler func(w http.ResponseWriter, r *http.Request, user store.User)

func (s *Server) authed(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.readCookie(r, sessionCookie)
		var user store.User
		if err == nil {
			user, err = s.hub.Store().SessionUser(r.Context(), c.Value)
		}
		if err != nil {
			s.apiFail(w, http.StatusUnauthorized, "unauthorized", "Sign in again.")
			return
		}
		next(w, r, user)
	}
}
