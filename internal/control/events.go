// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/internal/hublink"
)

// Event is one entry of the typed event stream. Every client, whether the CLI, the hub or a chat
// integration, reads the same stream, and every entry says who acted.
type Event struct {
	Seq       int             `json:"seq"`
	Time      time.Time       `json:"time"`
	Type      string          `json:"type"` // status, message, announced, fetched, resolved, archived, unconfirmed, interrupt, interrupted, activity, state
	AgentID   string          `json:"agent_id,omitempty"`
	AgentName string          `json:"agent_name,omitempty"` // the agent's name when the event happened, for display only
	Actor     string          `json:"actor,omitempty"`      // an address: agent:<instance id>, user:<id>, operator, egzo
	ID        string          `json:"id,omitempty"`         // message id
	Text      string          `json:"text,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// store is an append-only log on the control volume, with the live view derived from it: the messages
// and their states are kept in memory, rebuilt from the log when the sidecar starts, and indexed so
// that what a request costs does not grow with the history.
type store struct {
	mu          sync.Mutex
	path        string
	file        *os.File // the log, open for appending
	size        int64
	maxLogBytes int64 // the log is compacted past this size
	floor       int64 // the size the last compaction left: what it could not drop does not make the next one come sooner
	skipped     int   // lines of the log that could not be read when it was opened
	events      []Event
	lastSeq     int
	wake        chan struct{} // closed and replaced whenever an event is appended

	messages  map[string]*Message
	order     []string
	byAddress map[string][]string // address -> ids of the messages it sent or received
	announced map[string]bool     // ids of the messages announced and not yet fetched
	latest    map[string]AgentStatus
	pending   map[string]bool   // agents with an interrupt requested and not yet handed over
	open      map[string]int    // agent -> requests and questions it fetched and has not resolved
	waiting   map[string]int    // agent -> questions it asked that nobody has answered
	keys      map[string]string // sender and key -> the id of the message it sent with that key
}

// defaultMaxLogBytes is when the log is compacted: state events, which are the bulk of it, and superseded
// status and activity lines are dropped, and so are the messages nobody owes anything for any more (see compact).
const defaultMaxLogBytes = 64 << 20

// messageRetention is how long a closed message stays in the log: a request or question once resolved, a reply or an update once sent.
// The hub keeps its own record of what reached people. A log that fills faster than that drops the oldest closed messages sooner.
const messageRetention = 7 * 24 * time.Hour

// maxLogLine is the longest line read back; a longer one is skipped, never fatal.
const maxLogLine = 8 << 20

func newStore(path string) *store {
	s := &store{path: path, wake: make(chan struct{}), maxLogBytes: defaultMaxLogBytes}
	s.resetIndex()
	return s
}

// resetIndex forgets the live view, for index to build it again.
func (s *store) resetIndex() {
	s.messages, s.order, s.byAddress, s.announced = map[string]*Message{}, nil, map[string][]string{}, map[string]bool{}
	s.latest, s.pending, s.open, s.waiting, s.keys = map[string]AgentStatus{}, map[string]bool{}, map[string]int{}, map[string]int{}, map[string]string{}
}

func openStore(dir string) (*store, error) {
	s := newStore(filepath.Join(dir, "events.jsonl"))
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }() // read only
	reader := bufio.NewReaderSize(file, 1<<20)
	endsWithNewline := true
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			s.size += int64(len(line))
			endsWithNewline = line[len(line)-1] == '\n'
			var event Event
			if len(line) > maxLogLine || json.Unmarshal(line, &event) != nil {
				s.skipped++
			} else {
				if event.Seq > s.lastSeq {
					s.lastSeq = event.Seq
				}
				s.events = append(s.events, event)
				s.index(event)
			}
		}
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			break
		}
	}
	if s.skipped > 0 {
		logger.Warn("skipped unreadable line(s) of the event log", "lines", s.skipped)
	}
	if !endsWithNewline {
		// A crash left half a line: end it, or the next event would be glued to it and lost.
		if err := s.write([]byte("\n")); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// waker returns a channel that closes when the next event is appended.
func (s *store) waker() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wake
}

func (s *store) write(data []byte) error {
	if s.file == nil {
		file, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		s.file = file
	}
	n, err := s.file.Write(data)
	s.size += int64(n)
	return err
}

func (s *store) append(event Event) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	event.Seq = s.lastSeq + 1
	event.Time = time.Now().UTC()
	line, err := json.Marshal(event)
	if err != nil {
		return event, err
	}
	if err := s.write(append(line, '\n')); err != nil {
		return event, err
	}
	s.add(event)
	if s.maxLogBytes > 0 && s.size > s.maxLogBytes && s.size-s.floor > s.maxLogBytes/2 {
		if err := s.compact(); err != nil {
			logger.Error("compacting the event log", "err", err)
		}
	}
	return event, nil
}

// add folds an event into memory and wakes the followers. It runs under the lock.
func (s *store) add(event Event) {
	s.lastSeq = event.Seq
	s.events = append(s.events, event)
	s.index(event)
	close(s.wake)
	s.wake = make(chan struct{})
}

// compact rewrites the log without what nothing needs any more, and the live view with it, so memory is bounded like the log. It
// runs under the lock.
//
// A message nobody owes anything for any more (all but a request or question still open) goes with its events once it is older than
// messageRetention. If the log would still be over half its budget, the oldest of them go sooner. What is left is bounded by the
// open limits.
func (s *store) compact() error {
	lastOf := map[string]int{} // agent and type -> index of the newest such event
	// an agent may expose and close a port in a loop: only the newest change of each port says anything (its name is the first word)
	portOf := func(event Event) string {
		name, _, _ := strings.Cut(event.Text, " ")
		return event.AgentID + "\x00port\x00" + name
	}
	for i, event := range s.events {
		switch event.Type {
		case "status", "activity":
			lastOf[event.AgentID+"\x00"+event.Type] = i
		case "interrupt", "interrupted":
			lastOf[event.AgentID+"\x00interrupt"] = i
		case "exposed", "unexposed":
			lastOf[portOf(event)] = i
		}
	}
	superseded := func(i int, event Event) bool {
		switch event.Type {
		case "state":
			return true
		case "status", "activity":
			return lastOf[event.AgentID+"\x00"+event.Type] != i
		case "interrupt", "interrupted":
			return lastOf[event.AgentID+"\x00interrupt"] != i
		case "exposed", "unexposed":
			return lastOf[portOf(event)] != i
		}
		return false
	}
	dropped := s.closedToDrop(time.Now(), superseded)
	var kept []Event
	for i, event := range s.events {
		if !superseded(i, event) && (event.ID == "" || !dropped[event.ID]) {
			kept = append(kept, event)
		}
	}
	var out bytes.Buffer
	for _, event := range kept {
		line, err := json.Marshal(event)
		if err != nil {
			return err
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	temp := s.path + ".tmp"
	if err := os.WriteFile(temp, out.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(temp, s.path); err != nil {
		return err
	}
	if s.file != nil {
		_ = s.file.Close() // the old file, replaced by the rename
		s.file = nil
	}
	s.events, s.size, s.floor = kept, int64(out.Len()), int64(out.Len())
	if len(dropped) > 0 {
		s.resetIndex()
		for _, event := range kept {
			s.index(event)
		}
	}
	return nil
}

// closedToDrop is the ids of the messages compact drops. A reply goes with what it answers: they are one unit, as old as its newest
// event. It runs under the lock.
func (s *store) closedToDrop(now time.Time, superseded func(int, Event) bool) map[string]bool {
	unitOf := func(m *Message) string {
		if parent := s.messages[m.Re]; m.Kind == kindResolution && parent != nil && parent.Resolution == m.ID {
			return parent.ID
		}
		return m.ID
	}
	type unit struct {
		ids    []string
		newest time.Time
		bytes  int64
		open   bool
	}
	units := map[string]*unit{}
	var total int64
	for i, event := range s.events {
		if superseded(i, event) {
			continue
		}
		size := int64(len(event.Text) + len(event.Data) + 200) // about its line in the log
		total += size
		m := s.messages[event.ID]
		if event.ID == "" || m == nil {
			continue
		}
		key := unitOf(m)
		u := units[key]
		if u == nil {
			u = &unit{}
			units[key] = u
		}
		if event.Type == "message" {
			u.ids = append(u.ids, event.ID)
			u.open = u.open || (m.Kind == kindRequest || m.Kind == kindQuestion) && m.State != stateResolved && !m.Archived
		}
		u.bytes += size
		if event.Time.After(u.newest) {
			u.newest = event.Time
		}
	}
	var closed []*unit
	for _, u := range units {
		if !u.open && len(u.ids) > 0 {
			closed = append(closed, u)
		}
	}
	sort.Slice(closed, func(i, j int) bool { return closed[i].newest.Before(closed[j].newest) })
	dropped := map[string]bool{}
	for _, u := range closed {
		if now.Sub(u.newest) <= messageRetention && (s.maxLogBytes <= 0 || total <= s.maxLogBytes/2) {
			break
		}
		for _, id := range u.ids {
			dropped[id] = true
		}
		total -= u.bytes
	}
	return dropped
}

// since returns the events after seq, filtered by agent when one is given, and a channel that
// closes when a newer event arrives.
func (s *store) since(seq int, agent string) ([]Event, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := sort.Search(len(s.events), func(i int) bool { return s.events[i].Seq > seq })
	var out []Event
	for _, event := range s.events[start:] {
		if agent == "" || event.AgentID == agent {
			out = append(out, event)
		}
	}
	return out, s.wake
}

// start is where a reader that asked for the events after seq begins. A negative seq is the end of the log: only what comes
// next. A seq past the end is a log that began again (the control volume was made anew): all of it is new to whoever asks.
func (s *store) start(seq int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq < 0 {
		return s.lastSeq
	}
	if seq > s.lastSeq {
		return 0
	}
	return seq
}

// all returns the whole log without copying it: the log only ever grows (or is replaced as a whole),
// so what was returned stays valid.
func (s *store) all() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.events[:len(s.events):len(s.events)]
}

// activity is what an agent is doing: preparing, starting, idle, working or blocked. It is the last activity event.
func (s *store) activity(agent string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest[agent].Activity
}

// backgroundTasks is what an agent said it left running. It is in the last activity event.
func (s *store) backgroundTasks(agent string) []hublink.BackgroundTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest[agent].BackgroundTasks
}

// interruptPending reports whether an interrupt was requested for an agent and not yet handed over.
func (s *store) interruptPending(agent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending[agent]
}

// AgentStatus is what the control sidecar knows of an agent: the status line it set, its activity, and what
// it owes (open requests, an unanswered question).
type AgentStatus struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Template string     `json:"template,omitempty"`
	Harness  string     `json:"harness,omitempty"`
	Status   string     `json:"status"`
	Activity string     `json:"activity"`
	Open     int        `json:"open"`
	Waiting  bool       `json:"waiting"`
	Updated  time.Time  `json:"updated"`
	Exposed  []Exposure `json:"exposed,omitempty"`
	// BackgroundTasks is what the agent left running when its turn ended: only an idle agent has any.
	BackgroundTasks []hublink.BackgroundTask `json:"background_tasks,omitempty"`
}

func (s *store) statuses() map[string]AgentStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]AgentStatus, len(s.latest))
	for name, status := range s.latest {
		out[name] = status
	}
	return out
}
