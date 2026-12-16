package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
)

// The hub's Web Push state: its own VAPID key pair and the subscriptions people opted in on each browser (docs/hub.md,
// "Notifications"). A subscription is removed at sign-out, when its user removes the device, and when the push service reports it
// gone (404 or 410). Its delivery history records the last success and the last failure with its status.

// VAPIDKeys returns the hub's stored VAPID key pair; ok is false before one was made.
func (s *Store) VAPIDKeys(ctx context.Context) (keys push.Keys, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT private_key, public_key FROM push_vapid WHERE id = 1`).Scan(&keys.Private, &keys.Public)
	if errors.Is(err, sql.ErrNoRows) {
		return push.Keys{}, false, nil
	}
	return keys, err == nil, err
}

// EnsureVAPIDKeys stores the given key pair if the hub has none yet, and returns what is stored. Two starts at once keep the first.
func (s *Store) EnsureVAPIDKeys(ctx context.Context, keys push.Keys) (push.Keys, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO push_vapid (id, private_key, public_key, created_at) VALUES (1, ?, ?, ?)`,
		keys.Private, keys.Public, time.Now().Unix()); err != nil {
		return push.Keys{}, err
	}
	stored, ok, err := s.VAPIDKeys(ctx)
	if err != nil {
		return push.Keys{}, err
	}
	if !ok {
		return push.Keys{}, ErrNotFound
	}
	return stored, nil
}

// PushSubscription is one browser's subscription, as the browser gave it to the hub, with its device User-Agent and delivery history.
type PushSubscription struct {
	ID                string
	Endpoint          string
	UserID            string
	P256dh            string
	Auth              string
	UserAgent         string
	CreatedAt         time.Time
	LastSuccessAt     time.Time
	LastFailureAt     time.Time
	LastFailureStatus int
}

// SavePushSubscription records a user's explicit opt-in for a browser endpoint, replacing its keys and User-Agent. An endpoint that
// was another user's now belongs to this one (the browser signed in as somebody else and clicked Enable notifications); reading a
// page never calls this on another user's subscription. A new owner starts a fresh subscription date and delivery history.
func (s *Store) SavePushSubscription(ctx context.Context, sub PushSubscription) error {
	if sub.Endpoint == "" || sub.UserID == "" {
		return errors.New("a subscription needs an endpoint and a user")
	}
	if sub.ID == "" {
		sub.ID = newID("ps", 8)
	}
	created := sub.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO push_subscriptions
		(id, endpoint, user_id, p256dh, auth, user_agent, created_at, last_success_at, last_failure_at, last_failure_status)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 0)
		ON CONFLICT (endpoint) DO UPDATE SET
			user_id = excluded.user_id,
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			user_agent = excluded.user_agent,
			created_at = CASE WHEN push_subscriptions.user_id != excluded.user_id THEN excluded.created_at ELSE push_subscriptions.created_at END,
			last_success_at = CASE WHEN push_subscriptions.user_id != excluded.user_id THEN 0 ELSE push_subscriptions.last_success_at END,
			last_failure_at = CASE WHEN push_subscriptions.user_id != excluded.user_id THEN 0 ELSE push_subscriptions.last_failure_at END,
			last_failure_status = CASE WHEN push_subscriptions.user_id != excluded.user_id THEN 0 ELSE push_subscriptions.last_failure_status END`,
		sub.ID, sub.Endpoint, sub.UserID, sub.P256dh, sub.Auth, sub.UserAgent, created.UnixMilli())
	return err
}

// DeletePushSubscription removes one user's subscription by endpoint. An empty endpoint removes every subscription of the user.
func (s *Store) DeletePushSubscription(ctx context.Context, userID, endpoint string) error {
	if endpoint == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ?`, userID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

// PushEndpointUser says which user a browser endpoint belongs to: ok is false when the hub has no such subscription.
func (s *Store) PushEndpointUser(ctx context.Context, endpoint string) (userID string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT user_id FROM push_subscriptions WHERE endpoint = ?`, endpoint).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return userID, err == nil, err

}

// DeletePushSubscriptionByID removes one of a user's subscriptions by its id. It reports whether there was one: another user's
// id, or an unknown one, is not found and changes nothing.
func (s *Store) DeletePushSubscriptionByID(ctx context.Context, userID, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// DeletePushSubscriptionByEndpoint removes a subscription the push service reported gone.
func (s *Store) DeletePushSubscriptionByEndpoint(ctx context.Context, endpoint string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

// PushSubscriptionsOfUser lists one enabled user's subscriptions, oldest first.
func (s *Store) PushSubscriptionsOfUser(ctx context.Context, userID string) ([]PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pushSubscriptionColumns+` FROM push_subscriptions p
		JOIN users u ON u.id = p.user_id WHERE p.user_id = ? AND u.disabled_at IS NULL ORDER BY p.created_at, p.rowid`, userID)
	if err != nil {
		return nil, err
	}
	return scanPushSubscriptions(rows)
}

// PushSubscriptionOfUserByID reads one of a user's subscriptions by id: ErrNotFound for an unknown id or another user's.
func (s *Store) PushSubscriptionOfUserByID(ctx context.Context, userID, id string) (PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pushSubscriptionColumns+` FROM push_subscriptions p
		JOIN users u ON u.id = p.user_id WHERE p.user_id = ? AND p.id = ? AND u.disabled_at IS NULL`, userID, id)
	if err != nil {
		return PushSubscription{}, err
	}
	list, err := scanPushSubscriptions(rows)
	if err != nil {
		return PushSubscription{}, err
	}
	if len(list) == 0 {
		return PushSubscription{}, ErrNotFound
	}
	return list[0], nil
}

// RecordPushDelivery records the outcome of one delivery attempt: success sets last_success_at, failure sets last_failure_at and
// its HTTP status (0 when the push service could not be reached).
func (s *Store) RecordPushDelivery(ctx context.Context, id string, success bool, status int, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if success {
		_, err := s.db.ExecContext(ctx, `UPDATE push_subscriptions SET last_success_at = ? WHERE id = ?`, at.UnixMilli(), id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE push_subscriptions SET last_failure_at = ?, last_failure_status = ? WHERE id = ?`, at.UnixMilli(), status, id)
	return err
}

// PushSubscriptionCounts counts each enabled user's subscribed devices, for the staff views that only see "N devices" or "off".
func (s *Store) PushSubscriptionCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.user_id, COUNT(*) FROM push_subscriptions p JOIN users u ON u.id = p.user_id
		WHERE u.disabled_at IS NULL GROUP BY p.user_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	counts := map[string]int{}
	for rows.Next() {
		var userID string
		var n int
		if err := rows.Scan(&userID, &n); err != nil {
			return nil, err
		}
		counts[userID] = n
	}
	return counts, rows.Err()
}

// ProjectApprovers lists the enabled users holding admin or owner on a project: those who may approve its jobs.
func (s *Store) ProjectApprovers(ctx context.Context, project string) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id, u.username, u.is_operator, u.disabled_at, u.created_at, u.last_login_at, u.project_quota,
		COALESCE(i.name, ''), COALESCE(i.email, ''), COALESCE(i.email_verified, 0), COALESCE(i.picture_url, ''),
		EXISTS (SELECT 1 FROM user_passwords pw WHERE pw.user_id = u.id)
		FROM grants g JOIN users u ON u.id = g.user_id
		LEFT JOIN user_identities i ON i.id =
			(SELECT id FROM user_identities WHERE user_id = u.id ORDER BY last_login_at DESC, created_at DESC LIMIT 1)
		WHERE g.project = ? AND g.role IN (?, ?) AND u.disabled_at IS NULL ORDER BY u.created_at, u.rowid`,
		project, string(rbac.Admin), string(rbac.Owner))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	var users []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

const pushSubscriptionColumns = `p.id, p.endpoint, p.user_id, p.p256dh, p.auth, p.user_agent, p.created_at,
	p.last_success_at, p.last_failure_at, p.last_failure_status`

func scanPushSubscriptions(rows *sql.Rows) ([]PushSubscription, error) {
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	var out []PushSubscription
	for rows.Next() {
		var sub PushSubscription
		var created, lastSuccess, lastFailure int64
		if err := rows.Scan(&sub.ID, &sub.Endpoint, &sub.UserID, &sub.P256dh, &sub.Auth, &sub.UserAgent, &created,
			&lastSuccess, &lastFailure, &sub.LastFailureStatus); err != nil {
			return nil, err
		}
		sub.CreatedAt = time.UnixMilli(created).UTC()
		if lastSuccess > 0 {
			sub.LastSuccessAt = time.UnixMilli(lastSuccess).UTC()
		}
		if lastFailure > 0 {
			sub.LastFailureAt = time.UnixMilli(lastFailure).UTC()
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}
