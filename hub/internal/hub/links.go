// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
	corenames "github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/termsafe"
	"github.com/egzo-ai/egzo/internal/version"
)

// A project is a registration: a person with quota makes a link code, and a link dials the hub, proves a key and presents the code. The key is how
// the hub knows it from then on. A link with neither a known key nor a good code hears that it is unregistered and is closed, and leaves
// nothing behind: the hub stores nothing for a stranger, and holds no connection. What an approved link says is untrusted too: it speaks
// for itself only, in names, sizes and rates the hub bounds (clean.go).

// OfflineError is returned for what needs a project whose link is not connected.
type OfflineError struct{ Since time.Time }

func (e OfflineError) Error() string {
	if e.Since.IsZero() {
		return "the project is offline"
	}
	return "the project is offline since " + e.Since.Format(time.RFC3339)
}

// ErrBadHello is returned for a link whose name the hub would not show.
var ErrBadHello = errors.New("the link does not name a project egzo could make")

// ErrUnregistered is returned for a link the hub does not know, which presented no code. ErrBadCode is the same for one whose code is no
// good. The link hears the same from both, and nothing of why a code failed.
var (
	ErrUnregistered = errors.New("the link's key is not registered")
	ErrBadCode      = errors.New("the link's code is no good")
)

// Refusal is why a project's latest connection was refused at the handshake: the hub, or its link, does not support the other's protocol
// (hublink.Supported). It lasts until a connection of the project is held, in memory only: a refused link dials again once a minute.
type Refusal struct {
	Reason   string
	Protocol int  // the link's
	ByLink   bool // the link refused the hub; otherwise the hub refused the link
	At       time.Time
}

// Refused records that the link of a registered project was refused at the handshake, after it proved its key: the project is shown with
// the reason, and the release it said it runs, until one of its connections is held. A key the hub does not know leaves nothing: it is
// ErrUnregistered.
func (h *Hub) Refused(ctx context.Context, hello links.Hello, reason string, byLink bool) error {
	hello = cleanHello(hello)
	reg, err := h.store.RegistrationByKey(ctx, hello.Key)
	if errors.Is(err, store.ErrNotFound) {
		return ErrUnregistered
	}
	if err != nil {
		return err
	}
	if err := h.store.SaidRelease(ctx, reg.ID, hello.Release); err != nil {
		return err
	}
	refusal := Refusal{Reason: word(reason, maxMessage), Protocol: hello.Protocol, ByLink: byLink, At: time.Now()}
	h.mu.Lock()
	_, known := h.refusals[reg.ID]
	h.refusals[reg.ID] = refusal
	h.mu.Unlock()
	if !known { // once, and not at each of its dials
		h.log.Warn("a project's link was refused: the hub and the link do not speak a protocol both support", "project", reg.Name, "host", reg.Host,
			"id", reg.ID, "release", hello.Release, "reason", refusal.Reason)
	}
	return nil
}

// refusal is why a project's latest connection was refused, if it was.
func (h *Hub) refusal(id string) *Refusal {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if r, ok := h.refusals[id]; ok {
		return &r
	}
	return nil
}

// connection is one link, for as long as it stays connected.
type connection struct {
	project string
	link    links.Conn
	hello   links.Hello
	// features is what the hub and the link both have, and off what one has and the other lacks (hublink.Off): the hub asks the link only
	// for what it uses, and shows what is off.
	features []string
	off      []hublink.FeatureOff
	ctx      context.Context
	end      context.CancelFunc // the connection, or the approval it ran under, has ended
	served   atomic.Bool        // published, and not turned away: the link is told approved, and what it pushes is listened to
	// archivesSynced says this connection has begun telling control about inbox archives made while it was away; one try per connection.
	archivesSynced atomic.Bool
	tell           sync.Mutex // one verdict at a time, the last one being the latest decision
	lines          pace
	bytes          pace
}

// uses says whether the hub and the link both have a feature.
func (c *connection) uses(feature string) bool { return hublink.HasFeature(c.features, feature) }

// unsupported is why the hub does not ask for what needs these features, if one of them is not in use: the side that lacks it says
// which to upgrade.
func (c *connection) unsupported(features ...string) error {
	for _, feature := range features {
		if c.uses(feature) {
			continue
		}
		side := hublink.SideHub
		for _, off := range c.off {
			if off.Feature == feature {
				side = off.Side
			}
		}
		return &hublink.Unsupported{Feature: feature, Side: side}
	}
	return nil
}

// gone reports whether nothing can reach the link any more.
func (c *connection) gone() bool {
	select {
	case <-c.link.Closed():
		return true
	case <-c.ctx.Done():
		return true
	default:
		return false
	}
}

// Link takes a link that proved its key. An approved project is held until the connection ends, and a second connection with the same key
// replaces the first: it is the same link, come back before the first was noticed gone. A key the hub does not know registers with a good
// code. Anything else hears where it stands and is closed: nothing but an approved project reaches Run, and a stranger costs one read.
func (h *Hub) Link(ctx context.Context, hello links.Hello, code string, conn links.Conn) error {
	defer func() { _ = conn.Close() }() // done with it: a failed close changes nothing
	hello = cleanHello(hello)
	if !corenames.Project(hello.Project) {
		return ErrBadHello
	}
	reg, err := h.store.RegistrationByKey(ctx, hello.Key)
	if errors.Is(err, store.ErrNotFound) {
		reg, err = h.register(ctx, hello, code)
	}
	if errors.Is(err, ErrUnregistered) || errors.Is(err, ErrBadCode) {
		_ = conn.Send(links.Verdict{State: hublink.StateUnregistered})
		_ = conn.Finish()
		return err
	}
	if err != nil {
		return err
	}
	if reg.State != hublink.StateApproved {
		err := conn.Send(h.verdict(ctx, reg))
		_ = conn.Finish()
		return err
	}
	return h.hold(ctx, reg.ID, hello, conn)
}

// hold serves an approved project until the connection ends.
func (h *Hub) hold(ctx context.Context, id string, hello links.Hello, conn links.Conn) error {
	running, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	c := &connection{project: id, link: conn, hello: hello, ctx: running, end: end,
		features: conn.Features(), off: conn.FeaturesOff()}
	defer h.disconnected(c)
	if err := h.arrived(ctx, c); err != nil {
		return err
	}
	// Read again now the connection is published: a Revoke before this line is seen here, one after it finds the connection.
	reg, err := h.tell(ctx, c)
	if err != nil {
		return err
	}
	if reg.State != hublink.StateApproved {
		c.served.Store(false)
		_ = conn.Finish()
		return nil
	}
	return conn.Run(ctx, h.handlers(c))
}

// register spends a link code on a new key. Two connections of one key may race: the second finds the project the first made, and leaves
// its code unspent.
func (h *Hub) register(ctx context.Context, hello links.Hello, code string) (store.Registration, error) {
	if code == "" {
		return store.Registration{}, ErrUnregistered
	}
	h.codesMu.Lock() // a code is still good or it is spent: nobody asking finds it neither
	reg, err := h.store.RedeemLinkCode(ctx, code, store.Registration{Key: hello.Key, Name: hello.Project, Host: hello.Host, Release: hello.Release, Templates: hello.Templates}, time.Now())
	if err == nil {
		h.spend(reg)
	}
	h.codesMu.Unlock()
	switch {
	case errors.Is(err, store.ErrKeyTaken):
		return h.store.RegistrationByKey(ctx, hello.Key)
	case errors.Is(err, store.ErrOverQuota):
		h.record(ctx, store.AuditEntry{Actor: rbac.Actor(reg.Owner), Action: "project.register", Detail: "refused: the project quota is used up: " + hello.Project + " on " + hello.Host})
		return reg, ErrBadCode
	case errors.Is(err, store.ErrBadCode):
		return reg, ErrBadCode
	case err != nil:
		return reg, err
	}
	h.log.Info("a project registered", "project", reg.Name, "host", reg.Host, "id", reg.ID)
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(reg.Owner), Action: "project.register", Project: reg.ID, Detail: reg.Name + " on " + reg.Host, Allowed: true})
	return reg, nil
}

// arrived publishes a connection and readies what follows it. The followers exist before the link hears it is approved: a feed asks them
// where to begin. Under h.linking, so that the end of the connection before this one cannot undo any of it.
func (h *Hub) arrived(ctx context.Context, c *connection) error {
	h.linking.Lock()
	h.mu.Lock()
	previous := h.conns[c.project]
	h.conns[c.project] = c
	delete(h.refusals, c.project)
	h.mu.Unlock()
	if previous != nil {
		previous.end()
	}
	err := h.store.Connected(ctx, c.project, c.hello.Project, c.hello.Host, c.hello.Release)
	h.people.forget(c.project)
	if err == nil {
		h.feeds.connected(c)
		c.served.Store(true)
	}
	h.linking.Unlock()
	if previous != nil {
		_ = previous.link.Close()
	}
	return err
}

// tell sends the link where its registration stands now, and says what it said. Reading it under the connection's lock makes the last
// verdict sent the latest decision, whatever the order of a link that arrives and a person who revokes it.
func (h *Hub) tell(ctx context.Context, c *connection) (store.Registration, error) {
	c.tell.Lock()
	defer c.tell.Unlock()
	reg, err := h.store.Registration(ctx, c.project)
	if err != nil {
		return reg, err
	}
	v := h.verdict(ctx, reg)
	if !c.uses(hublink.FeaturePreviews) {
		v.Preview = "" // no preview is served of a link without previews, or whose project turned them off
	}
	return reg, c.link.Send(v)
}

func (h *Hub) verdict(ctx context.Context, reg store.Registration) links.Verdict {
	v := links.Verdict{State: reg.State, Project: reg.ID, Message: reg.Message}
	if reg.State == hublink.StateApproved {
		if owner, err := h.store.User(ctx, reg.Owner); err == nil {
			v.Owner = owner.Username
		}
		v.Preview = h.previewTemplate(reg.ID)
		v.Release = version.Version // only an approved link, which proved its key, hears what the hub runs, and what it supports
		v.Features = hublink.Features
	}
	return v
}

// disconnected is the end of a connection. A newer one of the same project leaves things as they are: the check and what it guards are one
// step under h.linking, or a link that came back in between would lose its followers and be marked offline.
func (h *Hub) disconnected(c *connection) {
	c.end()
	_ = c.link.Close()
	h.linking.Lock()
	defer h.linking.Unlock()
	h.mu.Lock()
	current := h.conns[c.project] == c
	if current {
		delete(h.conns, c.project)
	}
	h.mu.Unlock()
	if !current {
		return
	}
	h.feeds.disconnected(c)
	if err := h.store.Disconnected(context.Background(), c.project, time.Now()); err != nil {
		h.log.Warn("record that a link went away", "project", c.project, "err", err)
	}
}

// handlers is what the hub does with what a link pushes. Nothing is listened to once the project is turned away, and a link that pushes
// fast is held back, in bytes as they are read and in lines as they are decoded: its stream fills, and it waits.
func (h *Hub) handlers(c *connection) links.Handlers {
	return links.Handlers{
		Since: func() time.Time { return h.feeds.since(c.project) },
		Project: func(update links.ProjectUpdate) {
			if c.served.Load() {
				c.lines.wait(time.Second / linesPerSecond)
				h.pushed(c, update)
			}
		},
		Status: func(line links.StatusLine) {
			if c.served.Load() {
				c.lines.wait(time.Second / linesPerSecond)
				h.feeds.status(c.project, cleanStatus(line))
				h.endUnexposed(c.project)
			}
		},
		Audit: func(event links.AuditEvent) {
			if c.served.Load() {
				c.lines.wait(time.Second / linesPerSecond)
				h.feeds.handleAudit(c.project, event)
			}
		},
		After: func() (int, error) { return h.eventsAfter(c.project) },
		Events: func(event links.Event) {
			if !c.served.Load() {
				return
			}
			c.lines.wait(time.Second / linesPerSecond)
			event = cleanEvent(event)
			// an event that was not kept holds the feed, and the link waits: going past it would lose it once the cursor moves
			for wait := 100 * time.Millisecond; ; wait = min(2*wait, 5*time.Second) {
				err := h.handleEvent(c.ctx, c.project, event)
				if err == nil {
					return
				}
				h.log.Error("an event was not kept", "project", c.project, "seq", event.Seq, "err", err)
				select {
				case <-time.After(wait):
				case <-c.ctx.Done():
					return
				case <-c.link.Closed():
					return
				}
				if !c.served.Load() {
					return
				}
			}
		},
		Unlink: func() links.Verdict { return h.unlinked(c) },
		Pace:   func(n int) { c.bytes.wait(time.Duration(n) * time.Second / bytesPerSecond) },
	}
}

// heldProject is what a link last pushed, which is what the pages show: they ask the link nothing.
type heldProject struct {
	project links.Project
	known   bool
}

// pushed keeps a project as its link says it is now.
func (h *Hub) pushed(c *connection, update links.ProjectUpdate) {
	project := withTemplates(cleanProject(update.Project), update.Published)
	if !c.uses(hublink.FeatureAHPPreview) {
		project.AHP = nil // no Rich UI is offered of a link that does not have it
	}
	h.mu.Lock()
	served := c.served.Load()
	if served { // under the lock: what forgets a project stops listening first, and deletes this under the same lock
		h.held[c.project] = &heldProject{project: project, known: true}
	}
	h.mu.Unlock()
	if served {
		h.seeAgents(c.project, project)
		h.spawned(c.project, project)
		if c.archivesSynced.CompareAndSwap(false, true) {
			go h.syncPendingArchives(c.project)
		}
	}
	go h.tellPeople(c.project) // its agents, and so who started them, may have changed
}

// unlinked is a link asking to be forgotten: a project is unlinked from its own file. Only an approved project can ask: one that was revoked
// in the meantime keeps its record, and that is what the link hears.
func (h *Hub) unlinked(c *connection) links.Verdict {
	ctx := context.Background()
	c.served.Store(false)
	reg, err := h.store.Registration(ctx, c.project)
	if errors.Is(err, store.ErrNotFound) {
		return links.Verdict{State: hublink.StateUnlinked}
	}
	if err == nil {
		err = h.forget(ctx, reg, hublink.StateApproved, "project.unlink", "link")
	}
	if err == nil {
		return links.Verdict{State: hublink.StateUnlinked}
	}
	if !errors.Is(err, store.ErrNotFound) {
		h.log.Warn("forget a project", "project", c.project, "err", err)
	}
	if reg, err = h.store.Registration(ctx, c.project); err != nil {
		return links.Verdict{State: hublink.StateUnlinked}
	}
	return h.verdict(ctx, reg)
}

// forget drops a project that is in state from the database and from memory.
func (h *Hub) forget(ctx context.Context, reg store.Registration, state, action, actor string) error {
	if err := h.store.ForgetProject(ctx, reg.ID, state); err != nil {
		return err
	}
	h.mu.Lock()
	delete(h.held, reg.ID)
	delete(h.refusals, reg.ID)
	h.mu.Unlock()
	h.feeds.forget(reg.ID)
	h.forgetTasks(reg.ID)
	h.record(ctx, store.AuditEntry{Actor: actor, Action: action, Project: reg.ID, Detail: reg.Name + " on " + reg.Host, Allowed: true})
	return nil
}

// --- what a person decides -------------------------------------------------------------------------------------------------------

func (h *Hub) requireOperator(ctx context.Context, user store.User, action, project string) error {
	if user.IsOperator {
		return nil
	}
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: action, Project: project, Detail: "refused: only an operator may do that"})
	return ErrForbidden
}

// RequireOperator refuses whoever is not an operator, and the audit log says so.
func (h *Hub) RequireOperator(ctx context.Context, user store.User, action string) error {
	return h.requireOperator(ctx, user, action, "")
}

// LinkCodeView is a code as it is listed, without the code.
type LinkCodeView struct {
	store.LinkCode
	CreatorName string
}

// CreateLinkCode makes a code that lets one project register, owned by whoever made it. What it returns is the only time the code is seen.
// Whoever has room in their project quota may, and an operator is not held to one. The code is checked again when it is spent.
func (h *Hub) CreateLinkCode(ctx context.Context, user store.User) (store.LinkCode, string, error) {
	if !user.IsOperator {
		have, err := h.store.ConnectedProjects(ctx, user.ID)
		if err != nil {
			return store.LinkCode{}, "", err
		}
		if have >= user.ProjectQuota {
			h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "linkcode.create", Detail: fmt.Sprintf("refused: %d of %d projects", have, user.ProjectQuota)})
			return store.LinkCode{}, "", ErrOverQuota
		}
	}
	made, code, err := h.store.CreateLinkCode(ctx, user.ID, time.Now())
	if err != nil {
		return store.LinkCode{}, "", err
	}
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "linkcode.create", Detail: made.ID, Allowed: true})
	return made, code, nil
}

// only is the user a list or a change is limited to: an operator sees everyone's, a person their own.
func only(user store.User) string {
	if user.IsOperator {
		return ""
	}
	return user.ID
}

// LinkCodes lists the codes that are still good: an operator's list has everyone's, a person's has their own.
func (h *Hub) LinkCodes(ctx context.Context, user store.User) ([]LinkCodeView, error) {
	codes, err := h.store.LinkCodes(ctx, only(user), time.Now())
	if err != nil {
		return nil, err
	}
	views := make([]LinkCodeView, 0, len(codes))
	for _, code := range codes {
		view := LinkCodeView{LinkCode: code}
		if creator, err := h.store.User(ctx, code.CreatedBy); err == nil {
			view.CreatorName = creator.Username
		}
		views = append(views, view)
	}
	return views, nil
}

// spentCode is a link code that registered a project: who made it, and until when it is remembered.
type spentCode struct {
	project, owner string
	until          time.Time
}

// spend remembers which project a code registered, as long as a code lives: whoever made it may be waiting for that project. It is not worth
// a place in the database. Under h.codesMu.
func (h *Hub) spend(reg store.Registration) {
	h.forgetSpent()
	if h.spent == nil {
		h.spent = map[string]spentCode{}
	}
	h.spent[reg.Code] = spentCode{project: reg.ID, owner: reg.Owner, until: time.Now().Add(store.LinkCodeLife)}
}

// forgetSpent drops the used codes that were remembered long enough. Under h.codesMu.
func (h *Hub) forgetSpent() {
	now := time.Now()
	maps.DeleteFunc(h.spent, func(_ string, s spentCode) bool { return !now.Before(s.until) })
}

// LinkCodeProject is the project a code registered, or "" while the code is still good: one's own code, or anyone's for an operator. A code
// that expired or was cancelled is not found.
func (h *Hub) LinkCodeProject(ctx context.Context, user store.User, id string) (string, error) {
	h.codesMu.Lock()
	defer h.codesMu.Unlock()
	h.forgetSpent()
	if s, ok := h.spent[id]; ok && (user.IsOperator || s.owner == user.ID) {
		return s.project, nil
	}
	codes, err := h.store.LinkCodes(ctx, only(user), time.Now())
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(codes, func(c store.LinkCode) bool { return c.ID == id }) {
		return "", ErrNotFound
	}
	return "", nil
}

// CancelLinkCode takes a code back before it is used: one's own, or anyone's for an operator.
func (h *Hub) CancelLinkCode(ctx context.Context, user store.User, id string) error {
	if err := h.store.CancelLinkCode(ctx, id, only(user)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "linkcode.cancel", Detail: id, Allowed: true})
	return nil
}

// Unlink is what an owner's destroy is: the hub forgets the project, what runs over its link ends, and the link hears that it is not
// registered, which stops it dialing. The project keeps running on its machine, until somebody runs `egzo project down` there; the hub never
// does. A new code brings it back, as a new project with no roles.
func (h *Hub) Unlink(ctx context.Context, user store.User, id string) error {
	if err := h.require(ctx, user, id, rbac.Unlink, "project.unlink"); err != nil {
		return err
	}
	reg, err := h.store.Registration(ctx, id)
	if err != nil {
		return err
	}
	c := h.connected(id)
	if c != nil {
		c.served.Store(false)
	}
	if err := h.forget(ctx, reg, hublink.StateApproved, "project.unlink", rbac.Actor(user.ID)); errors.Is(err, store.ErrNotFound) {
		return ErrNotFound // revoked or unlinked in between: that dealt with the connection
	} else if err != nil {
		return err
	}
	if c != nil {
		c.tell.Lock()
		err := c.link.Send(links.Verdict{State: hublink.StateUnregistered})
		c.tell.Unlock()
		if err != nil {
			h.log.Warn("tell a link it was unlinked", "project", id, "err", err)
		}
		c.end()
		go func() { _ = c.link.Finish() }() // the connection is closed either way: a failed close changes nothing
	}
	return nil
}

// Revoke takes a project off the hub: it is gone from its pages, what runs over its link ends, and its link is refused from now on. The
// project keeps running on its machine. Only an operator may.
func (h *Hub) Revoke(ctx context.Context, user store.User, id, why string) error {
	if err := h.requireOperator(ctx, user, "project.revoke", id); err != nil {
		return err
	}
	reg, err := h.store.Revoke(ctx, id, termsafe.Truncate(termsafe.Line(why), maxMessage))
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	h.record(ctx, store.AuditEntry{Actor: rbac.Actor(user.ID), Action: "project.revoke", Project: reg.ID, Detail: reg.Name + " on " + reg.Host, Allowed: true})
	if c := h.connected(reg.ID); c != nil {
		c.served.Store(false)
		if _, err := h.tell(ctx, c); err != nil {
			h.log.Warn("tell a link it was revoked", "project", reg.ID, "err", err)
		}
		c.end()                             // what runs over it ends here, whatever the link does: a terminal, a verb
		go func() { _ = c.link.Finish() }() // the connection is closed either way: a failed close changes nothing
	}
	h.mu.Lock()
	delete(h.held, reg.ID)
	h.mu.Unlock()
	h.feeds.forgetExposed(reg.ID)
	return nil
}

// Forget removes a project that was revoked, for a link that was turned away by mistake: a new code brings it back, as a new project with no
// roles. Only an operator may. One that is linked is revoked first.
func (h *Hub) Forget(ctx context.Context, user store.User, id string) error {
	if err := h.requireOperator(ctx, user, "project.forget", id); err != nil {
		return err
	}
	reg, err := h.store.Registration(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if reg.State != hublink.StateRevoked {
		return ErrNotTurnedAway
	}
	if err := h.forget(ctx, reg, hublink.StateRevoked, "project.forget", rbac.Actor(user.ID)); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// ErrNotTurnedAway is returned for a project that cannot be forgotten as it is.
var ErrNotTurnedAway = errors.New("only a project that was revoked can be forgotten: revoke it first")

// LinkView is a registration as an operator sees it. OwnerName is who connected it, Owners are the people who can answer for it now: an
// approved project with none is left for the operators to deal with.
type LinkView struct {
	store.Registration
	OwnerName string
	Owners    []string
	Refused   *Refusal // why its latest connection was refused, if it was
	// FeaturesOff is what is off between the hub and the project's link, and Features what both have, while it is connected.
	FeaturesOff []hublink.FeatureOff
	Features    []string
}

// Links lists every registration, whatever its state. Only an operator may.
func (h *Hub) Links(ctx context.Context, user store.User) ([]LinkView, error) {
	if err := h.requireOperator(ctx, user, "links.list", ""); err != nil {
		return nil, err
	}
	regs, err := h.store.Registrations(ctx)
	if err != nil {
		return nil, err
	}
	owners, err := h.store.ValidOwners(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]LinkView, 0, len(regs))
	for _, reg := range regs {
		view := LinkView{Registration: reg, Owners: owners[reg.ID], Refused: h.refusal(reg.ID), FeaturesOff: h.featuresOff(reg.ID), Features: h.featuresInUse(reg.ID)}
		if reg.Owner != "" {
			if owner, err := h.store.User(ctx, reg.Owner); err == nil {
				view.OwnerName = owner.Username
			}
		}
		views = append(views, view)
	}
	return views, nil
}

// featuresInUse is what the hub and a project's link both have, while it is connected: nil when it is not.
func (h *Hub) featuresInUse(id string) []string {
	if c := h.connected(id); c != nil {
		if c.features == nil {
			return []string{}
		}
		return c.features
	}
	return nil
}

// featuresOff is what is off between the hub and a project's link, while it is connected: nil when nothing is, or it is not.
func (h *Hub) featuresOff(id string) []hublink.FeatureOff {
	if c := h.connected(id); c != nil {
		return c.off
	}
	return nil
}

func (h *Hub) connected(id string) *connection {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.conns[id]
}

// --- what a link may ask of the hub's time ----------------------------------------------------------------------------------------

const (
	// linesPerSecond is how many lines of its feeds a connection gets through in a second. A proxy's log of 2000 lines reads back in a second.
	linesPerSecond = 5000
	// bytesPerSecond is how many bytes of its feeds a connection gets through in a second: the longest line a link may send. It was worked out,
	// not measured on real traffic: a proxy's whole backlog of lines as long as they get is about one second of it
	// (TestABacklogOfTheProxysLogFitsTheBudget), so it holds back a link that floods, and nothing a project does.
	bytesPerSecond = hublink.MaxLine
)

// pace holds back whoever spends faster than time passes: what it waits in is the feed's own goroutine.
type pace struct {
	mu   sync.Mutex
	next time.Time
}

// wait spends cost of the connection's time. It takes a duration, not a count, so that one pace can be in lines and another in bytes.
func (p *pace) wait(cost time.Duration) {
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now.Add(-time.Second)) {
		p.next = now.Add(-time.Second) // a quiet link has a second's worth to spend at once
	}
	p.next = p.next.Add(cost)
	wait := p.next.Sub(now)
	p.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}
