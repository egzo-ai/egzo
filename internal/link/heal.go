// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/stack"
)

// The link heals relays by itself (#551): an agent that says it opened a local port whose relay does not publish it, in two readings of
// the relays at least healConfirm apart, has its relay connected to local_ports and started, as `project up` would. It never disconnects
// a running relay: that drops the connections open through it, and a misreading would cut working ones. A relay that runs on the network
// and publishes too little is left to `up`, and stays hidden from the hub.

// healConfirm is how far apart two readings that show a relay broken must be: a relay that `up`, a start or a spawn is making is broken
// for a moment, and those hold the project's lock besides.
const healConfirm = 5 * time.Second

// healBackoff is how long the link waits before trying a relay again after a try, by the number of tries: the bind address may be
// missing for a long while, and nothing should try every few seconds or log every try.
func healBackoff(tries int) time.Duration {
	wait := 10 * time.Second
	if tries > 1 {
		wait = 30 * time.Second
	}
	for range tries - 2 {
		wait *= 3
	}
	return min(wait, 5*time.Minute)
}

// relayHealer decides which relays to repair, from the readings it is told of. Its decisions are by instance name.
type relayHealer struct {
	mu    sync.Mutex
	seen  map[string]time.Time // the first reading that showed the relay broken
	tries map[string]healTries
	busy  bool // a repair is under way: no other starts
}

type healTries struct {
	count  int
	next   time.Time
	warned bool
}

func newRelayHealer() *relayHealer {
	return &relayHealer{seen: map[string]time.Time{}, tries: map[string]healTries{}}
}

// note takes a reading made at at, in which broken are the instances whose relay does not publish a port they opened. It returns the
// ones to repair now, and the ones that were tried and publish again.
func (h *relayHealer) note(at time.Time, broken []string) (due, healed []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for name := range h.seen {
		if !slices.Contains(broken, name) {
			delete(h.seen, name)
		}
	}
	for name := range h.tries {
		if !slices.Contains(broken, name) {
			healed = append(healed, name)
			delete(h.tries, name)
		}
	}
	slices.Sort(healed)
	for _, name := range broken {
		first, ok := h.seen[name]
		if !ok {
			h.seen[name] = at
			continue
		}
		if at.Sub(first) < healConfirm || at.Before(h.tries[name].next) {
			continue
		}
		due = append(due, name)
	}
	if h.busy || len(due) == 0 {
		return nil, healed
	}
	slices.Sort(due)
	h.busy = true
	return due, healed
}

// done says how a repair of due ended at at. It returns the ones that failed for the first time: those are warned of, and later
// failures are not. A repair skipped because the project's lock is held is no try.
func (h *relayHealer) done(at time.Time, due []string, results []stack.RelayRepaired, err error) (warn []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busy = false
	var locked *stack.LockedError
	if errors.As(err, &locked) {
		return nil
	}
	for _, name := range due {
		failed := err != nil
		for _, r := range results {
			if r.Instance == name && r.Err != nil {
				failed = true
			}
		}
		t := h.tries[name]
		t.count++
		t.next = at.Add(healBackoff(t.count))
		if failed && !t.warned {
			t.warned = true
			warn = append(warn, name)
		}
		h.tries[name] = t
	}
	return warn
}

// healer is the project's relayHealer, made on first use.
func (d *Engine) healer(project string) *relayHealer {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.healers == nil {
		d.healers = map[string]*relayHealer{}
	}
	h, ok := d.healers[project]
	if !ok {
		h = newRelayHealer()
		d.healers[project] = h
	}
	return h
}

// brokenOf are the agents of a status line that say they opened a local port their relay does not publish: such an agent runs.
func brokenOf(line StatusLine, down stack.Unpublished) []string {
	var broken []string
	for _, a := range line.Agents {
		for _, e := range a.Exposed {
			if e.Where == "local" && (down.Hides(a.ID, e.Port, e.Protocol) || down.Hides(a.Name, e.Port, e.Protocol)) {
				broken = append(broken, a.Name)
				break
			}
		}
	}
	return broken
}

// heal takes a reading of the relays made at at and repairs what is due, in the background: following the status goes on meanwhile.
func (d *Engine) heal(ctx context.Context, project string, at time.Time, broken []string, log io.Writer) {
	h := d.healer(project)
	due, healed := h.note(at, broken)
	for _, name := range healed {
		fmt.Fprintf(log, "relay of %s: publishes its local ports again\n", name)
	}
	if len(due) == 0 {
		return
	}
	go func() {
		results, said, err := d.repairRelays(ctx, project, due)
		warn := h.done(time.Now(), due, results, err)
		for _, r := range results {
			if r.Err == nil {
				fmt.Fprintf(log, "relay of %s: repaired without `project up`: %s\n", r.Instance, said[r.Instance])
			}
		}
		for _, name := range warn {
			why := err
			for _, r := range results {
				if r.Instance == name && r.Err != nil {
					why = r.Err
				}
			}
			fmt.Fprintf(log, "warning: relay of %s: not repaired: %v (is the local_ports bind address on the host?); "+
				"the link tries again, up to every 5 minutes, and says nothing more until it is repaired\n", name, why)
		}
	}()
}

// repairRelays is stack.RepairRelays as the link does it: under the project's lock, which it does not wait for (a command holding it
// may be repairing the relay itself), never disconnecting a running relay. said is what it did to each relay, as one line.
func (d *Engine) repairRelays(ctx context.Context, project string, instances []string) (results []stack.RelayRepaired, said map[string]string, err error) {
	published, err := stack.ReadPublished(ctx, d.client, project)
	if err != nil {
		return nil, nil, err
	}
	release, err := stack.Lock(ctx, d.client, project, published.Image)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			fmt.Fprintf(os.Stderr, "warning: the project lock was not released: %v\n", releaseErr)
		}
	}()
	said = map[string]string{}
	for _, name := range instances {
		var out bytes.Buffer
		repaired, err := stack.RepairRelays(ctx, d.client, project, stack.RelayRepairOptions{KeepConnections: true, Instances: []string{name}}, &out)
		if err != nil {
			return results, said, err
		}
		results = append(results, repaired...)
		said[name] = strings.ReplaceAll(strings.TrimSpace(out.String()), "\n", "; ")
	}
	return results, said, nil
}
