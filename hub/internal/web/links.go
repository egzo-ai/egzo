// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package web

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/hub"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

const (
	// maxHandshakes is how many links may be proving their key at once. Anyone who reaches the endpoint may try, and until the proof is
	// done nothing says who they are.
	maxHandshakes = 64
	// handshakeLimit is how long a link gets to open its control stream and prove its key: three lines. A link asks its engine what to
	// say before it dials.
	handshakeLimit = 10 * time.Second
	// strangerFinishGrace is how long an unknown key or a bad code gets to hang up after hearing it is not registered. It is short:
	// anyone can present a fresh key without a code, and while it waits it keeps its address's handshake slot.
	strangerFinishGrace = 250 * time.Millisecond
)

// gatedLink is a link's connection as the handler counts it: it keeps the handshake limits until the link is approved or gone, and
// counts a turned-away stranger as a failure before the short wait for it to hang up.
type gatedLink struct {
	*hublink.Peer
	release  func()
	failed   func() bool
	stranger bool
	logged   bool
}

func (c *gatedLink) Send(v hublink.Verdict) error {
	if v.State == hublink.StateApproved {
		c.release()
	} else if v.State == hublink.StateUnregistered {
		c.stranger = true
	}
	return c.Peer.Send(v)
}

func (c *gatedLink) Finish() error {
	if c.stranger {
		c.logged = c.failed()
		err := c.Peer.FinishWithin(strangerFinishGrace)
		c.release()
		return err
	}
	err := c.Peer.Finish()
	c.release()
	return err
}

func (c *gatedLink) Close() error {
	c.release()
	return c.Peer.Close()
}

// link takes one link's connection: its WebSocket, its proof, and then the hub holds it until it ends. A proof that does not verify is
// refused here, so that what reaches the hub is a key somebody holds. All that a stranger can reach is this, so what one address may
// try is limited (gate.go); a project that is registered and connected counts for nothing.
func (s *Server) link(w http.ResponseWriter, r *http.Request) {
	client := s.urls.ClientIP(r)
	if !s.gate.enter(client) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many attempts from this address: try again", http.StatusTooManyRequests)
		return
	}
	var left sync.Once
	leave := func() { left.Do(func() { s.gate.leave(client) }) }
	defer leave()
	select {
	case s.greeted <- struct{}{}:
	default:
		http.Error(w, "too many links are connecting: try again", http.StatusServiceUnavailable)
		return
	}
	var once sync.Once
	proved := func() { once.Do(func() { <-s.greeted }) }
	defer proved()
	session, err := hublink.Accept(w, r)
	if err != nil {
		return // Accept has answered: a 426 to what is not a WebSocket
	}
	defer func() { _ = session.Close() }() // done with it: a failed close changes nothing
	proving, cancel := context.WithTimeout(context.Background(), handshakeLimit)
	defer cancel()
	peer, err := hublink.Handshake(proving, session, s.opts.LinkURL)
	var refusal *hublink.Refusal
	if errors.As(err, &refusal) && refusal.Proved {
		// a project of another egzo: the hub lists it with the reason, and it counts for nothing against its address
		if s.hub.Refused(proving, refusal.Hello, refusal.Reason, refusal.ByLink) == nil {
			return
		}
	}
	if err != nil {
		if s.gate.failed(client) {
			s.log.Warn("a link was refused: does its hub: say "+s.opts.LinkURL+"?", "err", err, "from", client)
		}
		return
	}
	var released sync.Once
	release := func() { released.Do(func() { proved(); leave() }) }
	conn := &gatedLink{Peer: peer, release: release, failed: func() bool { return s.gate.failed(client) }}
	defer release()
	// the connection is hijacked, and r.Context() knows nothing of its end: Run does
	err = s.hub.Link(s.clientContext(context.Background(), r), peer.Hello, peer.Code, conn)
	switch {
	case errors.Is(err, hub.ErrUnregistered), errors.Is(err, hub.ErrBadCode):
		if conn.logged {
			s.log.Info("a link that is not registered was turned away", "err", err, "from", client)
		}
	case errors.Is(err, hub.ErrBadHello):
		if s.gate.failed(client) {
			s.log.Info("a link that is not registered was turned away", "err", err, "from", client)
		}
	case err != nil && !errors.Is(err, context.Canceled):
		s.log.Debug("a link went away", "project", peer.Hello.Project, "err", err)
	}
}

// unlinkProject is an owner's destroy: the hub forgets the project, which keeps running on its machine.
func (s *Server) unlinkProject(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.Unlink(r.Context(), user, r.PathValue("project")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// linkJSON is a registration, for an operator.
type linkJSON struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Host         string           `json:"host"`
	Release      string           `json:"release"`
	Templates    []string         `json:"templates"`
	State        string           `json:"state"`           // approved or revoked
	Owner        *actorJSON       `json:"owner,omitempty"` // who connected it
	Owners       []actorJSON      `json:"owners"`          // who can answer for it now: none on an approved project is for the operators to deal with
	Message      string           `json:"message,omitempty"`
	CreatedAt    time.Time        `json:"createdAt"`
	OfflineSince *time.Time       `json:"offlineSince"`
	Refused      *refusalJSON     `json:"refused,omitempty"`
	FeaturesOff  []featureOffJSON `json:"featuresOff"`
	Features     []string         `json:"features"`
}

// featureOffJSON is a feature one side has and the other lacks: the side that lacks it, hub or link, and why.
type featureOffJSON struct {
	Feature string `json:"feature"`
	Side    string `json:"side"`
	Reason  string `json:"reason"`
}

func featuresOffOf(off []hublink.FeatureOff) []featureOffJSON {
	out := make([]featureOffJSON, 0, len(off))
	for _, o := range off {
		out = append(out, featureOffJSON{Feature: o.Feature, Side: o.Side, Reason: o.Reason})
	}
	return out
}

// refusalJSON is why a project's latest connection was refused at the handshake: by "hub" or by "link", and the link's protocol.
type refusalJSON struct {
	Reason   string    `json:"reason"`
	By       string    `json:"by"`
	Protocol int       `json:"protocol"`
	At       time.Time `json:"at"`
}

func refusalOf(r *hub.Refusal) *refusalJSON {
	if r == nil {
		return nil
	}
	by := "hub"
	if r.ByLink {
		by = "link"
	}
	return &refusalJSON{Reason: r.Reason, By: by, Protocol: r.Protocol, At: r.At}
}

func (n *namer) link(v hub.LinkView) linkJSON {
	r := v.Registration
	j := linkJSON{ID: r.ID, Name: r.Name, Host: r.Host, Release: r.Release, Templates: r.Templates, State: r.State, Owners: []actorJSON{}, Message: r.Message,
		CreatedAt: r.Created, OfflineSince: offlineOf(r.Offline), Refused: refusalOf(v.Refused), FeaturesOff: featuresOffOf(v.FeaturesOff), Features: v.Features}
	if j.Templates == nil {
		j.Templates = []string{}
	}
	if r.Owner != "" {
		owner := n.ref("", rbac.Actor(r.Owner))
		j.Owner = &owner
	}
	for _, id := range v.Owners {
		j.Owners = append(j.Owners, n.ref("", rbac.Actor(id)))
	}
	return j
}

func (s *Server) listLinks(w http.ResponseWriter, r *http.Request, user store.User) {
	views, err := s.hub.Links(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	rows := make([]linkJSON, 0, len(views))
	for _, v := range views {
		rows = append(rows, n.link(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": rows})
}

// linkCodeJSON is a link code as it is listed: the code itself is shown when it is made, and never again.
type linkCodeJSON struct {
	ID        string    `json:"id"`
	CreatedBy actorJSON `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (s *Server) createLinkCode(w http.ResponseWriter, r *http.Request, user store.User) {
	made, code, err := s.hub.CreateLinkCode(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": made.ID, "code": code, "expiresAt": made.Expires, "hub": s.opts.LinkURL})
}

func (s *Server) listLinkCodes(w http.ResponseWriter, r *http.Request, user store.User) {
	views, err := s.hub.LinkCodes(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	n := s.namer(r.Context())
	rows := make([]linkCodeJSON, 0, len(views))
	for _, v := range views {
		rows = append(rows, linkCodeJSON{ID: v.ID, CreatedBy: n.ref("", rbac.Actor(v.CreatedBy)), CreatedAt: v.Created, ExpiresAt: v.Expires})
	}
	writeJSON(w, http.StatusOK, map[string]any{"codes": rows})
}

// linkCodeProject says which project a code registered, for the page that waits for it.
func (s *Server) linkCodeProject(w http.ResponseWriter, r *http.Request, user store.User) {
	project, err := s.hub.LinkCodeProject(r.Context(), user, r.PathValue("id"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"project": project})
}

func (s *Server) cancelLinkCode(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.CancelLinkCode(r.Context(), user, r.PathValue("id")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) revokeLink(w http.ResponseWriter, r *http.Request, user store.User) {
	var body struct {
		Message string `json:"message"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.hub.Revoke(r.Context(), user, r.PathValue("id"), body.Message); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) forgetLink(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.Forget(r.Context(), user, r.PathValue("id")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
