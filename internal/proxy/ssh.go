// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/egzo-ai/egzo/internal/names"
)

// The ssh listener is the ssh analogue of a TLS-intercepted host. An agent signs in with the key egzo made for its
// instance (the name of the server is the user it asks for); the proxy then opens its own connection to that server with the
// key from the profile and relays the sessions between the two. The key never reaches the agent, only the sessions of
// servers its profile names can be opened, and nothing is relayed that is not a plain session: no port forwarding, no
// agent forwarding, no X11.

const (
	defaultSSHKeepAlive   = 30 * time.Second
	defaultSSHIdleTimeout = time.Hour
	maxSSHSessions        = 10
	// maxSSHHandshakesPerSource bounds the handshakes in progress from one address (an agent has a network of its own);
	// maxSSHHandshakes bounds them all. They are counted before anyone is known.
	maxSSHHandshakesPerSource = 16
	maxSSHHandshakes          = 256
	keepAliveRequest          = "keepalive@openssh.com"
	keepAliveFailuresLimit    = 3
)

// handshakeGate counts the ssh handshakes in progress, by source address and in all.
type handshakeGate struct {
	mu       sync.Mutex
	total    int
	bySource map[string]int
}

// acquire takes a handshake slot for a connection from remote (host:port), or reports false when its source or the
// proxy has none left. release gives it back, once.
func (g *handshakeGate) acquire(remote string) (release func(), ok bool) {
	source := remote
	if host, _, err := net.SplitHostPort(remote); err == nil {
		source = host
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.total >= maxSSHHandshakes || g.bySource[source] >= maxSSHHandshakesPerSource {
		return nil, false
	}
	if g.bySource == nil {
		g.bySource = map[string]int{}
	}
	g.total++
	g.bySource[source]++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.total--
			if g.bySource[source]--; g.bySource[source] == 0 {
				delete(g.bySource, source)
			}
		})
	}, true
}

// SetSSHHostKey sets the key the ssh listener identifies itself with.
func (s *Server) SetSSHHostKey(key ssh.Signer) { s.sshHostKey.Store(&key) }

// ServeSSH accepts ssh connections from agents on listener until it is closed.
func (s *Server) ServeSSH(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.serveSSHConn(conn)
	}
}

func (s *Server) sshKeepAlive() time.Duration {
	if s.SSHKeepAlive <= 0 {
		return defaultSSHKeepAlive
	}
	return s.SSHKeepAlive
}

func (s *Server) sshIdleTimeout() time.Duration {
	if s.SSHIdleTimeout <= 0 {
		return defaultSSHIdleTimeout
	}
	return s.SSHIdleTimeout
}

// sshWho is who an ssh connection is from, once its identity key is proved: an agent (agent and instance) or a job
// (job id and job template), and the profile that decides its servers.
type sshWho struct {
	agent, instance, profile string
	job, jobTemplate         string
}

func (w sshWho) isJob() bool { return w.job != "" }

// trackedKey is the key of the connection set in sshConns: an agent's name or a job's id cannot be mistaken for the other.
func (w sshWho) trackedKey() string {
	if w.isJob() {
		return "job:" + w.job
	}
	return "agent:" + w.agent
}

func (w sshWho) limitKey() string {
	if w.isJob() {
		return "job " + w.job
	}
	return w.agent
}

// liveJobBinding returns a copy of the job's binding when it is still held and has not expired.
func (s *Server) liveJobBinding(id string) (JobBinding, bool) {
	now := time.Now()
	s.jobsMu.RLock()
	current := s.jobs[id]
	var binding JobBinding
	ok := current != nil && now.Before(current.Expires)
	if ok {
		binding = *current
	}
	s.jobsMu.RUnlock()
	return binding, ok
}

// sshIdentity finds the agent or job whose identity key is key. It looks at every binding, so the time it takes does not
// tell how many agents or jobs there are or which one matched.
func (s *Server) sshIdentity(key ssh.PublicKey) (who sshWho, ok bool) {
	wire := key.Marshal()
	if current := s.agents.Load(); current != nil {
		for name, candidate := range *current {
			if candidate.SSHKey == "" {
				continue
			}
			known, _, _, _, err := ssh.ParseAuthorizedKey([]byte(candidate.SSHKey))
			if err != nil {
				continue
			}
			if subtle.ConstantTimeCompare(known.Marshal(), wire) == 1 {
				who, ok = sshWho{agent: name, instance: candidate.Instance, profile: candidate.Profile}, true
			}
		}
	}
	// A job's identity key is derived from its token the same way as an agent's, so the job helper signs in with the token
	// it already holds as its proxy credential. Only live job bindings count: a revoked or expired one has no identity.
	type jobCandidate struct{ id, template, profile, token string }
	var candidates []jobCandidate
	now := time.Now()
	s.jobsMu.RLock()
	for id, job := range s.jobs {
		if job == nil || job.Token == "" || !now.Before(job.Expires) {
			continue
		}
		candidates = append(candidates, jobCandidate{id: id, template: job.Template, profile: job.Profile, token: job.Token})
	}
	s.jobsMu.RUnlock()
	for _, candidate := range candidates {
		known, err := identityPublicKey(candidate.token)
		if err != nil {
			continue
		}
		if subtle.ConstantTimeCompare(known.Marshal(), wire) == 1 {
			who, ok = sshWho{job: candidate.id, jobTemplate: candidate.template, profile: candidate.profile}, true
		}
	}
	return who, ok
}

// sshServerOf finds the server an agent's or job's profile names. The binding is read live, so unbinding an agent, revoking
// or expiring a job, or a policy reload takes effect at once.
func (s *Server) sshServerOf(who sshWho, name string) (SSHServer, bool) {
	policy := s.policy.Load()
	if policy == nil {
		return SSHServer{}, false
	}
	var profile string
	if who.isJob() {
		binding, ok := s.liveJobBinding(who.job)
		if !ok {
			return SSHServer{}, false
		}
		profile = binding.Profile
	} else {
		current := s.agents.Load()
		if current == nil {
			return SSHServer{}, false
		}
		binding, ok := (*current)[who.agent]
		if !ok {
			return SSHServer{}, false
		}
		profile = binding.Profile
	}
	for _, server := range policy.Profiles[profile].SSH {
		if server.Name == name {
			return server, true
		}
	}
	return SSHServer{}, false
}

func (s *Server) sshServerConfig() (*ssh.ServerConfig, error) {
	hostKey := s.sshHostKey.Load()
	if hostKey == nil {
		return nil, errors.New("the ssh listener has no host key")
	}
	config := &ssh.ServerConfig{
		ServerVersion: "SSH-2.0-egzo",
		MaxAuthTries:  3,
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			// What is decided here is returned in the permissions of this very key: x/crypto calls the callback for every key
			// a client offers, and only the one that signs is the identity (CVE-2024-45337).
			who, ok := s.sshIdentity(key)
			if !ok {
				return nil, errors.New("unknown identity")
			}
			if _, ok := s.sshServerOf(who, meta.User()); !ok {
				return nil, errors.New("no such server")
			}
			extensions := map[string]string{"profile": who.profile, "server": meta.User()}
			if who.isJob() {
				extensions["job"], extensions["job_template"] = who.job, who.jobTemplate
			} else {
				extensions["agent"], extensions["instance"] = who.agent, who.instance
			}
			return &ssh.Permissions{Extensions: extensions}, nil
		},
	}
	config.AddHostKey(*hostKey)
	return config, nil
}

func (s *Server) serveSSHConn(raw net.Conn) {
	defer func() { _ = raw.Close() }() // done with it: a failed close changes nothing
	release, ok := s.handshakes.acquire(raw.RemoteAddr().String())
	if !ok {
		return
	}
	c := newConn(s.audit, SSH, raw.RemoteAddr().String())
	config, err := s.sshServerConfig()
	if err != nil {
		release()
		c.decide(KindConnect, OutcomeError, because(CodeConfig, err.Error()))
		return
	}
	// Called once, at the client's first sign-in attempt: what the client says it is and the server it asks for are known by then.
	// A client that leaves before it is called never tried to sign in.
	signingIn := false
	config.BannerCallback = func(meta ssh.ConnMetadata) string {
		signingIn = true
		c.userAgent = string(meta.ClientVersion())
		if names.SSHServer(meta.User()) {
			c.server = meta.User()
		}
		return ""
	}
	_ = raw.SetDeadline(time.Now().Add(s.handshakeTimeout())) // fails only once closed, which the next read or write reports
	sc, channels, requests, err := ssh.NewServerConn(raw, config)
	release()
	if err != nil {
		if !signingIn {
			c.decide(KindConnect, OutcomeError, because(CodeAborted, "the client left before it signed in"))
			return
		}
		// Nothing about the attempt is proved (a key can be offered without a signature), so it is recorded without a name.
		c.decide(KindConnect, OutcomeDeny, because(CodeIdentity, "no valid identity for a server of a profile"))
		return
	}
	_ = raw.SetDeadline(time.Time{}) // fails only once closed, which the next read or write reports
	extensions := sc.Permissions.Extensions
	who := sshWho{agent: extensions["agent"], instance: extensions["instance"], profile: extensions["profile"],
		job: extensions["job"], jobTemplate: extensions["job_template"]}
	name := extensions["server"]
	if who.isJob() {
		c.fromJob(who.job, who.jobTemplate, who.profile)
	} else {
		c.from(who.agent, who.instance, who.profile)
	}
	c.server = name
	server, ok := s.sshServerOf(who, name)
	if !ok {
		// the policy, binding or job credential changed between the sign-in and now
		c.decide(KindConnect, OutcomeDeny, because(CodeIdentity, "the server is no longer in the profile"))
		_ = sc.Close() // best effort: a failed close changes nothing
		return
	}
	c.host = server.Host
	release, reason := s.limits.acquire(who.limitKey(), s.MaxPerAgent, s.MaxTotal)
	if release == nil {
		c.decide(KindConnect, OutcomeDeny, because(CodeLimit, reason))
		_ = sc.Close() // best effort: a failed close changes nothing
		return
	}
	defer release()

	conn := &sshConn{s: s, who: who, audit: c, name: name, client: sc, started: time.Now()}
	conn.server.Store(&server)
	conn.touch()
	if !s.trackSSH(who, conn) {
		c.decide(KindConnect, OutcomeDeny, because(CodeIdentity, "the credential is no longer bound to the proxy"))
		_ = sc.Close() // best effort: a failed close changes nothing
		return
	}
	defer s.untrackSSH(who, conn)
	if who.isJob() {
		stop := s.closeJobSSHWhenExpired(who.job)
		defer stop()
	}
	c.decide(KindConnect, OutcomeAllow, nil)
	conn.run(channels, requests)
}

// A bound agent's or live job's ssh connections are tracked so that unbinding the agent, changing its identity, or revoking
// or expiring the job closes them.
func (s *Server) trackSSH(who sshWho, conn *sshConn) bool {
	s.sshMu.Lock()
	defer s.sshMu.Unlock()
	if who.isJob() {
		if _, ok := s.liveJobBinding(who.job); !ok {
			return false
		}
	} else {
		current := s.agents.Load()
		if current == nil {
			return false
		}
		if _, ok := (*current)[who.agent]; !ok {
			return false
		}
	}
	if s.sshConns == nil {
		s.sshConns = map[string]map[*sshConn]struct{}{}
	}
	key := who.trackedKey()
	if s.sshConns[key] == nil {
		s.sshConns[key] = map[*sshConn]struct{}{}
	}
	s.sshConns[key][conn] = struct{}{}
	return true
}

func (s *Server) untrackSSH(who sshWho, conn *sshConn) {
	s.sshMu.Lock()
	defer s.sshMu.Unlock()
	key := who.trackedKey()
	delete(s.sshConns[key], conn)
	if len(s.sshConns[key]) == 0 {
		delete(s.sshConns, key)
	}
}

// closeSSH closes every ssh connection of an agent.
func (s *Server) closeSSH(agent string) { s.closeSSHKey("agent:" + agent) }

// closeJobSSH closes every ssh connection of a job.
func (s *Server) closeJobSSH(id string) { s.closeSSHKey("job:" + id) }

func (s *Server) closeSSHKey(key string) {
	s.sshMu.Lock()
	var open []*sshConn
	for conn := range s.sshConns[key] {
		open = append(open, conn)
	}
	s.sshMu.Unlock()
	for _, conn := range open {
		_ = conn.client.Close() // best effort: a failed close changes nothing
	}
}

// closeJobSSHWhenExpired arranges for the job's ssh connections to close when its credential expires. The returned stop
// cancels the timer when the connection ends first.
func (s *Server) closeJobSSHWhenExpired(id string) (stop func()) {
	s.jobsMu.RLock()
	job := s.jobs[id]
	var expires time.Time
	if job != nil {
		expires = job.Expires
	}
	s.jobsMu.RUnlock()
	if job == nil || !time.Now().Before(expires) {
		s.closeJobSSH(id)
		return func() {}
	}
	timer := time.AfterFunc(time.Until(expires), func() { s.closeJobSSH(id) })
	return func() { timer.Stop() }
}

// sshConn is one agent's or job's connection to the listener, and the one connection to the server that its sessions share.
type sshConn struct {
	s       *Server
	who     sshWho
	audit   *conn                     // the host follows the entry in use
	server  atomic.Pointer[SSHServer] // the entry in use: the one at sign-in, then the one dialed
	name    string
	client  *ssh.ServerConn
	started time.Time

	last atomic.Int64 // when data last moved, Unix nanoseconds
	up   atomic.Int64 // bytes from the agent to the server
	down atomic.Int64

	idled atomic.Bool // closed by the proxy for being idle

	mu       sync.Mutex
	upstream *ssh.Client
	failed   *dialFailure
	dialed   bool
}

func (c *sshConn) touch() { c.last.Store(time.Now().UnixNano()) }

// log writes an event of the connection, with the host of the entry in use.
func (c *sshConn) log(event Event) {
	event.Host = c.server.Load().Host
	c.audit.log(event)
}

func (c *sshConn) decide(k Kind, decision Outcome, reason *Reason) {
	c.log(Event{Kind: k, Decision: decision, Reason: reason})
}

// connect dials the server once for all the sessions of this connection.
func (c *sshConn) connect() (*ssh.Client, *dialFailure) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dialed {
		return c.upstream, c.failed
	}
	c.dialed = true
	// A server whose entry changed or went away since the client signed in is not dialed with the old entry.
	server, ok := c.s.sshServerOf(c.who, c.name)
	if !ok {
		c.failed = &dialFailure{Code: CodeNotInProfile, Public: "this server is not in your egress profile any more", Detail: "server no longer in the profile"}
		return nil, c.failed
	}
	c.server.Store(&server)
	client, failed := c.s.dialSSH(context.Background(), server)
	if failed != nil {
		c.failed = failed
		c.decide(KindUpstream, OutcomeError, because(failed.Code, failed.Detail))
		return nil, failed
	}
	c.upstream = client
	go keepAlive(client, c.s.sshKeepAlive(), func() { _ = client.Close() })
	return client, nil
}

func (c *sshConn) run(channels <-chan ssh.NewChannel, requests <-chan *ssh.Request) {
	done := make(chan struct{})
	defer close(done)
	go keepAlive(c.client, c.s.sshKeepAlive(), func() { _ = c.client.Close() })
	go c.watchIdle(done)

	go func() {
		for request := range requests {
			ok := false
			switch request.Type {
			case keepAliveRequest, "no-more-sessions@openssh.com":
				ok = true
			default:
				// tcpip-forward, streamlocal-forward and the rest: nothing is listened on for an agent.
				c.decide(KindRequest, OutcomeDeny, because(CodeForwarding, "global request refused: "+request.Type))
			}
			if request.WantReply {
				_ = request.Reply(ok, nil) // the channel went away: nothing to answer
			}
		}
	}()

	sessions := make(chan struct{}, maxSSHSessions)
	var wg sync.WaitGroup
	for channel := range channels {
		if channel.ChannelType() != "session" {
			// direct-tcpip, forwarded-tcpip, x11, streamlocal: the agent gets a shell or a command, never a way onward.
			c.decide(KindChannel, OutcomeDeny, because(CodeChannel, "channel refused: "+channel.ChannelType()))
			_ = channel.Reject(ssh.Prohibited, "egzo only relays ssh sessions") // the connection went away: nothing to refuse
			continue
		}
		select {
		case sessions <- struct{}{}:
		default:
			_ = channel.Reject(ssh.ResourceShortage, "too many sessions") // the connection went away: nothing to refuse
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sessions }()
			c.session(channel)
		}()
	}
	wg.Wait()
	c.mu.Lock()
	if c.upstream != nil {
		_ = c.upstream.Close() // best effort: a failed close changes nothing
	}
	c.mu.Unlock()
	var reason *Reason
	if c.idled.Load() {
		reason = because(CodeIdle, "closed after being idle")
	}
	c.log(Event{Kind: KindClose, BytesUp: c.up.Load(), BytesDown: c.down.Load(), DurationMs: time.Since(c.started).Milliseconds(), Reason: reason})
}

// watchIdle closes the connection when no session has moved data for the idle timeout.
func (c *sshConn) watchIdle(done <-chan struct{}) {
	idle := c.s.sshIdleTimeout()
	tick := idle / 4
	if tick <= 0 {
		tick = time.Millisecond
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if time.Since(time.Unix(0, c.last.Load())) > idle {
				c.idled.Store(true)
				_ = c.client.Close() // best effort: a failed close changes nothing
				return
			}
		}
	}
}

// keepAlive probes a connection and closes it when the other side stops answering.
func keepAlive(conn interface {
	SendRequest(string, bool, []byte) (bool, []byte, error)
}, every time.Duration, closeConn func()) {
	failures := 0
	for {
		time.Sleep(every)
		answered := make(chan error, 1)
		go func() {
			_, _, err := conn.SendRequest(keepAliveRequest, true, nil)
			answered <- err
		}()
		select {
		case err := <-answered:
			if err != nil {
				// The connection is closed: this ends the loop.
				return
			}
			failures = 0
		case <-time.After(every):
			if failures++; failures >= keepAliveFailuresLimit {
				closeConn()
				return
			}
		}
	}
}

type execRequest struct{ Command string }

// session relays one session channel: its requests both ways and its data.
func (c *sshConn) session(newChannel ssh.NewChannel) {
	upstream, failed := c.connect()
	if failed != nil {
		c.refuse(newChannel, failed.Public)
		return
	}
	remote, remoteRequests, err := upstream.OpenChannel("session", nil)
	if err != nil {
		c.decide(KindUpstream, OutcomeError, because(CodeSession, "could not open a session on the server: "+err.Error()))
		c.refuse(newChannel, "the server did not open a session")
		return
	}
	local, localRequests, err := newChannel.Accept()
	if err != nil {
		_ = remote.Close() // best effort: a failed close changes nothing
		return
	}

	// What the server sends ends when it closes the channel; what the agent sends ends when the agent's channel closes,
	// which happens after.
	var fromServer, fromAgent sync.WaitGroup
	copyData := func(wg *sync.WaitGroup, dst io.Writer, src io.Reader, counter *atomic.Int64) {
		defer wg.Done()
		buffer := make([]byte, 32<<10)
		for {
			n, err := src.Read(buffer)
			if n > 0 {
				c.touch()
				counter.Add(int64(n))
				if _, werr := dst.Write(buffer[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	fromServer.Add(3)
	go copyData(&fromServer, local, remote, &c.down)
	go copyData(&fromServer, local.Stderr(), remote.Stderr(), &c.down)
	go func() { // the server's requests (exit status and signal) to the agent
		defer fromServer.Done()
		for request := range remoteRequests {
			ok, _ := local.SendRequest(request.Type, request.WantReply, request.Payload)
			if request.WantReply {
				_ = request.Reply(ok, nil) // the channel went away: nothing to answer
			}
		}
	}()

	var forwarding sync.Mutex // held while a request of the agent is being passed on and answered
	fromAgent.Add(2)
	go func() { // the agent's input, then end of input
		copyData(&fromAgent, remote, local, &c.up)
		_ = remote.CloseWrite() // best effort: a failed half-close changes nothing
	}()
	go func() { // the agent's requests to the server
		defer fromAgent.Done()
		for request := range localRequests {
			forwarding.Lock()
			c.forward(request, remote)
			forwarding.Unlock()
		}
		// The agent's channel is closed: so is the command it ran.
		_ = remote.Close() // best effort: a failed close changes nothing
	}()
	fromServer.Wait()
	// The server may close the channel right after answering a request: the agent has that answer before the channel closes.
	func() {
		forwarding.Lock()
		defer forwarding.Unlock()
	}()
	_ = local.Close()  // best effort: a failed close changes nothing
	_ = remote.Close() // best effort: a failed close changes nothing
	fromAgent.Wait()
}

// forward passes one request of the agent to the server, or refuses it.
func (c *sshConn) forward(request *ssh.Request, remote ssh.Channel) {
	switch request.Type {
	case "pty-req", "window-change", "env", "signal", "break", "shell", "exec":
		switch request.Type {
		case "exec":
			var command execRequest
			if ssh.Unmarshal(request.Payload, &command) != nil {
				c.reply(request, false)
				return
			}
			c.log(Event{Kind: KindExec, Decision: OutcomeAllow, Command: command.Command})
		case "shell":
			c.decide(KindShell, OutcomeAllow, nil)
		}
		ok, err := remote.SendRequest(request.Type, request.WantReply, request.Payload)
		c.reply(request, ok && err == nil)
	case "subsystem":
		var subsystem struct{ Name string }
		if ssh.Unmarshal(request.Payload, &subsystem) != nil || subsystem.Name != "sftp" {
			c.decide(KindRequest, OutcomeDeny, because(CodeRequest, "request refused: subsystem"))
			c.reply(request, false)
			return
		}
		c.decide(KindSFTP, OutcomeAllow, nil)
		ok, err := remote.SendRequest(request.Type, request.WantReply, request.Payload)
		c.reply(request, ok && err == nil)
	default:
		// x11-req, auth-agent-req@openssh.com and anything unknown.
		c.decide(KindRequest, OutcomeDeny, because(CodeRequest, "request refused: "+request.Type))
		c.reply(request, false)
	}
}

func (c *sshConn) reply(request *ssh.Request, ok bool) {
	if request.WantReply {
		_ = request.Reply(ok, nil) // the channel went away: nothing to answer
	}
}

// refuse answers a session that cannot be relayed the way ssh itself would: the reason on standard error and exit status 255.
func (c *sshConn) refuse(newChannel ssh.NewChannel, reason string) {
	channel, requests, err := newChannel.Accept()
	if err != nil {
		return
	}
	go func() {
		for request := range requests {
			c.reply(request, request.Type == "shell" || request.Type == "exec" || request.Type == "pty-req" || request.Type == "env")
			if request.Type == "shell" || request.Type == "exec" {
				fmt.Fprintf(channel.Stderr(), "egzo: %s\r\n", strings.TrimSpace(reason))
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{255})) // the channel closes next either way
				_ = channel.Close()                                                                         // best effort: a failed close changes nothing
				return
			}
		}
	}()
}
