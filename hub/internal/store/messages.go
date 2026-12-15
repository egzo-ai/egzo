package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"
)

// Message is one message of a project, as the hub keeps it: what the events feed carried of it.
type Message struct {
	ID, Project   string
	At            time.Time
	From, To      string // agent:<name>, user:<id>, operator or egzo
	Kind          string // request, question, resolution, update
	Subject, Text string
	Re            string
	Choices       []string
	Outcome       string    // a resolution's; for a request or question, how it was resolved
	ResolvedAt    time.Time // a request or question, once resolved; zero while open
}

// KeepMessage records a message. Recording it again (the hub reads an event again after a restart) changes nothing.
func (s *Store) KeepMessage(ctx context.Context, m Message) (inserted bool, err error) {
	choices := ""
	if len(m.Choices) > 0 {
		data, _ := json.Marshal(m.Choices)
		choices = string(data)
	}
	result, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO messages (id, project, at, sender, recipient, kind, subject, text, re, choices, outcome)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.ID, m.Project, m.At.UnixMilli(), m.From, m.To, m.Kind, m.Subject, m.Text, m.Re, choices, m.Outcome)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// MessageResolved records that a request or question of the project was resolved, and how.
func (s *Store) MessageResolved(ctx context.Context, project, id, outcome string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE messages SET outcome = ?, resolved_at = ? WHERE id = ? AND project = ? AND resolved_at IS NULL`,
		outcome, at.UnixMilli(), id, project)
	return err
}

// MessageOf is one message of a project, by its id; ErrNotFound when the hub has none.
func (s *Store) MessageOf(ctx context.Context, project, id string) (Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE id = ? AND project = ?`, id, project)
	if err != nil {
		return Message{}, err
	}
	list, err := scanMessages(rows)
	if err != nil {
		return Message{}, err
	}
	if len(list) == 0 {
		return Message{}, ErrNotFound
	}
	return list[0], nil
}

// MessagesOf lists what an address of the project sent and was sent, newest first, at most limit; before, when not zero, lists only what
// came before it.
func (s *Store) MessagesOf(ctx context.Context, project, address string, before time.Time, limit int) ([]Message, error) {
	until := int64(1) << 62
	if !before.IsZero() {
		until = before.UnixMilli()
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE project = ? AND (sender = ? OR recipient = ?) AND at < ?
		ORDER BY at DESC, id DESC LIMIT ?`, project, address, address, until, limit)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

// Inboxed is a request or question to a person, as their inbox lists it: with the subject of their own request it is part of, if it is,
// and once resolved, the resolution's text and who sent it.
type Inboxed struct {
	Message
	ReSubject          string
	Answer, AnsweredBy string
}

// inboxed is what an inbox reads of a message: a request or question an agent sent the address.
const inboxed = `FROM messages m WHERE m.recipient = ? AND m.sender LIKE 'agent:%' AND m.kind IN ('request', 'question')`

// Inbox lists the requests and questions agents sent an address, in every project: the open ones newest first, or the resolved ones, most
// recently resolved first; at most limit.
func (s *Store) Inbox(ctx context.Context, address string, resolved bool, limit int) ([]Inboxed, error) {
	where := ` AND m.resolved_at IS NULL ORDER BY m.at DESC, m.id DESC`
	if resolved {
		where = ` AND m.resolved_at IS NOT NULL ORDER BY m.resolved_at DESC, m.id DESC`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.project, m.at, m.sender, m.recipient, m.kind, m.subject, m.text, m.re, m.choices, m.outcome,
		m.resolved_at, COALESCE((SELECT o.subject FROM messages o WHERE o.project = m.project AND o.id = m.re AND o.sender = m.recipient), ''),
		COALESCE((SELECT r.text FROM messages r WHERE r.project = m.project AND r.re = m.id AND r.kind = 'resolution' LIMIT 1), ''),
		COALESCE((SELECT r.sender FROM messages r WHERE r.project = m.project AND r.re = m.id AND r.kind = 'resolution' LIMIT 1), '')
		`+inboxed+where+` LIMIT ?`, address, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := []Inboxed{}
	for rows.Next() {
		var m Inboxed
		var at int64
		var choices string
		var done sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Project, &at, &m.From, &m.To, &m.Kind, &m.Subject, &m.Text, &m.Re, &choices, &m.Outcome, &done, &m.ReSubject, &m.Answer, &m.AnsweredBy); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at).UTC()
		if done.Valid {
			m.ResolvedAt = time.UnixMilli(done.Int64).UTC()
		}
		if choices != "" && json.Unmarshal([]byte(choices), &m.Choices) != nil {
			return nil, errors.New("a message's choices are not JSON")
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// InboxOpen counts by project the requests and questions agents sent an address that are not resolved.
func (s *Store) InboxOpen(ctx context.Context, address string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.project, COUNT(*) `+inboxed+` AND m.resolved_at IS NULL GROUP BY m.project`, address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := map[string]int{}
	for rows.Next() {
		var project string
		var n int
		if err := rows.Scan(&project, &n); err != nil {
			return nil, err
		}
		out[project] = n
	}
	return out, rows.Err()
}

// InboxOpenFrom counts by sender the requests and questions agents of a project sent an address that are not resolved.
func (s *Store) InboxOpenFrom(ctx context.Context, project, address string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.sender, COUNT(*) `+inboxed+` AND m.project = ? AND m.resolved_at IS NULL GROUP BY m.sender`, address, project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := map[string]int{}
	for rows.Next() {
		var sender string
		var n int
		if err := rows.Scan(&sender, &n); err != nil {
			return nil, err
		}
		out[sender] = n
	}
	return out, rows.Err()
}

const messageColumns = `id, project, at, sender, recipient, kind, subject, text, re, choices, outcome, resolved_at`

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	var out []Message
	for rows.Next() {
		var m Message
		var at int64
		var choices string
		var resolved sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Project, &at, &m.From, &m.To, &m.Kind, &m.Subject, &m.Text, &m.Re, &choices, &m.Outcome, &resolved); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at).UTC()
		if resolved.Valid {
			m.ResolvedAt = time.UnixMilli(resolved.Int64).UTC()
		}
		if choices != "" && json.Unmarshal([]byte(choices), &m.Choices) != nil {
			return nil, errors.New("a message's choices are not JSON")
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Traffic is what one address of a project sent another, of one kind: how many, a weight in which each counts for less as it ages (half
// as much every half-life), and when the last one was. It says nothing of what they said.
type Traffic struct {
	From   string    `json:"from"`
	To     string    `json:"to"`
	Kind   string    `json:"kind"`
	Count  int       `json:"count"`
	Weight float64   `json:"weight"`
	Last   time.Time `json:"last"`
}

// TrafficOf adds up the messages of a project by sender, recipient and kind, weighed as of now. egzo's notices are left out.
func (s *Store) TrafficOf(ctx context.Context, project string, now time.Time, halfLife time.Duration) ([]Traffic, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sender, recipient, kind, COUNT(*), SUM(exp((at - ?) * ?)), MAX(at) FROM messages WHERE project = ? AND sender != 'egzo' AND recipient != 'egzo'
		GROUP BY sender, recipient, kind ORDER BY sender, recipient, kind`, now.UnixMilli(), math.Ln2/float64(halfLife.Milliseconds()), project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := []Traffic{}
	for rows.Next() {
		var t Traffic
		var last int64
		if err := rows.Scan(&t.From, &t.To, &t.Kind, &t.Count, &t.Weight, &last); err != nil {
			return nil, err
		}
		t.Last = time.UnixMilli(last).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}
