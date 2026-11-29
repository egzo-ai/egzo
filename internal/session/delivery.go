// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/agentclient"
)

// Delivery is how queued messages get into the terminal.
type Delivery struct {
	// HumanQuiet is how long no read-write client may have typed before a message is typed for it.
	HumanQuiet time.Duration
	// AckTimeout is how long the control sidecar waits for the agent to fetch an announced message before it
	// announces it again.
	AckTimeout time.Duration
	// IdleSignal is "state" (the harness reports its state) or "quiescence" (quiet
	// output means idle).
	IdleSignal string
	// Quiescence is how long the output stays quiet before the agent counts as idle.
	Quiescence time.Duration
	// InterruptKey is what the harness takes as "stop what you are doing".
	InterruptKey string
	// Interval is how often the loop looks; it defaults to half a second.
	Interval time.Duration
	// Settle is how long the program's output must have been quiet, once since it started, before
	// anything is typed into it. It defaults to a second.
	Settle time.Duration
	// RequireRaw holds everything back until the program has taken the terminal over. A TUI announces
	// itself (a hook, a plugin loading) before it does, and the terminal discards what was typed
	// before the change, so a message typed too early is silently lost, and a boot has quiet gaps
	// that look like readiness (a TUI waits for a terminal that answers its queries).
	RequireRaw bool
	// ReadyMarkers are texts the TUI draws once it takes input (its prompt box); any one of them
	// appearing in the output means it is ready. A TUI takes the terminal over and then spends a few
	// seconds starting before it reads, so the terminal alone is not enough. When none appears within
	// ReadyTimeout of the takeover, delivery goes ahead anyway: a harness whose screen changed must
	// not strand its messages.
	ReadyMarkers []string
	ReadyTimeout time.Duration
	// ReadyFile is a file the harness writes once it can take a prompt (harness.Plan.ReadyFile): until it is there, or ReadyTimeout
	// passed since the takeover, nothing is typed, whatever the screen shows. Empty means no such file.
	ReadyFile string
	// StuckAfter is how long the program's output may stay silent while the control sidecar still says
	// the agent is working (a harness that reports its turns) before the agent is released: a harness
	// that never reported the end of a turn (an interrupt with Esc, a crash of its reporter) would
	// otherwise keep its messages waiting forever. A working TUI draws continuously, so a long silence
	// means it is not working. It defaults to three minutes. Only "working" is released: an agent that
	// is blocked on a dialog stays blocked.
	StuckAfter time.Duration
	// AttachHold is the longest HoldAttach keeps read-write clients out waiting for the task to be typed: a harness that never gets ready
	// must not lock its terminal for good. It defaults to two minutes.
	AttachHold time.Duration
	// Submit, when set, hands a line to the harness instead of typing it (harness.Plan.Prompt): readiness is then only ReadyFile, and
	// the TUI's terminal is left alone. An error means the line did not get there; it is tried again a few times.
	Submit func(line string) error
	// BeforeInject runs right before a line is typed, so what the line may send the agent to look at is in place
	// (the ssh servers of an access that changed). Nil does nothing.
	BeforeInject func()
}

type claimed struct {
	// Line is what to type, composed by the control sidecar from fixed words and message ids.
	Line      string   `json:"line"`
	IDs       []string `json:"ids"`
	Interrupt bool     `json:"interrupt"`
}

// Sanitize removes what could leave a bracketed paste: the escape character and the other control
// characters a terminal acts on (newline and tab stay). A message can come from another agent, and
// text that ends the paste early would be typed into the TUI as keystrokes, answering its dialogs.
func Sanitize(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			return -1
		}
		return r
	}, text)
}

func drawn(output []byte, markers []string) bool {
	text := string(output)
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// Run keeps the control sidecar informed and types its messages into the terminal until ctx ends or
// the program exits.
func (h *Holder) RunDelivery(ctx context.Context, api *agentclient.Client, cfg Delivery) {
	if cfg.Interval == 0 {
		cfg.Interval = 500 * time.Millisecond
	}
	if cfg.Settle == 0 {
		cfg.Settle = time.Second
	}
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = time.Minute
	}
	if cfg.StuckAfter == 0 {
		cfg.StuckAfter = 3 * time.Minute
	}
	if cfg.AttachHold == 0 {
		cfg.AttachHold = 2 * time.Minute
	}
	started := time.Now()
	taskPending := false // control said a task waits: it is typed at once, without waiting for a quiet terminal
	ready := false
	var rawSince, released time.Time
	startReported := false

	reported := "starting"
	var lastClaim time.Time
	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.Done():
			return
		case <-ticker.C:
		}

		// Announce ourselves until the control sidecar has heard: it may not be reachable yet.
		if !startReported {
			if _, err := api.Do(ctx, "POST", "/v1/activity", map[string]any{"state": "starting", "if_unset": true}); err == nil {
				startReported = true
			}
		}

		// A held terminal opens as soon as control says no task waits, once the task is typed, or after AttachHold whatever happens.
		if h.AttachHeld() {
			if time.Since(started) >= cfg.AttachHold {
				h.OpenAttach()
			} else if reply, err := api.Do(ctx, "GET", "/v1/task", nil); errors.As(err, new(*agentclient.StatusError)) {
				h.OpenAttach() // a control that keeps no task: nothing to wait for
			} else if err == nil {
				var task struct {
					Pending bool `json:"pending"`
				}
				if json.Unmarshal(reply, &task) == nil {
					taskPending = task.Pending
					if !task.Pending {
						h.OpenAttach()
					}
				}
			}
		}

		if cfg.IdleSignal == "state" {
			if quiet := h.LastOutput(); time.Since(quiet) >= cfg.StuckAfter && quiet.After(released) {
				if _, err := api.Do(ctx, "POST", "/v1/activity", map[string]string{"state": "idle", "if": "working"}); err == nil {
					released = time.Now()
				}
			}
		}

		if cfg.IdleSignal == "quiescence" {
			wanted := "working"
			if time.Since(h.LastOutput()) >= cfg.Quiescence {
				wanted = "idle"
			}
			if wanted != reported {
				if _, err := api.Do(ctx, "POST", "/v1/activity", map[string]string{"state": wanted}); err == nil {
					reported = wanted
				}
			}
		}

		if !ready {
			switch {
			case cfg.Submit != nil:
				// the line goes to the server, not the TUI: the server being up is all it takes
				if cfg.ReadyFile != "" && time.Since(started) < cfg.ReadyTimeout && !exists(cfg.ReadyFile) {
					continue
				}
				ready = true
			case cfg.RequireRaw:
				// the TUI has the terminal; a moment more for it to start reading
				if !h.Raw() {
					rawSince = time.Time{}
					continue
				}
				if rawSince.IsZero() {
					rawSince = time.Now()
				}
				if time.Since(rawSince) < 300*time.Millisecond {
					continue
				}
				if len(cfg.ReadyMarkers) > 0 && time.Since(rawSince) < cfg.ReadyTimeout && !drawn(h.Output(), cfg.ReadyMarkers) {
					continue
				}
				if cfg.ReadyFile != "" && time.Since(rawSince) < cfg.ReadyTimeout && !exists(cfg.ReadyFile) {
					continue
				}
				ready = true
				if cfg.IdleSignal == "state" {
					// A harness that reports its first state only at its first prompt (Codex's SessionStart) is idle once its
					// TUI takes input; one that already said so is left alone.
					_, _ = api.Do(ctx, "POST", "/v1/activity", map[string]string{"state": "idle", "if": "starting"}) // best effort: the next report corrects it
				}
			case h.Wrote() && time.Since(h.LastOutput()) >= cfg.Settle:
				ready = true
			default:
				continue
			}
		}
		// The task does not wait for a quiet terminal: nobody can type while it is held back for it.
		if (!taskPending && time.Since(h.LastHumanInput()) < cfg.HumanQuiet) || time.Since(lastClaim) < time.Second {
			continue
		}
		lastClaim = time.Now()
		reply, err := api.Do(ctx, "POST", "/v1/claim", map[string]any{"ack_timeout_ms": cfg.AckTimeout.Milliseconds()})
		if err != nil {
			continue
		}
		var work claimed
		if json.Unmarshal(reply, &work) != nil {
			continue
		}
		if work.Interrupt && cfg.InterruptKey != "" {
			_ = h.Send(cfg.InterruptKey) // best effort: the line follows either way
		}
		if work.Line == "" {
			continue
		}
		if cfg.BeforeInject != nil {
			cfg.BeforeInject()
		}
		// The line is fixed words and ids from the control sidecar, never message text, with one exception: the task the person who
		// started the agent gave it, typed once as its first prompt, which they could type themselves. Sanitize keeps any of it from
		// leaving the bracketed paste, even if the sidecar were wrong.
		if cfg.Submit != nil {
			submit(ctx, cfg.Submit, work.Line)
		} else {
			_ = h.Inject(Sanitize(work.Line)) // unconfirmed lines are announced again
		}
		if taskPending {
			taskPending = false
			h.OpenAttach() // the task is typed: whoever waited comes in, and finds it as the first prompt
		}
	}
}

// submit hands a line to the harness, trying again a few times: the server may be restarting. A line that never gets there is lost
// like a typed one the TUI dropped (an announcement is made again; the task is not).
func submit(ctx context.Context, send func(string) error, line string) {
	for attempt := 0; attempt < 5; attempt++ {
		if send(line) == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
