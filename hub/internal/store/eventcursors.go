package store

import (
	"context"
	"database/sql"
	"errors"
)

// EventCursor is the sequence number of the last event the hub handled from a project's events feed; -1 when it never read it.
func (s *Store) EventCursor(ctx context.Context, project string) (int, error) {
	var seq int
	err := s.db.QueryRowContext(ctx, `SELECT seq FROM event_cursors WHERE project = ?`, project).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return -1, nil
	}
	return seq, err
}

// SetEventCursor records how far a project's events were read. It can go back: a project whose control volume was made anew numbers its
// events from one again.
func (s *Store) SetEventCursor(ctx context.Context, project string, seq int) error {
	return setEventCursor(ctx, s.db, project, seq)
}

func setEventCursor(ctx context.Context, db execer, project string, seq int) error {
	_, err := db.ExecContext(ctx, `INSERT INTO event_cursors (project, seq) VALUES (?, ?)
		ON CONFLICT (project) DO UPDATE SET seq = excluded.seq`, project, seq)
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}
