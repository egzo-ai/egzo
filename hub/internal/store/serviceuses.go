package store

import (
	"context"
	"time"
)

// ServiceUse is how a service's credential went in a project: when the proxy last set it on a request that got an answer, the last answer
// under 400, and the last 401 or 403. Zero times are never.
type ServiceUse struct {
	Project, Service string
	LastUsed         time.Time
	LastOK           time.Time
	LastRejected     time.Time
	RejectedStatus   int
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// RecordServiceUses keeps the latest of each time: what is older than what the database has changes nothing.
func (s *Store) RecordServiceUses(ctx context.Context, uses []ServiceUse) error {
	if len(uses) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // a no-op once committed
	for _, u := range uses {
		_, err := tx.ExecContext(ctx, `INSERT INTO service_uses (project, service, last_used, last_ok, last_rejected, rejected_status)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (project, service) DO UPDATE SET
				last_used = MAX(service_uses.last_used, excluded.last_used),
				last_ok = MAX(service_uses.last_ok, excluded.last_ok),
				rejected_status = CASE WHEN excluded.last_rejected > service_uses.last_rejected THEN excluded.rejected_status ELSE service_uses.rejected_status END,
				last_rejected = MAX(service_uses.last_rejected, excluded.last_rejected)`,
			u.Project, u.Service, millis(u.LastUsed), millis(u.LastOK), millis(u.LastRejected), u.RejectedStatus)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ServiceUses lists how each service of a project went, by service.
func (s *Store) ServiceUses(ctx context.Context, project string) (map[string]ServiceUse, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT service, last_used, last_ok, last_rejected, rejected_status FROM service_uses WHERE project = ?`, project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := map[string]ServiceUse{}
	for rows.Next() {
		u := ServiceUse{Project: project}
		var used, ok, rejected int64
		if err := rows.Scan(&u.Service, &used, &ok, &rejected, &u.RejectedStatus); err != nil {
			return nil, err
		}
		u.LastUsed, u.LastOK, u.LastRejected = fromMillis(used), fromMillis(ok), fromMillis(rejected)
		out[u.Service] = u
	}
	return out, rows.Err()
}
