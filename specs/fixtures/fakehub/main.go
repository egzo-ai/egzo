// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// fakehub is a small hub for the specs: core's real hub side of the link protocol, over TLS with a certificate of its own, and a
// plain control API on loopback where a spec plays the operator and the hub that asks.
//
//	fakehub -link 0.0.0.0:0 -control 127.0.0.1:0 -host 172.17.0.1 -ca /path/to/ca.pem
//
// It prints the two addresses on its first line of output, as `link=ADDR control=ADDR`.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/hublink"
)

// Release is the egzo release the fake hub says it runs.
const Release = "0.0.0-fakehub"

type registration struct {
	Project   string
	Key       string
	Host      string
	Release   string // the egzo the link said it runs
	Templates []string
	// Features is what the link said it supports, and Off what is off between it and the hub this fake plays.
	Features    []string
	Off         []hublink.FeatureOff
	State       string
	Owner       string
	ID          string
	Connections int
	Online      bool
	// Refused is why its latest connection was refused at the handshake, and by whom: "hub" or "link". A connection held clears it.
	Refused, RefusedBy string

	peer  *hublink.Peer
	feeds map[string][]json.RawMessage
	after int // the sequence number of the last event of the events feed; -1 before the first
}

type hub struct {
	origin  string
	preview string // the address template it gives a link

	mu    sync.Mutex
	regs  map[string]*registration // by key
	gone  []string                 // the projects that asked to be forgotten
	codes map[string]string        // the link codes that are good, and who made them
	count int
	dials int // the proofs it took

	// what it plays: the protocol it says it speaks, whether it takes a link of any protocol (to see the link refuse it), and its release
	protocol int
	lenient  bool
	release  string
	features []string // nil: this egzo's
}

// hubFeatures is what the hub it plays supports.
func (h *hub) hubFeatures() []string {
	if h.features == nil {
		return hublink.Features
	}
	return h.features
}

// greeter is the hub side of the handshake, as the hub plays it now.
func (h *hub) greeter() hublink.Greeter {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := hublink.Greeter{Hub: h.origin, Protocol: h.protocol, Features: h.features}
	if h.lenient {
		g.Supports = func(int) bool { return true }
	}
	return g
}

func (h *hub) verdict(r *registration) hublink.Verdict {
	verdict := hublink.Verdict{State: r.State, Project: r.ID, Owner: r.Owner}
	if r.State == hublink.StateApproved {
		verdict.Preview, verdict.Release = h.preview, h.release // the release and the features go to an approved link only
		verdict.Features = h.hubFeatures()
	}
	return verdict
}

func (h *hub) link(w http.ResponseWriter, r *http.Request) {
	session, err := hublink.Accept(w, r)
	if err != nil {
		return
	}
	defer func() { _ = session.Close() }() // done with it: a failed close changes nothing
	peer, err := h.greeter().Handshake(r.Context(), session)
	var refusal *hublink.Refusal
	if errors.As(err, &refusal) && refusal.Proved {
		h.mu.Lock()
		if reg := h.regs[hex.EncodeToString(refusal.Hello.Key)]; reg != nil {
			reg.Refused, reg.RefusedBy, reg.Release = refusal.Reason, "hub", refusal.Hello.Release
			if refusal.ByLink {
				reg.RefusedBy = "link"
			}
		}
		h.mu.Unlock()
	}
	if err != nil {
		log.Printf("handshake: %v", err)
		return
	}
	key := hex.EncodeToString(peer.Hello.Key)
	h.mu.Lock()
	h.dials++
	reg := h.regs[key]
	if reg == nil {
		owner, good := h.codes[peer.Code]
		if !good {
			_ = peer.Send(hublink.Verdict{State: hublink.StateUnregistered})
			h.mu.Unlock()
			_ = peer.Finish()
			return
		}
		delete(h.codes, peer.Code)
		reg = &registration{Project: peer.Hello.Project, Key: key, State: hublink.StateApproved, Owner: owner, ID: "p-" + key[:8], feeds: map[string][]json.RawMessage{}, after: -1}
		h.regs[key] = reg
	}
	reg.Host, reg.Release, reg.Templates, reg.Connections = peer.Hello.Host, peer.Hello.Release, peer.Hello.Templates, reg.Connections+1
	reg.Features, reg.Off = hublink.CleanFeatures(peer.Hello.Features), peer.FeaturesOff()
	if reg.Off == nil {
		reg.Off = []hublink.FeatureOff{}
	}
	reg.Refused, reg.RefusedBy = "", ""
	verdict := h.verdict(reg)
	if reg.State != hublink.StateApproved {
		_ = peer.Send(verdict)
		h.mu.Unlock()
		_ = peer.Finish()
		return
	}
	reg.peer, reg.Online = peer, true
	// Send under h.mu, as a preview change does: whichever runs first, the later verdict is the one the link ends with.
	if err := peer.Send(verdict); err != nil {
		if reg.peer == peer {
			reg.peer, reg.Online = nil, false
		}
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if reg.peer == peer {
			reg.peer, reg.Online = nil, false
		}
		h.mu.Unlock()
	}()
	record := func(feed string, item any) {
		data, _ := json.Marshal(item)
		h.mu.Lock()
		defer h.mu.Unlock()
		reg.feeds[feed] = append(reg.feeds[feed], data)
	}
	_ = peer.Run(r.Context(), hublink.Handlers{
		Project: func(u hublink.ProjectUpdate) { record(hublink.FeedProject, u) },
		Status:  func(s hublink.StatusLine) { record(hublink.FeedStatus, s) },
		Audit:   func(e hublink.AuditEvent) { record(hublink.FeedAudit, e) },
		Events: func(e hublink.Event) {
			if e.Type != "start" {
				record(hublink.FeedEvents, e)
			}
			h.mu.Lock()
			reg.after = e.Seq // in order; smaller after a log that began again
			h.mu.Unlock()
		},
		After: func() (int, error) { // where the events feed resumes: past the last event this hub has
			h.mu.Lock()
			defer h.mu.Unlock()
			return reg.after, nil
		},
		Unlink: func() hublink.Verdict {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.regs[key] != reg || reg.State != hublink.StateApproved {
				return h.verdict(reg)
			}
			delete(h.regs, key)
			h.gone = append(h.gone, reg.Project)
			return hublink.Verdict{State: hublink.StateUnlinked}
		},
	})
}

// find is the newest registration of a project's name.
func (h *hub) find(project string) *registration {
	h.mu.Lock()
	defer h.mu.Unlock()
	var found *registration
	for _, r := range h.regs {
		if r.Project == project && (found == nil || r.Connections > 0 && found.peer == nil) {
			found = r
		}
	}
	return found
}

func answer(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type verbRequest struct {
	Project, Verb, Template, Name, Actor, Agent, Container, Input string
	Workspace, Instance                                           string                    // files
	Subject, Text, Key, Message, Outcome                          string                    // send, resolve, undelivered
	Job, Request, DeniedReason                                    string                    // approve_job, deny_job
	Interrupt                                                     bool                      // send
	StarterName, Task                                             string                    // spawn
	Unattended, AHP                                               bool                      // spawn
	GitName, GitEmail                                             string                    // spawn
	GitCoAuthor                                                   bool                      // spawn
	Reuse                                                         bool                      // spawn
	KeepData                                                      bool                      // remove
	ReadOnly                                                      bool                      // ahp
	People                                                        map[string]hublink.Person // people
	Tail, Limit, Port                                             int
	Seconds                                                       float64
	HalfClose                                                     bool // forward: end the input, then read the answer
	// Raw asks the verb as it is, whatever the features in use: to see the link refuse what it does not offer.
	Raw bool
}

func (h *hub) verb(ctx context.Context, peer *hublink.Peer, q verbRequest) (any, []string, error) {
	var steps []string
	progress := func(step string) { steps = append(steps, step) }
	if q.Raw {
		return nil, steps, peer.Ask(ctx, q.Verb)
	}
	switch q.Verb {
	case hublink.VerbProject:
		result, err := peer.Project(ctx)
		return result, steps, err
	case hublink.VerbPublished:
		result, err := peer.Published(ctx)
		return result, steps, err
	case hublink.VerbSpawn:
		result, err := peer.Spawn(ctx, hublink.SpawnRequest{Template: q.Template, Name: q.Name, Actor: q.Actor, StarterName: q.StarterName, Task: q.Task,
			Unattended: q.Unattended, AHP: q.AHP, GitName: q.GitName, GitEmail: q.GitEmail, GitCoAuthor: q.GitCoAuthor, Reuse: q.Reuse}, progress)
		return result, steps, err
	case hublink.VerbPeople:
		return nil, steps, peer.People(ctx, q.People)
	case hublink.VerbStart:
		return nil, steps, peer.Start(ctx, q.Agent)
	case hublink.VerbStop:
		return nil, steps, peer.Stop(ctx, q.Agent)
	case hublink.VerbRemove:
		return nil, steps, peer.Remove(ctx, q.Agent, q.KeepData, progress)
	case hublink.VerbRemoved:
		result, err := peer.Removed(ctx)
		return result, steps, err
	case hublink.VerbPrune:
		return nil, steps, peer.Prune(ctx, q.Name, progress)
	case hublink.VerbEvents:
		result, err := peer.Events(ctx, q.Agent, q.Limit)
		return result, steps, err
	case hublink.VerbLogs:
		result, err := peer.Logs(ctx, q.Container, q.Tail)
		return result, steps, err
	case hublink.VerbSpec:
		result, err := peer.Spec(ctx)
		return string(result), steps, err
	case hublink.VerbServices:
		result, err := peer.Services(ctx)
		return result, steps, err
	case hublink.VerbForward:
		conn, err := peer.DialPort(ctx, q.Agent, q.Port)
		if err != nil {
			return nil, steps, err
		}
		defer func() { _ = conn.Close() }() // done with it: a failed close changes nothing
		if _, err := io.WriteString(conn, q.Input); err != nil {
			return nil, steps, err
		}
		if q.HalfClose {
			if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
				return nil, steps, err
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Duration(q.Seconds * float64(time.Second))))
		var out bytes.Buffer
		_, _ = io.Copy(&out, conn)
		return out.String(), steps, nil
	case hublink.VerbSend:
		result, err := peer.SendMessage(ctx, q.Agent, q.Actor, q.Subject, q.Text, q.Key, q.Interrupt)
		return result, steps, err
	case hublink.VerbResolve:
		result, err := peer.Resolve(ctx, q.Message, q.Actor, q.Text, q.Outcome, q.Key)
		return result, steps, err
	case hublink.VerbUndelivered:
		return nil, steps, peer.Undelivered(ctx, q.Message, q.Text)
	case hublink.VerbWorkspaces:
		result, err := peer.Workspaces(ctx)
		return result, steps, err
	case hublink.VerbResources:
		result, err := peer.Resources(ctx)
		return result, steps, err
	case hublink.VerbApproveJob:
		return nil, steps, peer.ApproveJob(ctx, q.Job, q.Request, q.Actor)
	case hublink.VerbDenyJob:
		return nil, steps, peer.DenyJob(ctx, q.Job, q.Request, q.Actor, q.DeniedReason)
	case hublink.VerbKillJob:
		return nil, steps, peer.KillJob(ctx, q.Job, q.Request, q.Actor)
	case hublink.VerbFiles:
		conn, err := peer.DialFiles(ctx, q.Workspace, q.Instance)
		if err != nil {
			return nil, steps, err
		}
		defer func() { _ = conn.Close() }() // done with it: a failed close changes nothing
		if _, err := io.WriteString(conn, q.Input); err != nil {
			return nil, steps, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Duration(q.Seconds * float64(time.Second))))
		var out bytes.Buffer
		_, _ = io.Copy(&out, conn)
		return out.String(), steps, nil
	case hublink.VerbAHP:
		// Input is lines of JSON for the agent's AHP server, sent one at a time a second apart; the answer is every line that came back
		// within Seconds.
		conn, err := peer.DialAHP(ctx, q.Agent, q.ReadOnly)
		if err != nil {
			return nil, steps, err
		}
		defer func() { _ = conn.Close() }() // done with it: a failed close changes nothing
		go func() {
			for _, line := range strings.Split(strings.TrimSpace(q.Input), "\n") {
				if line == "" {
					continue
				}
				if _, err := io.WriteString(conn, line+"\n"); err != nil {
					return
				}
				time.Sleep(time.Second)
			}
		}()
		_ = conn.SetReadDeadline(time.Now().Add(time.Duration(q.Seconds * float64(time.Second))))
		var out bytes.Buffer
		_, _ = io.Copy(&out, conn)
		return out.String(), steps, nil
	case hublink.VerbAttach:
		var out bytes.Buffer
		input, writer := io.Pipe()
		attached, cancel := context.WithTimeout(ctx, time.Duration(q.Seconds*float64(time.Second)))
		defer cancel()
		go func() { _, _ = writer.Write([]byte(q.Input)); <-attached.Done(); _ = writer.Close() }()
		err := peer.Attach(attached, q.Agent, hublink.Terminal{In: input, Out: &out, Size: hublink.Size{Cols: 80, Rows: 24}})
		return out.String(), steps, err
	}
	return nil, steps, peer.Ask(ctx, q.Verb) // a verb the protocol does not have
}

func (h *hub) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /registrations", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		list := []*registration{}
		for _, reg := range h.regs {
			list = append(list, reg)
		}
		answer(w, map[string]any{"registrations": list, "forgotten": h.gone, "codes": len(h.codes), "dials": h.dials})
	})
	mux.HandleFunc("POST /code", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Owner string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.count++
		code := fmt.Sprintf("egzo-link-spec%04d", h.count)
		h.codes[code] = q.Owner
		answer(w, code)
	})
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Project, Message string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		reg := h.find(q.Project)
		if reg == nil {
			http.Error(w, "no such registration", http.StatusNotFound)
			return
		}
		h.mu.Lock()
		reg.State = hublink.StateRevoked
		peer, verdict := reg.peer, h.verdict(reg)
		verdict.Message = q.Message
		if peer != nil {
			_ = peer.Send(verdict)
		}
		h.mu.Unlock()
		if peer != nil {
			go func() { _ = peer.Finish() }() // let the verdict leave before the session is closed, as the real hub does
		}
		answer(w, reg)
	})
	mux.HandleFunc("POST /forget", func(w http.ResponseWriter, r *http.Request) {
		reg := h.find(r.URL.Query().Get("project"))
		h.mu.Lock()
		defer h.mu.Unlock()
		if reg != nil {
			delete(h.regs, reg.Key)
		}
	})
	mux.HandleFunc("POST /verb", func(w http.ResponseWriter, r *http.Request) {
		var q verbRequest
		_ = json.NewDecoder(r.Body).Decode(&q)
		reg := h.find(q.Project)
		h.mu.Lock()
		var peer *hublink.Peer
		if reg != nil {
			peer = reg.peer
		}
		h.mu.Unlock()
		if peer == nil {
			answer(w, map[string]any{"error": "not connected"})
			return
		}
		limit := 20 * time.Second
		if q.Verb == hublink.VerbSpawn || q.Verb == hublink.VerbRemove || q.Verb == hublink.VerbPrune {
			limit = 2 * time.Minute
		}
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		defer cancel()
		result, steps, err := h.verb(ctx, peer, q)
		out := map[string]any{"result": result, "steps": steps}
		if err != nil {
			out["error"] = err.Error()
		}
		answer(w, out)
	})
	mux.HandleFunc("GET /feed", func(w http.ResponseWriter, r *http.Request) {
		reg := h.find(r.URL.Query().Get("project"))
		items := []json.RawMessage{}
		if reg != nil {
			h.mu.Lock()
			items = append(items, reg.feeds[r.URL.Query().Get("feed")]...)
			h.mu.Unlock()
		}
		answer(w, items)
	})
	mux.HandleFunc("POST /pretend", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Protocol int
			Lenient  bool
			Release  string
			Features []string // nil: this egzo's
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.protocol, h.lenient, h.features = q.Protocol, q.Lenient, q.Features
		if q.Release != "" {
			h.release = q.Release
		}
	})
	mux.HandleFunc("POST /preview", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Template string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		h.mu.Lock()
		h.preview = q.Template
		// A test shortcut standing in for a hub restart: the real hub sets the preview template at startup, so the link sees a new one
		// through its reconnect and the same record/handTemplate path (internal/link/link.go:487-496). Tell the approved links now so
		// their verdict has the new template without a drop. Sending under h.mu orders this against a handshake or a revoke.
		for _, reg := range h.regs {
			if reg.State == hublink.StateApproved && reg.peer != nil {
				_ = reg.peer.Send(h.verdict(reg))
			}
		}
		h.mu.Unlock()
	})
	mux.HandleFunc("POST /drop", func(w http.ResponseWriter, r *http.Request) {
		reg := h.find(r.URL.Query().Get("project"))
		h.mu.Lock()
		defer h.mu.Unlock()
		if reg != nil && reg.peer != nil {
			_ = reg.peer.Close() // best effort: a failed close changes nothing
		}
	})
	return mux
}

func certificate(host, caPath string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "egzo fake hub"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func main() {
	linkAddress := flag.String("link", "0.0.0.0:0", "")
	controlAddress := flag.String("control", "127.0.0.1:0", "")
	host := flag.String("host", "", "the address links reach this hub at")
	caPath := flag.String("ca", "", "where to write the CA")
	flag.Parse()

	cert, err := certificate(*host, *caPath)
	if err != nil {
		log.Fatal(err)
	}
	links, err := tls.Listen("tcp", *linkAddress, &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		log.Fatal(err)
	}
	control, err := net.Listen("tcp", *controlAddress)
	if err != nil {
		log.Fatal(err)
	}
	port := links.Addr().(*net.TCPAddr).Port
	h := &hub{origin: fmt.Sprintf("https://%s:%d", *host, port), regs: map[string]*registration{}, codes: map[string]string{}, release: Release}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+hublink.Path, h.link)
	go func() { log.Fatal(http.Serve(links, mux)) }()
	fmt.Printf("link=%s control=%s\n", strings.TrimPrefix(h.origin, "https://"), control.Addr())
	log.Fatal(http.Serve(control, h.control()))
}
