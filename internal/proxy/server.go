// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"golang.org/x/crypto/ssh"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/seal"
)

const (
	dialTimeout             = 10 * time.Second
	defaultHandshakeTimeout = 10 * time.Second
	allowedPort             = "443"
	maxToken                = 256
)

// Server is the CONNECT proxy agents use for all egress.
type Server struct {
	minter *Minter
	audit  *Audit
	policy atomic.Pointer[Policy]
	// keys are derived from the policy's secret key: they make the agents' stand-ins (StandIn). Nil without one.
	keys atomic.Pointer[seal.Keys]
	// agents maps each bound agent to its credentials and profile. It is replaced as a whole on every
	// change (agentsMu orders the changes), so a connection reads it without a lock.
	agents   atomic.Pointer[map[string]Binding]
	agentsMu sync.Mutex
	// jobs are the credentials of approved jobs, by job id, from approval to the end of the run (see jobs.go). jobsMu orders
	// them; a lookup copies the binding under the read lock. jobTombs remembers the ids whose credential ended, until no credential
	// of them could live, so an approval cannot be minted again for one.
	jobs     map[string]*JobBinding
	jobTombs map[string]time.Time
	jobsMu   sync.RWMutex

	// Transport and Dial, when set, reach the upstream of intercepted and tunnelled hosts instead of what the policy's
	// upstream says. Tests set them.
	Transport http.RoundTripper
	Dial      func(ctx context.Context, network, address string) (net.Conn, error)
	upstream  atomic.Pointer[upstream]
	// signIns are the sign-ins of the OAuth services, kept in the store (see UseStore).
	signIns *signIns

	// MaxPerAgent and MaxTotal bound the connections one agent, and all of them, may hold open;
	// IdleTimeout closes a connection that has moved no data for that long.
	MaxPerAgent int
	MaxTotal    int
	IdleTimeout time.Duration
	// HandshakeTimeout is the hard limit for a client's TLS handshake with the proxy, however it trickles.
	HandshakeTimeout time.Duration
	limits           limiter

	// DialSSH reaches the ssh servers of profiles. Tests replace it; the default refuses loopback and metadata addresses.
	DialSSH func(ctx context.Context, network, address string) (net.Conn, error)
	// SSHKeepAlive is how often a connection of the ssh listener, and the one it opened to a server, is probed; SSHIdleTimeout
	// closes a connection none of whose sessions moved data for that long.
	SSHKeepAlive   time.Duration
	SSHIdleTimeout time.Duration
	sshHostKey     atomic.Pointer[ssh.Signer]
	handshakes     handshakeGate
	sshMu          sync.Mutex
	sshConns       map[string]map[*sshConn]struct{}
}

func NewServer(ca *CA, audit *Audit) *Server {
	s := &Server{
		MaxPerAgent:      defaultMaxPerAgent,
		MaxTotal:         defaultMaxTotal,
		IdleTimeout:      defaultIdleTimeout,
		HandshakeTimeout: defaultHandshakeTimeout,
		minter:           NewMinter(ca),
		audit:            audit,
		jobs:             map[string]*JobBinding{},
		jobTombs:         map[string]time.Time{},
	}
	if err := s.setUpstream(Upstream{}); err != nil {
		panic(err) // the public internet and the system roots: nothing to fail
	}
	s.UseStore(nil)
	return s
}

// idleTimeout and handshakeTimeout are the configured values, or the default for one left at zero.
func (s *Server) idleTimeout() time.Duration {
	if s.IdleTimeout <= 0 {
		return defaultIdleTimeout
	}
	return s.IdleTimeout
}

func (s *Server) handshakeTimeout() time.Duration {
	if s.HandshakeTimeout <= 0 {
		return defaultHandshakeTimeout
	}
	return s.HandshakeTimeout
}

// UseStore keeps the sign-ins of the OAuth services in store; nil keeps none (a proxy that is not serving).
func (s *Server) UseStore(store *Store) {
	s.signIns = newSignIns(store)
	s.signIns.refresh = s.refreshUpstream
}

// SetCA switches the CA that signs the certificates of intercepted hosts.
func (s *Server) SetCA(ca *CA) { s.minter.SetCA(ca) }

// SetPolicy atomically replaces the profiles, and the upstream they are reached through. Until one is set, everything
// is denied. The agents bound to profiles stay bound: a changed profile takes effect for them at once.
func (s *Server) SetPolicy(policy *Policy) error {
	var config Upstream
	if policy.Upstream != nil {
		config = *policy.Upstream
	}
	if err := s.setUpstream(config); err != nil {
		return err
	}
	keys, err := seal.New([]byte(policy.SecretKey), policy.Project)
	if err != nil {
		keys = nil // no stand-in, so nothing is swapped: the operator API refuses such a policy, a test may not
	}
	s.keys.Store(keys)
	s.policy.Store(policy)
	return nil
}

// BindAgent lets an agent use a profile of the loaded policy, under a token. id is the agent's instance id, its proxy
// credential user name. The policy comes first: a binding to a profile nobody loaded would silently deny everything.
func (s *Server) BindAgent(id string, binding Binding) error {
	if binding.Token == "" {
		return errors.New("a binding needs a token")
	}
	if !names.InstanceID(id) {
		return errors.New("a binding needs the agent's instance id")
	}
	policy := s.policy.Load()
	if policy == nil {
		return errors.New("no egress policy is loaded: run `egzo project up` first")
	}
	if _, ok := policy.Profiles[binding.Profile]; !ok {
		return fmt.Errorf("the loaded policy has no egress profile %q", binding.Profile)
	}
	if binding.SSHKey != "" {
		if err := checkIdentityKey(binding.SSHKey); err != nil {
			return err
		}
	}
	s.agentsMu.Lock()
	defer s.agentsMu.Unlock()
	var previous string
	if current := s.agents.Load(); current != nil {
		previous = (*current)[id].SSHKey
	}
	if previous != "" && previous != binding.SSHKey {
		defer s.closeSSH(id)
	}
	next := map[string]Binding{id: binding}
	if current := s.agents.Load(); current != nil {
		for key, value := range *current {
			if key != id {
				next[key] = value
			}
		}
	}
	s.agents.Store(&next)
	return nil
}

// checkIdentityKey accepts the one kind of key egzo makes for an instance: an ed25519 public key line.
func checkIdentityKey(line string) error {
	key, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(strings.TrimSpace(string(rest))) > 0 || key.Type() != ssh.KeyAlgoED25519 {
		return errors.New("the ssh identity of an agent is an ed25519 public key line")
	}
	return nil
}

// UnbindAgent removes an agent's credentials: it cannot reach anything through the proxy again. Unknown
// ids are fine.
func (s *Server) UnbindAgent(id string) {
	s.agentsMu.Lock()
	defer s.agentsMu.Unlock()
	defer s.closeSSH(id)
	current := s.agents.Load()
	if current == nil {
		return
	}
	next := make(map[string]Binding, len(*current))
	for key, value := range *current {
		if key != id {
			next[key] = value
		}
	}
	s.agents.Store(&next)
}

// BoundAgents lists the agents that may use the proxy, sorted.
func (s *Server) BoundAgents() []string {
	names := []string{}
	if current := s.agents.Load(); current != nil {
		for name := range *current {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// authenticate finds the profile an agent's proxy credentials give it, and the binding that names it. agent is the credential's
// user name: the agent's instance id.
func (s *Server) authenticate(policy *Policy, agent, token string) (*Profile, Binding) {
	current := s.agents.Load()
	if current == nil {
		return nil, Binding{}
	}
	// No real token is this long: refuse before hashing, so a huge value costs nothing.
	if len(token) > maxToken {
		return nil, Binding{}
	}
	// An unknown agent takes the same path as a wrong token: the comparison always runs, on digests, so
	// neither the answer's timing nor the token's length tells which agents exist.
	binding, ok := (*current)[agent]
	expected := sha256.Sum256([]byte(binding.Token))
	given := sha256.Sum256([]byte(token))
	match := subtle.ConstantTimeCompare(expected[:], given[:]) == 1
	if !ok || binding.Token == "" || !match {
		return nil, Binding{}
	}
	profile, ok := policy.Profiles[binding.Profile]
	if !ok {
		return nil, Binding{}
	}
	return &profile, binding
}

// PolicyHash is the hash of the loaded policy, or empty when none is loaded.
func (s *Server) PolicyHash() string {
	if policy := s.policy.Load(); policy != nil {
		return policy.Hash
	}
	return ""
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A job fetches its approved secrets from the proxy itself, on the listener HTTPS_PROXY names: that request reaches no host.
	if r.URL.Path == JobSecretsPath {
		s.serveJobSecrets(w, r)
		return
	}
	if r.Method != http.MethodConnect {
		http.Error(w, "egzo proxy supports CONNECT only", http.StatusMethodNotAllowed)
		return
	}

	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "bad CONNECT target", http.StatusBadRequest)
		return
	}
	host = names.NormalizeHost(host)
	c := newConn(s.audit, HTTPS, r.RemoteAddr)
	c.userAgent = r.Header.Get("User-Agent")
	// What no host is called is not one: it is kept out of the trail's hosts, and refused once the agent is known.
	isHost := names.Host(host) && !nonCanonicalNumericHost(host)
	if isHost {
		c.host = host
	}

	agent, token, hasCredentials := proxyCredentials(r)
	if hasCredentials {
		if s.isJob(agent) {
			c.claimsJob(agent)
		} else {
			c.claimsAgent(agent)
		}
	}
	policy := s.policy.Load()
	if policy == nil {
		// Not the agent's fault, and no use asking for credentials: the proxy lost its policy (it
		// lives in memory) and is waiting for `egzo project up` to load it again.
		c.decide(KindConnect, OutcomeDeny, because(CodeNoPolicy, "no egress policy loaded: run `egzo project up`"))
		http.Error(w, "egzo: this proxy has no egress policy loaded (it was restarted): run `egzo project up`", http.StatusServiceUnavailable)
		return
	}
	var agentPolicy *Profile
	var binding Binding
	var job *JobBinding
	if hasCredentials {
		agentPolicy, job = s.jobFor(policy, agent, token)
		if job == nil {
			agentPolicy, binding = s.authenticate(policy, agent, token)
		}
	}
	if agentPolicy == nil {
		if _, sent := r.Header["Proxy-Authorization"]; !sent {
			// How a browser starts: it sends credentials only once challenged. Not a denial.
			c.decide(KindConnect, OutcomeChallenge, because(CodeNoCredentials, "proxy credentials required"))
		} else {
			// The name is only claimed: nothing proves it, so it is no agent.
			c.decide(KindConnect, OutcomeDeny, because(CodeCredentials, "invalid proxy credentials"))
		}
		w.Header().Set("Proxy-Authenticate", `Basic realm="egzo"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	instance := agent
	if job != nil {
		c.fromJob(job.ID, job.Template, job.Profile)
		instance = job.ID
	} else {
		c.from(agent, binding.Profile)
	}

	if !isHost {
		c.decide(KindConnect, OutcomeDeny, because(CodeHost, "the CONNECT target "+quoteName(clip(host))+" is not a host name or address"))
		http.Error(w, "egzo: the CONNECT target is not a host name or address", http.StatusBadRequest)
		return
	}
	if port != allowedPort {
		c.decide(KindConnect, OutcomeDeny, because(CodePort, "only port 443 is allowed"))
		http.Error(w, "only port 443 is allowed", http.StatusForbidden)
		return
	}
	decision := agentPolicy.Decide(host)
	// A job gets the stand-ins and OAuth credentials of the services it was approved for, and of no other service of its profile;
	// a reload that drops one from the job template ends it here at once.
	if job != nil {
		services, _ := liveJobServices(policy, job)
		decision = approvedDecision(decision, services)
	}
	c.service = decision.Service
	if !decision.Allowed {
		c.decide(KindConnect, OutcomeDeny, because(CodeNotInProfile, decision.Reason))
		http.Error(w, "egzo: "+host+" is not allowed by this agent's egress profile", http.StatusForbidden)
		return
	}
	if ip := net.ParseIP(host); ip != nil && !isPublic(ip) {
		c.decide(KindConnect, OutcomeDeny, because(CodePrivateAddress, "not a public address"))
		http.Error(w, "egzo: "+host+" is not a public address", http.StatusForbidden)
		return
	}
	release, reason := s.limits.acquire(agent, s.MaxPerAgent, s.MaxTotal)
	if release == nil {
		c.decide(KindConnect, OutcomeDeny, because(CodeLimit, reason))
		http.Error(w, "egzo: "+reason, http.StatusServiceUnavailable)
		return
	}
	defer release()

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot hijack connection", http.StatusInternalServerError)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = client.Close() // best effort: a failed close changes nothing
		return
	}
	// A client may send its first TLS bytes without waiting for the 200: the HTTP server may already
	// have read them, and they belong to the tunnel.
	if n := buffered.Reader.Buffered(); n > 0 {
		pending, _ := buffered.Reader.Peek(n)
		client = &prefixedConn{Conn: client, pending: append([]byte(nil), pending...)}
	}

	if decision.Intercepted() {
		decision.Substitutions = s.withStandIns(decision.Substitutions, instance)
		s.intercept(client, c, decision)
		return
	}
	s.tunnel(client, c)
}

// proxyCredentials reads the agent instance id (or job id) and token from Proxy-Authorization.
func proxyCredentials(r *http.Request) (agent, token string, ok bool) {
	header := r.Header.Get("Proxy-Authorization")
	scheme, encoded, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", "", false
	}
	agent, token, ok = strings.Cut(string(decoded), ":")
	return agent, token, ok
}

// tunnel connects the agent straight to the host: the proxy sees the host name, never the traffic.
func (s *Server) tunnel(client net.Conn, c *conn) {
	defer func() { _ = client.Close() }() // done with it: a failed close changes nothing

	// The tunnel was approved for host: the TLS server name must say the same, or an allowed name
	// could be used to reach a different server (domain fronting).
	started := time.Now()
	hello, serverName, ech, err := readClientHello(client)
	switch {
	case err != nil && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)):
		c.decide(KindConnect, OutcomeError, because(CodeAborted, "client closed before sending a ClientHello"))
		return
	case err != nil:
		c.decide(KindConnect, OutcomeDeny, because(CodeClientHello, err.Error()))
		return
	case !strings.EqualFold(serverName, c.host):
		c.decide(KindConnect, OutcomeDeny, because(CodeSNIMismatch, "TLS server name "+quoteName(serverName)+" differs from the approved host"))
		return
	}

	if ech {
		// The hello may hide the server it really asks for, and the proxy cannot tell a harmless one from
		// one that does: never tunnel it, terminate TLS here and check the real certificate ourselves.
		// The upstream is not contacted until a request inside names the approved host.
		s.terminate(&prefixedConn{Conn: client, pending: hello}, c, Decision{}, true)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	upstream, err := s.dial(ctx, "tcp", net.JoinHostPort(c.host, allowedPort))
	if err != nil {
		c.decide(KindConnect, OutcomeError, because(CodeDial, "dial: "+err.Error()))
		return
	}
	defer func() { _ = upstream.Close() }() // done with it: a failed close changes nothing
	if _, err := upstream.Write(hello); err != nil {
		c.decide(KindConnect, OutcomeError, because(CodeDial, "write: "+err.Error()))
		return
	}
	c.log(Event{Kind: KindConnect, Decision: OutcomeAllow, Mode: ModeTunnel, Service: c.service})

	var wg sync.WaitGroup
	var up, down int64
	wg.Add(2)
	pump := func(dst, src net.Conn, counted *int64) {
		defer wg.Done()
		*counted = copyIdle(dst, src, s.idleTimeout())
		if closer, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite() // best effort: a failed half-close changes nothing
		}
	}
	up = int64(len(hello))
	var sent int64
	go pump(upstream, client, &sent)
	go pump(client, upstream, &down)
	wg.Wait()
	c.closed(up+sent, down, started, nil)
}

// prefixedConn reads bytes that were already taken off the connection before the rest.
type prefixedConn struct {
	net.Conn
	pending []byte
}

func (c *prefixedConn) Read(p []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

func (c *prefixedConn) CloseWrite() error {
	if closer, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return nil
}

// countingConn counts the bytes that move on the connection.
type countingConn struct {
	net.Conn
	read, written atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.written.Add(int64(n))
	return n, err
}

// intercept terminates the agent's TLS with a certificate from the project CA so the proxy can swap
// the agent's stand-in for the credential, then forwards each request to the real host. Toward the agent it always speaks
// HTTP/1.1, whatever the upstream speaks.
func (s *Server) intercept(client net.Conn, c *conn, decision Decision) {
	s.terminate(client, c, decision, false)
}

// terminate is intercept for a connection that may have been read from already. With ech the client
// sent an Encrypted Client Hello at a plain tunnel: the connection is logged like a tunnel (an intercepted
// connect, then a close with the bytes that went through) and its requests are not. A host that is inspected
// never gets here with ech: it is intercepted from the start, and its requests are logged.
func (s *Server) terminate(client net.Conn, c *conn, decision Decision, ech bool) {
	started := time.Now()
	counted := &countingConn{Conn: client}
	client = counted
	defer func() { c.closed(counted.read.Load(), counted.written.Load(), started, nil) }()
	switch {
	case ech:
		c.log(Event{Kind: KindConnect, Decision: OutcomeAllow, Mode: ModeIntercept, Service: c.service,
			Reason: because(CodeECH, "the client sent Encrypted Client Hello, which can hide the server it asks for, so TLS is terminated here instead of tunneled")})
	case decision.OAuth != nil || len(decision.Substitutions) > 0 || len(decision.Endpoints) > 0:
		c.log(Event{Kind: KindConnect, Decision: OutcomeAllow, Mode: ModeInject, Service: c.service})
	default:
		c.log(Event{Kind: KindConnect, Decision: OutcomeAllow, Mode: ModeInspect, Service: c.service})
	}
	// The idle timeout applies from the first byte, but the handshake has a hard limit of its own that a
	// trickle of bytes cannot extend.
	idle := newIdleConn(client, s.idleTimeout())
	tlsConn := tls.Server(idle, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != "" && !strings.EqualFold(hello.ServerName, c.host) {
				return nil, errors.New("TLS server name does not match the CONNECT target")
			}
			return s.minter.Certificate(c.host)
		},
	})
	_ = idle.SetDeadline(time.Now().Add(s.handshakeTimeout())) // fails only once closed, which the next read or write reports
	if err := tlsConn.Handshake(); err != nil {
		// Clients such as Claude Code open connections ahead of time and drop them: not a denial.
		code := CodeTLSHandshake
		if errors.Is(err, io.EOF) || strings.Contains(err.Error(), "EOF") {
			code = CodeAborted
		}
		reason := "tls handshake: " + err.Error()
		if ech {
			reason = "the client sent Encrypted Client Hello, so egzo had to terminate TLS, and it probably does not trust the project CA (" + reason + "): the client must trust the project CA (the harness images do it with certutil, see docs/browser.md)"
		}
		c.decide(KindHandshake, OutcomeError, because(code, reason))
		_ = client.Close() // best effort: a failed close changes nothing
		return
	}
	_ = idle.SetDeadline(time.Time{}) // fails only once closed, which the next read or write reports

	listener := newConnListener(tlsConn)
	server := &http.Server{
		Handler:           s.interceptHandler(c, decision, ech),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       s.idleTimeout(),
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	_ = server.Serve(listener) // ends with the connection, which is all it serves
}

func (s *Server) interceptHandler(c *conn, decision Decision, quiet bool) http.Handler {
	host, oauth := c.host, decision.OAuth
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "https"
			r.Out.URL.Host = host
			r.Out.Host = host
			r.Out.Header.Del("Proxy-Authorization")
		},
		Transport:     s.transport(),
		FlushInterval: -1, // stream responses, such as model output, as they arrive
		ModifyResponse: func(response *http.Response) error {
			if !quiet {
				event := recordOf(response.Request).event(OutcomeAllow)
				event.Status = response.StatusCode
				c.log(event)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			event := recordOf(r).event(OutcomeError)
			event.Reason = because(CodeUpstream, err.Error())
			c.log(event)
			http.Error(w, "egzo: upstream error", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// TRACE would have an upstream that echoes it send back what the proxy added, an injected credential among them;
		// CONNECT means nothing inside a connection to one host. Some servers read methods without case.
		if strings.EqualFold(r.Method, http.MethodTrace) || strings.EqualFold(r.Method, http.MethodConnect) {
			c.log(Event{Kind: KindRequest, Decision: OutcomeDeny, Method: clip(r.Method), Path: r.URL.Path,
				Reason: because(CodeMethod, "the "+strings.ToUpper(r.Method)+" method is refused on a terminated connection")})
			w.Header().Set("Allow", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
			http.Error(w, "egzo: the "+strings.ToUpper(r.Method)+" method is refused", http.StatusMethodNotAllowed)
			return
		}
		// Requests inside the tunnel may only go to the host the tunnel was approved for.
		requested, ok := names.HostHeader(r.Host)
		if !ok {
			c.log(Event{Kind: KindRequest, Decision: OutcomeDeny, Method: r.Method, Reason: because(CodeHostHeader, "malformed Host header "+quoteName(clip(r.Host)))})
			http.Error(w, "bad Host header", http.StatusBadRequest)
			return
		}
		if requested != host {
			c.log(Event{Kind: KindRequest, Decision: OutcomeDeny, Method: r.Method, Reason: because(CodeHostMismatch, "request host "+quoteName(requested)+" differs from the approved tunnel host")})
			http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
			return
		}
		// What the audit says of the request is taken before anything is swapped: the path the agent wrote, never one with
		// a secret in it.
		record := &requestRecord{Method: r.Method, Path: r.URL.Path}
		if escaped := r.URL.EscapedPath(); escaped != (&url.URL{Path: r.URL.Path}).EscapedPath() {
			record.RawPath = escaped
		}
		// A service with paths swaps only under them, and refuses a path under them that the server may read as another one.
		under := func(service string, paths []string) (covered, refused bool) {
			covered, refuse := covers(paths, r.URL.EscapedPath())
			switch {
			case refuse != "":
				reason := "the path " + refuse + ", under the paths the credential of service " + quoteName(service) + " is limited to: the server may read it as another path"
				event := record.event(OutcomeDeny)
				event.Reason = because(CodePath, reason)
				c.log(event)
				http.Error(w, "egzo: "+reason, http.StatusBadRequest)
				return false, true
			case !covered && record.Reason == nil:
				record.Reason = because(CodeOutsidePaths, "not under the paths of service "+quoteName(service)+", so sent without its credential")
			}
			return covered, false
		}
		standIn := false // the request is under the paths of an OAuth service: a stand-in token it carries is swapped
		if oauth != nil {
			covered, refused := under(oauth.Service, oauth.Paths)
			if refused {
				return
			}
			standIn = covered
		}
		var subs []Substitution
		for _, sub := range decision.Substitutions {
			covered, refused := under(sub.Service, sub.Paths)
			if refused {
				return
			}
			if covered {
				subs = append(subs, sub)
			}
		}
		for _, endpoint := range decision.Endpoints {
			var status int
			var reason *Reason
			switch {
			case r.Method != http.MethodPost:
				continue
			case endpoint.Token != "" && r.URL.EscapedPath() == endpoint.Token:
				status, reason = s.serveToken(w, r, endpoint.Service, endpoint.OAuth)
			case endpoint.Revoke != "" && r.URL.EscapedPath() == endpoint.Revoke:
				status, reason = s.serveRevoke(w, r, endpoint.Service, endpoint.OAuth)
			default:
				continue
			}
			// A refused sign-in is always audited; a revoke that ended nothing says so.
			event := Event{Kind: KindRequest, Decision: OutcomeAllow, Method: r.Method, Path: r.URL.Path, Status: status, Reason: reason}
			if reason != nil && status >= 400 {
				event.Decision = OutcomeDeny
			}
			if !quiet || reason != nil {
				c.log(event)
			}
			return
		}
		if standIn {
			// A stand-in bearer token becomes the real one; any other token is the client's own.
			if token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); bearer && isStandIn(token) {
				real, err := s.signIns.access(r.Context(), oauth.Service, oauth.OAuth, token)
				if err != nil {
					event := record.event(OutcomeDeny)
					event.Reason = because(CodeSignIn, err.Error())
					c.log(event)
					signInError(w, oauth.Service, err)
					return
				}
				r.Header.Set("Authorization", "Bearer "+real)
				record.Injected = oauth.Service
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), requestRecordKey{}, record))
		if swap := newSwapper(subs); swap != nil {
			swapped, outside, status, reason := swap.apply(r)
			if status != 0 {
				event := record.event(OutcomeDeny)
				event.Reason = because(CodePlaceholder, reason)
				c.log(event)
				if status == http.StatusUnsupportedMediaType {
					acceptIdentityOnly(w)
				}
				http.Error(w, "egzo: "+reason, status)
				return
			}
			record.Substituted = swapped
			if len(outside) > 0 && record.Reason == nil {
				quoted := make([]string, len(outside))
				for i, service := range outside {
					quoted[i] = quoteName(service)
				}
				record.Reason = because(CodeOutsideFields, "the placeholder of service "+strings.Join(quoted, ", ")+
					" was outside the fields and headers it may go in, so it was sent as it was")
			}
		}
		proxy.ServeHTTP(w, r)
	})
}

// requestRecord is what the audit says of a request inside a terminated connection, from what the agent sent and what the
// proxy did to it.
type requestRecord struct {
	Method, Path, RawPath string
	Injected              string // the OAuth service whose token the proxy swapped in
	Substituted           []string
	Reason                *Reason
}

type requestRecordKey struct{}

// recordOf is the record of r, made when r came in.
func recordOf(r *http.Request) *requestRecord {
	if record, ok := r.Context().Value(requestRecordKey{}).(*requestRecord); ok {
		return record
	}
	return &requestRecord{Method: r.Method, Path: r.URL.Path}
}

// event is the request event of the record with decision. A request that is refused went nowhere: nothing was injected.
func (record *requestRecord) event(decision Outcome) Event {
	event := Event{Kind: KindRequest, Decision: decision, Method: record.Method, Path: record.Path, RawPath: record.RawPath,
		Injected: record.Injected, Substituted: record.Substituted, Reason: record.Reason}
	if decision == OutcomeDeny {
		event.Injected, event.Substituted, event.Reason = "", nil, nil
	}
	return event
}

// connListener serves exactly one connection with http.Server, then reports closed once that
// connection ends.
type connListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
}

func newConnListener(conn net.Conn) *connListener {
	l := &connListener{done: make(chan struct{})}
	l.conn = &notifyConn{Conn: conn, done: l.done}
	return l
}

func (l *connListener) Accept() (net.Conn, error) {
	var conn net.Conn
	l.once.Do(func() { conn = l.conn })
	if conn != nil {
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *connListener) Close() error   { return nil }
func (l *connListener) Addr() net.Addr { return l.conn.LocalAddr() }

type notifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *notifyConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

func quoteName(name string) string {
	if name == "" {
		return "(none)"
	}
	return `"` + name + `"`
}
