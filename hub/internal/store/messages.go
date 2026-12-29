package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

// Message is one message of a project, as the hub keeps it: what the events feed carried of it.
type Message struct {
	ID, Project   string
	At            time.Time
	From, To      string // agent:<id>, user:<id>, operator or egzo
	Kind          string // request, question, resolution, update
	Subject, Text string
	Re            string
	Choices       []string
	Outcome       string    // a resolution's; for a request or question, how it was resolved
	ResolvedAt    time.Time // a request or question, once resolved; zero while open
	ArchivedAt    time.Time // when a user archived it from their inbox; zero while not archived
}

// KeepMessage records a message. Recording it again (the hub reads an event again after a restart) changes nothing. A newer
// update, or a reply, takes the earlier updates on the same request out of the inbox, so a long-running agent leaves one message
// rather than a pile of them.
func (s *Store) KeepMessage(ctx context.Context, m Message) (inserted bool, err error) {
	choices := ""
	if len(m.Choices) > 0 {
		data, _ := json.Marshal(m.Choices)
		choices = string(data)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }() // committed below; a failed rollback changes nothing
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO messages (id, project, at, sender, recipient, kind, subject, text, re, choices, outcome)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.ID, m.Project, m.At.UnixMilli(), m.From, m.To, m.Kind, m.Subject, m.Text, m.Re, choices, m.Outcome)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if (m.Kind == "update" || m.Kind == "resolution") && strings.HasPrefix(m.To, "user:") && !strings.HasPrefix(m.From, "user:") {
		at := m.At
		if at.IsZero() {
			at = time.Now().UTC()
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO message_archives (id, archived_at)
			SELECT u.id, ? FROM messages u
			JOIN messages o ON o.project = u.project AND o.id = u.re AND o.sender = u.recipient
			WHERE u.project = ? AND u.re = ? AND u.recipient = ? AND u.kind = 'update' AND u.id != ?
				AND o.kind IN ('request', 'question')`,
			at.UnixMilli(), m.Project, m.Re, m.To, m.ID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// MessageResolved records that a request or question of the project was resolved, and how.
func (s *Store) MessageResolved(ctx context.Context, project, id, outcome string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE messages SET outcome = ?, resolved_at = ? WHERE id = ? AND project = ? AND resolved_at IS NULL`,
		outcome, at.UnixMilli(), id, project)
	return err
}

// MessageOf is one message of a project, by its id; ErrNotFound when the hub has none.
func (s *Store) MessageOf(ctx context.Context, project, id string) (Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages m LEFT JOIN message_archives a ON a.id = m.id
		WHERE m.id = ? AND m.project = ?`, id, project)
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
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages m LEFT JOIN message_archives a ON a.id = m.id
		WHERE m.project = ? AND (m.sender = ? OR m.recipient = ?) AND m.at < ?
		ORDER BY m.at DESC, m.id DESC LIMIT ?`, project, address, address, until, limit)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

// Inboxed is an inbox item as a store reads it: a request or question an agent sent the person, with the subject of their own
// request it is part of, and once resolved, the resolution's text and who sent it; or an agent's reply or update on the person's own
// request, with ArchivedAt when the person archived it.
type Inboxed struct {
	Message
	ReSubject          string
	Answer, AnsweredBy string
	// AgentAddress is the agent a reply or update card is about; for a failure reply from the operator it is the parent request's recipient.
	AgentAddress string
}

// inboxed is what an inbox reads of a message: a request or question an agent sent the address, left joined to the archive table.
// Append conditions on a.archived_at and GROUP BY as needed.
const inboxed = `FROM messages m LEFT JOIN message_archives a ON a.id = m.id
	WHERE m.recipient = ? AND m.sender LIKE 'agent:%' AND m.kind IN ('request', 'question')`

// replySender is who may send a reply or update to a person: an agent, or the operator closing a failed request when its agent was
// removed (a resolution to the user).
const replySender = `(m.sender LIKE 'agent:%' OR (m.sender = 'operator' AND m.kind = 'resolution'))`

// userReplies is what an inbox reads of an agent's reply or update on a request the person sent: joined to the person's request and
// left joined to the archive table. Append conditions on a.archived_at and GROUP BY as needed.
const userReplies = `FROM messages m
	JOIN messages o ON o.project = m.project AND o.id = m.re AND o.sender = m.recipient
	LEFT JOIN message_archives a ON a.id = m.id
	WHERE m.recipient = ? AND ` + replySender + ` AND m.kind IN ('resolution', 'update')
		AND o.kind IN ('request', 'question')`

// Inbox lists the requests and questions agents sent an address, in every project: the open ones newest first, or the resolved or
// archived ones, most recently resolved or archived first; at most limit.
func (s *Store) Inbox(ctx context.Context, address string, archived bool, limit int) ([]Inboxed, error) {
	where := ` AND m.resolved_at IS NULL AND a.archived_at IS NULL ORDER BY m.at DESC, m.id DESC`
	if archived {
		where = ` AND (m.resolved_at IS NOT NULL OR a.archived_at IS NOT NULL)
			ORDER BY COALESCE(m.resolved_at, a.archived_at, m.at) DESC, m.id DESC`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.project, m.at, m.sender, m.recipient, m.kind, m.subject, m.text, m.re, m.choices, m.outcome,
		m.resolved_at, a.archived_at, COALESCE((SELECT o.subject FROM messages o WHERE o.project = m.project AND o.id = m.re AND o.sender = m.recipient), ''),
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
		var done, archivedAt sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Project, &at, &m.From, &m.To, &m.Kind, &m.Subject, &m.Text, &m.Re, &choices, &m.Outcome, &done, &archivedAt, &m.ReSubject, &m.Answer, &m.AnsweredBy); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at).UTC()
		if done.Valid {
			m.ResolvedAt = time.UnixMilli(done.Int64).UTC()
		}
		if archivedAt.Valid {
			m.ArchivedAt = time.UnixMilli(archivedAt.Int64).UTC()
		}
		if choices != "" && json.Unmarshal([]byte(choices), &m.Choices) != nil {
			return nil, errors.New("a message's choices are not JSON")
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// InboxReplies lists the agent replies and progress updates on requests an address sent, in every project: the ones still in the
// inbox newest first, or with archived, the ones the person archived, most recently archived first; at most limit.
func (s *Store) InboxReplies(ctx context.Context, address string, archived bool, limit int) ([]Inboxed, error) {
	where := ` AND a.archived_at IS NULL ORDER BY m.at DESC, m.id DESC`
	if archived {
		where = ` AND a.archived_at IS NOT NULL ORDER BY a.archived_at DESC, m.id DESC`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.project, m.at, m.sender, m.recipient, m.kind, m.subject, m.text, m.re, m.choices, m.outcome,
		m.resolved_at, COALESCE((SELECT o.subject FROM messages o WHERE o.project = m.project AND o.id = m.re AND o.sender = m.recipient), ''),
		'', '', a.archived_at, CASE WHEN m.sender LIKE 'agent:%' THEN m.sender ELSE o.recipient END
		`+userReplies+where+` LIMIT ?`, address, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := []Inboxed{}
	for rows.Next() {
		var m Inboxed
		var at int64
		var choices string
		var done, archivedAt sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Project, &at, &m.From, &m.To, &m.Kind, &m.Subject, &m.Text, &m.Re, &choices, &m.Outcome, &done,
			&m.ReSubject, &m.Answer, &m.AnsweredBy, &archivedAt, &m.AgentAddress); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at).UTC()
		if done.Valid {
			m.ResolvedAt = time.UnixMilli(done.Int64).UTC()
		}
		if archivedAt.Valid {
			m.ArchivedAt = time.UnixMilli(archivedAt.Int64).UTC()
		}
		if choices != "" && json.Unmarshal([]byte(choices), &m.Choices) != nil {
			return nil, errors.New("a message's choices are not JSON")
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ArchiveMessage records that a person archived a message in their inbox: an agent's request or question sent them, or an agent's
// reply or update on their own request. It only touches such a message of the project; archiving it again changes nothing.
func (s *Store) ArchiveMessage(ctx context.Context, project, id string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO message_archives (id, archived_at)
		SELECT m.id, ? FROM messages m
		WHERE m.project = ? AND m.id = ? AND m.recipient LIKE 'user:%'
			AND (
				(m.kind IN ('request', 'question') AND m.sender LIKE 'agent:%')
				OR ((`+replySender+`) AND m.kind IN ('resolution', 'update') AND EXISTS (
					SELECT 1 FROM messages o WHERE o.project = m.project AND o.id = m.re AND o.sender = m.recipient AND o.kind IN ('request', 'question')
				))
			)`,
		at.UnixMilli(), project, id)
	return err
}

// ArchiveSync is an inbox archive the hub still has to tell the project's control sidecar about, so the agent lists the message marked
// archived. It stays until the project answers, or the control sidecar reports the archive on the events feed.
type ArchiveSync struct {
	ID, Project, Actor string
	At                 time.Time
}

// QueueArchiveSync records that the archive of a message must be sent to the project's control sidecar. Queueing it again changes nothing.
func (s *Store) QueueArchiveSync(ctx context.Context, project, id, actor string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO message_archive_sync (id, project, actor, at) VALUES (?, ?, ?, ?)`,
		id, project, actor, at.UnixMilli())
	return err
}

// DeleteArchiveSync forgets that an archive is still to be sent to the project: it has been answered, or the control sidecar reported it.
func (s *Store) DeleteArchiveSync(ctx context.Context, project, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM message_archive_sync WHERE project = ? AND id = ?`, project, id)
	return err
}

// PendingArchives lists the archives the project's control sidecar has not been told about yet, oldest first, at most limit.
func (s *Store) PendingArchives(ctx context.Context, project string, limit int) ([]ArchiveSync, error) {
	return s.pendingArchives(ctx, project, time.Time{}, "", limit)
}

// PendingArchivesAfter lists the pending archives of a project after the cursor (afterAt, afterID), oldest first, at most limit:
// what a sync that keeps a row it could not send asks next, so one bad row cannot block the ones behind it.
func (s *Store) PendingArchivesAfter(ctx context.Context, project string, afterAt time.Time, afterID string, limit int) ([]ArchiveSync, error) {
	return s.pendingArchives(ctx, project, afterAt, afterID, limit)
}

func (s *Store) pendingArchives(ctx context.Context, project string, afterAt time.Time, afterID string, limit int) ([]ArchiveSync, error) {
	query := `SELECT id, project, actor, at FROM message_archive_sync WHERE project = ?`
	args := []any{project}
	if !afterAt.IsZero() {
		query += ` AND (at > ? OR (at = ? AND id > ?))`
		args = append(args, afterAt.UnixMilli(), afterAt.UnixMilli(), afterID)
	}
	query += ` ORDER BY at, id LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := []ArchiveSync{}
	for rows.Next() {
		var p ArchiveSync
		var at int64
		if err := rows.Scan(&p.ID, &p.Project, &p.Actor, &at); err != nil {
			return nil, err
		}
		p.At = time.UnixMilli(at).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// InboxOpen counts by project the requests and questions agents sent an address that are neither resolved nor archived, and the agent
// replies and updates on that address's own requests that it has not archived.
func (s *Store) InboxOpen(ctx context.Context, address string) (map[string]int, error) {
	out := map[string]int{}
	rows, err := s.db.QueryContext(ctx, `SELECT m.project, COUNT(*) `+inboxed+` AND m.resolved_at IS NULL AND a.archived_at IS NULL GROUP BY m.project`, address)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var project string
		var n int
		if err := rows.Scan(&project, &n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[project] += n
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT m.project, COUNT(*) `+userReplies+` AND a.archived_at IS NULL GROUP BY m.project`, address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	for rows.Next() {
		var project string
		var n int
		if err := rows.Scan(&project, &n); err != nil {
			return nil, err
		}
		out[project] += n
	}
	return out, rows.Err()
}

// InboxOpenFrom counts by sender the requests and questions agents of a project sent an address that are neither resolved nor archived.
func (s *Store) InboxOpenFrom(ctx context.Context, project, address string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.sender, COUNT(*) `+inboxed+` AND m.project = ? AND m.resolved_at IS NULL AND a.archived_at IS NULL GROUP BY m.sender`, address, project)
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

const messageColumns = `m.id, m.project, m.at, m.sender, m.recipient, m.kind, m.subject, m.text, m.re, m.choices, m.outcome, m.resolved_at, a.archived_at`

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	var out []Message
	for rows.Next() {
		var m Message
		var at int64
		var choices string
		var resolved, archived sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Project, &at, &m.From, &m.To, &m.Kind, &m.Subject, &m.Text, &m.Re, &choices, &m.Outcome, &resolved, &archived); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at).UTC()
		if resolved.Valid {
			m.ResolvedAt = time.UnixMilli(resolved.Int64).UTC()
		}
		if archived.Valid {
			m.ArchivedAt = time.UnixMilli(archived.Int64).UTC()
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
