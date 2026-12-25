// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package link

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"

	"github.com/egzo-ai/egzo/internal/engine"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/stack"
)

// statusTail is how many lines of the log are read when the stream opens. The newest status line is among them unless the
// sidecar said more than this on standard error since: the engines count the lines of both streams before they filter one.
const statusTail = "100"

// maxLogLine is the longest line read from a log.
const maxLogLine = 4 << 20

// statusLogLine is one line of the control sidecar's standard output (core: internal/control/statuslog.go).
type statusLogLine struct {
	Type     string `json:"type"`
	V        int    `json:"v"`
	Time     time.Time
	Reason   string
	Interval int
	Agents   []struct {
		ID              string                   `json:"id"`
		Name            string                   `json:"name"`
		Status          string                   `json:"status"`
		Activity        string                   `json:"activity"`
		Open            int                      `json:"open"`
		Waiting         bool                     `json:"waiting"`
		Updated         time.Time                `json:"updated"`
		Exposed         []hublink.Exposure       `json:"exposed"`
		BackgroundTasks []hublink.BackgroundTask `json:"background_tasks"`
	}
}

// ErrStatusVersion is returned when the sidecar writes a status format this hub does not read.
type ErrStatusVersion struct{ Version int }

func (e ErrStatusVersion) Error() string {
	return fmt.Sprintf("the control sidecar writes status format %d, which this hub does not read: update the hub", e.Version)
}

// parseStatusLine reads one line of a control sidecar's standard output. ok is false for a line that is not a status line.
func parseStatusLine(line []byte) (StatusLine, bool, error) {
	var raw statusLogLine
	if err := json.Unmarshal(line, &raw); err != nil || raw.Type != "status" {
		return StatusLine{}, false, nil
	}
	if raw.V != 1 {
		return StatusLine{}, false, ErrStatusVersion{Version: raw.V}
	}
	out := StatusLine{Time: raw.Time, Reason: raw.Reason, Interval: time.Duration(raw.Interval) * time.Second, Agents: []AgentStatus{}}
	for _, a := range raw.Agents {
		out.Agents = append(out.Agents, AgentStatus{ID: a.ID, Name: a.Name, Status: a.Status, Activity: a.Activity, Open: a.Open, Waiting: a.Waiting, Updated: a.Updated, Exposed: a.Exposed,
			BackgroundTasks: a.BackgroundTasks})
	}
	return out, true, nil
}

// FollowStatus follows the standard output of the project's control sidecar through the engine's log API. Only standard output is
// asked for: the engines tell the two streams apart whatever the log driver, and the sidecar keeps its status there.
func (d *Engine) FollowStatus(ctx context.Context, project string, on func(StatusLine)) error {
	list, err := d.client.API.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindControl), filters.Arg("status", "running"))})
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return ErrNoProject{Name: project}
	}
	relays := relayReading{read: func() (stack.RelayHealth, error) {
		observed, err := stack.ObserveRelays(ctx, d.client, project)
		return stack.RelayHealthOf(observed, project), err
	}}
	return followLines(ctx, d, list[0].ID, container.LogsOptions{ShowStdout: true, Follow: true, Tail: statusTail}, func(raw []byte) error {
		line, ok, err := parseStatusLine(raw)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		// the control sidecar says what an agent opened, not whether its relay publishes it: a relay that lost its network publishes
		// nothing (#551). The hub must not show a port that does not answer, and the link heals what it can. A reading that fails keeps
		// the line as it is. Every line is read against the relays, so the healer also hears of a port no longer claimed.
		// a line with no local port is read only while the healer has something to follow: a project without local ports reads nothing.
		if !hasLocalExposure(line) && !d.healer(project).pending() {
			on(line)
			return nil
		}
		if health, err := relays.get(time.Now()); err == nil {
			d.heal(ctx, project, relays.at, line, health, os.Stderr)
			if hasLocalExposure(line) {
				line = withoutUnpublished(line, health.Unpublished)
			}
		}
		on(line)
		return nil
	})
}

// relayFreshness is how long a reading of the relays serves: the lines of the tail read on following come at once and share one.
const relayFreshness = 3 * time.Second

// relayReading is the last reading of the relays, read again once it is older than relayFreshness. A reading that failed serves as long:
// the lines of a tail do not each try again.
type relayReading struct {
	read   func() (stack.RelayHealth, error)
	at     time.Time
	health stack.RelayHealth
	err    error
	known  bool
}

func (r *relayReading) get(now time.Time) (stack.RelayHealth, error) {
	if !r.known || now.Sub(r.at) >= relayFreshness {
		r.health, r.err = r.read()
		r.at, r.known = now, true
	}
	return r.health, r.err
}

func hasLocalExposure(line StatusLine) bool {
	for _, a := range line.Agents {
		for _, e := range a.Exposed {
			if e.Where == hublink.WhereLocal {
				return true
			}
		}
	}
	return false
}

// withoutUnpublished drops the local exposures on ports their agent's relay does not publish (stack.Unpublished).
func withoutUnpublished(line StatusLine, down stack.Unpublished) StatusLine {
	if len(down) == 0 {
		return line
	}
	agents := make([]AgentStatus, len(line.Agents))
	for i, a := range line.Agents {
		a.Exposed = slices.DeleteFunc(slices.Clone(a.Exposed), func(e hublink.Exposure) bool {
			return e.Where == hublink.WhereLocal && (down.Hides(a.ID, e.Port, e.Protocol) || down.Hides(a.Name, e.Port, e.Protocol))
		})
		agents[i] = a
	}
	line.Agents = agents
	return line
}

// FollowAudit follows the standard output of the project's proxy, where it writes its audit trail, one JSON event per line.
func (d *Engine) FollowAudit(ctx context.Context, project string, since time.Time, on func(AuditEvent)) error {
	list, err := d.client.API.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(
		filters.Arg("label", engine.LabelProject+"="+project), filters.Arg("label", engine.LabelKind+"="+kindProxy), filters.Arg("status", "running"))})
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return ErrNoProject{Name: project}
	}
	options := container.LogsOptions{ShowStdout: true, Follow: true, Tail: fmt.Sprint(hublink.AuditBacklog)}
	if !since.IsZero() {
		options.Tail, options.Since = "", since.Format(time.RFC3339Nano)
	}
	return followLines(ctx, d, list[0].ID, options, func(line []byte) error {
		var event AuditEvent
		if json.Unmarshal(line, &event) == nil && event.Conn != "" && !event.Time.IsZero() {
			on(event)
		}
		return nil
	})
}

// followLines follows the standard output of a container through the engine's log API and calls on for each line.
func followLines(ctx context.Context, d *Engine, id string, options container.LogsOptions, on func([]byte) error) error {
	reader, err := d.client.API.ContainerLogs(ctx, id, options)
	if err != nil {
		return err
	}
	// Closing the reader is how a follow ends when the context does.
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			_ = reader.Close() // best effort: a failed close changes nothing
		case <-stopped:
		}
	}()
	defer func() { _ = reader.Close() }() // read only

	lines, writer := io.Pipe()
	go func() {
		_, copyErr := engine.Demux(writer, io.Discard, reader)
		writer.CloseWithError(copyErr)
	}()
	scanner := bufio.NewScanner(lines)
	scanner.Buffer(make([]byte, 64<<10), maxLogLine)
	for scanner.Scan() {
		if err := on(scanner.Bytes()); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return hublink.ErrStreamEnded
}

// watched are the container events that can change what the hub lists; the rest (exec, attach, resize) are noise, and the hub
// itself makes them all the time.
var watched = map[events.Action]bool{
	events.ActionCreate: true, events.ActionStart: true, events.ActionDie: true, events.ActionDestroy: true,
	events.ActionStop: true, events.ActionRestart: true, events.ActionRename: true, events.ActionKill: true,
}

// Watch follows the engine's event stream, for the containers that belong to an egzo project.
func (d *Engine) Watch(ctx context.Context, changed func()) error {
	return d.watch(ctx, engine.LabelProject, changed)
}

// WatchProject follows the engine's event stream for one project's containers.
func (d *Engine) WatchProject(ctx context.Context, project string, changed func()) error {
	return d.watch(ctx, engine.LabelProject+"="+project, changed)
}

// watch calls changed once the stream is asked for, for what happened before it, and for each event. The client opens the stream in
// the background without saying when it is open, so the stream starts a moment in the past: an event of that gap is seen twice, not
// lost.
func (d *Engine) watch(ctx context.Context, label string, changed func()) error {
	messages, errs := d.client.API.Events(ctx, events.ListOptions{Since: strconv.FormatInt(time.Now().Unix()-1, 10), Filters: filters.NewArgs(
		filters.Arg("type", string(events.ContainerEventType)), filters.Arg("label", label))})
	changed()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errs:
			if ctx.Err() != nil {
				return nil
			}
			if err == nil || errors.Is(err, io.EOF) {
				return hublink.ErrStreamEnded
			}
			return err
		case message, ok := <-messages:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return hublink.ErrStreamEnded
			}
			if watched[message.Action] || strings.HasPrefix(string(message.Action), "health_status") {
				changed()
			}
		}
	}
}
