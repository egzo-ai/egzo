// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/hublink"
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

// relayHealer decides which relays to repair, from the readings it is told of. What it keeps is by instance id (by name for an instance
// whose status has none): a name taken again later is another instance, with nothing of the old one's.
type relayHealer struct {
	mu    sync.Mutex
	seen  map[string]time.Time // the first reading in which the instance claimed a port its relay could be healed of
	tries map[string]healTries // the relays tried, until a reading shows them publishing everything, or gone
	busy  bool                 // a repair is under way: no other starts
}

type healTries struct {
	target healTarget
	count  int
	next   time.Time
	warned bool
}

// healTarget is an instance whose relay may be healed.
type healTarget struct{ ID, Name string }

func (t healTarget) key() string { return cmp.Or(t.ID, t.Name) }

func newRelayHealer() *relayHealer {
	return &relayHealer{seen: map[string]time.Time{}, tries: map[string]healTries{}}
}

// claims are the agents of a status line that say they opened a local port their relay does not publish, and whose relay a repair that
// never disconnects it can heal (down, or off local_ports). Such an agent runs. A relay that runs on the network and publishes too little
// is no claim: the link leaves it to `project up`.
func claims(line StatusLine, health stack.RelayHealth) []healTarget {
	var out []healTarget
	for _, a := range line.Agents {
		if !health.Healable[a.ID] && !health.Healable[a.Name] {
			continue
		}
		for _, e := range a.Exposed {
			if e.Where == hublink.WhereLocal && (health.Unpublished.Hides(a.ID, e.Port, e.Protocol) || health.Unpublished.Hides(a.Name, e.Port, e.Protocol)) {
				out = append(out, healTarget{ID: a.ID, Name: a.Name})
				break
			}
		}
	}
	return out
}

// note takes a reading made at at: claimed are the claims of a status line read against it (claims), and health what the relays say.
// It returns the instances to repair now, and the names of those tried whose relay publishes everything again. Whether a relay healed is
// what the relays say, whether or not its agent still claims a port: an agent that closed its port does not heal its relay.
func (h *relayHealer) note(at time.Time, claimed []healTarget, health stack.RelayHealth) (due []healTarget, healed []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := map[string]bool{}
	for _, c := range claimed {
		keys[c.key()] = true
	}
	for key := range h.seen {
		if !keys[key] {
			delete(h.seen, key) // no claim in this reading: the next one starts over
		}
	}
	for key, t := range h.tries {
		k := t.target.key() // by id when the status gives one: a name taken again is another instance's
		present, down := health.Present[k], len(health.Unpublished[k]) > 0
		switch {
		case !present:
			delete(h.tries, key) // the instance is gone
		case !down:
			healed = append(healed, t.target.Name)
			delete(h.tries, key)
		}
	}
	slices.Sort(healed)
	for _, c := range claimed {
		first, ok := h.seen[c.key()]
		if !ok {
			h.seen[c.key()] = at
			continue
		}
		if at.Sub(first) < healConfirm || at.Before(h.tries[c.key()].next) {
			continue
		}
		due = append(due, c)
	}
	if h.busy || len(due) == 0 {
		return nil, healed
	}
	h.busy = true
	return due, healed
}

// done says how a repair of due ended at at. It returns the ones that failed for the first time: those are warned of, and later
// failures are not. A repair skipped because the project's lock is held is no try.
func (h *relayHealer) done(at time.Time, due []healTarget, results []stack.RelayRepaired, err error) (warn []healTarget) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busy = false
	var locked *stack.LockedError
	if errors.As(err, &locked) {
		return nil
	}
	for _, target := range due {
		failed := err != nil
		for _, r := range results {
			if r.Instance == target.Name && r.Err != nil {
				failed = true
			}
		}
		t := h.tries[target.key()]
		t.target = target
		t.count++
		t.next = at.Add(healBackoff(t.count))
		if failed && !t.warned {
			t.warned = true
			warn = append(warn, target)
		}
		h.tries[target.key()] = t
	}
	return warn
}

// pending says whether the healer follows a relay: a claim to confirm, or a relay it tried.
func (h *relayHealer) pending() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.seen) > 0 || len(h.tries) > 0 || h.busy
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

// heal reads a status line against a reading of the relays made at at, and repairs what is due in the background: following the status
// goes on meanwhile.
func (d *Engine) heal(ctx context.Context, project string, at time.Time, line StatusLine, health stack.RelayHealth, log io.Writer) {
	h := d.healer(project)
	due, healed := h.note(at, claims(line, health), health)
	for _, name := range healed {
		fmt.Fprintf(log, "relay of %s: publishes its local ports again\n", name)
	}
	if len(due) == 0 {
		return
	}
	go func() {
		names := make([]string, len(due))
		for i, t := range due {
			names[i] = t.Name
		}
		results, said, err := d.repairRelays(ctx, project, names)
		warn := h.done(time.Now(), due, results, err)
		for _, r := range results {
			if r.Err == nil {
				fmt.Fprintf(log, "relay of %s: repaired without `project up`: %s\n", r.Instance, said[r.Instance])
			}
		}
		for _, target := range warn {
			why := err
			for _, r := range results {
				if r.Instance == target.Name && r.Err != nil {
					why = r.Err
				}
			}
			fmt.Fprintf(log, "warning: relay of %s: not repaired: %v (is the local_ports bind address on the host?); "+
				"the link tries again, up to every 5 minutes, and says nothing more until it is repaired\n", target.Name, why)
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
	var out bytes.Buffer
	results, err = stack.RepairRelays(ctx, d.client, project, stack.RelayRepairOptions{KeepConnections: true, Instances: instances}, &out)
	if err != nil {
		return nil, nil, err
	}
	said = map[string]string{}
	for _, r := range results {
		var steps []string
		for _, step := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if strings.HasSuffix(step, " "+r.Relay) {
				steps = append(steps, step)
			}
		}
		said[r.Instance] = strings.Join(steps, "; ")
	}
	return results, said, nil
}
