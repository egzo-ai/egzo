package store

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
)

// auditActors: an audit entry's actor is one the hub knows, and a person in its text is user:<id>, not a username.
func auditActors(tx *sql.Tx) error {
	if err := inboxArchives(tx); err != nil {
		return err
	}
	// a project that was unlinked from its own machine
	if _, err := tx.Exec(`UPDATE audit SET actor = 'operator' WHERE actor = 'link'`); err != nil {
		return err
	}
	var id int64
	var actor string
	err := tx.QueryRow(`SELECT id, actor FROM audit WHERE actor NOT IN ('hub', 'operator') AND actor NOT GLOB 'agent:?*'
		AND NOT (actor GLOB 'user:?*' AND substr(actor, 6) IN (SELECT id FROM users)) LIMIT 1`).Scan(&id, &actor)
	if err == nil {
		return fmt.Errorf("the hub does not know who did audit entry %d: %q", id, actor)
	} else if err != sql.ErrNoRows {
		return err
	}
	if err := auditUsernames(tx); err != nil {
		return err
	}
	_, err = tx.Exec(`
		ALTER TABLE audit RENAME TO audit_15;
		CREATE TABLE audit (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			at INTEGER NOT NULL,
			actor TEXT NOT NULL CHECK (actor IN ('hub', 'operator') OR actor GLOB 'user:?*' OR actor GLOB 'agent:?*'),
			user_id TEXT GENERATED ALWAYS AS (CASE WHEN actor GLOB 'user:*' THEN substr(actor, 6) END) STORED REFERENCES users(id), -- a person is one the hub knows
			action TEXT NOT NULL,
			project TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '', -- a person in it is user:<id>, never a name
			allowed INTEGER NOT NULL,
			client TEXT NOT NULL DEFAULT '' -- the address the request came from, as far as the hub can tell (publicurl.ClientIP)
		);
		INSERT INTO audit (id, at, actor, action, project, agent_id, detail, allowed, client)
			SELECT id, at, actor, action, project, agent_id, detail, allowed, client FROM audit_15;
		DROP TABLE audit_15;
		CREATE INDEX audit_project ON audit (project, id);
		CREATE INDEX audit_actor ON audit (actor, id); -- what a person did, on their profile`)
	return err
}

// inboxArchives makes the two tables egzo 0.24 added within version 15, in a database of 0.21.2 to 0.23. Past replies and updates are archived:
// they were only ever in the agent's Activity, not waiting on the person.
func inboxArchives(tx *sql.Tx) error {
	var there int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'message_archives'`).Scan(&there); err != nil || there > 0 {
		return err
	}
	_, err := tx.Exec(`
		CREATE TABLE message_archives (
			id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
			archived_at INTEGER NOT NULL      -- Unix milliseconds
		);
		CREATE TABLE message_archive_sync (
			id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
			project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			actor TEXT NOT NULL,              -- user:<id>, who archived it
			at INTEGER NOT NULL               -- Unix milliseconds
		);
		CREATE INDEX message_archive_sync_project ON message_archive_sync (project, at);
		INSERT INTO message_archives (id, archived_at)
			SELECT m.id, unixepoch() * 1000 FROM messages m
			JOIN messages o ON o.project = m.project AND o.id = m.re AND o.sender = m.recipient
			WHERE m.recipient LIKE 'user:%' AND (m.sender LIKE 'agent:%' OR (m.sender = 'operator' AND m.kind = 'resolution'))
				AND m.kind IN ('resolution', 'update') AND o.kind IN ('request', 'question');`)
	return err
}

// auditUsernames writes user:<id> for each username in the audit log's text. A username is unique and never changes, so it says who it is.
func auditUsernames(tx *sql.Tx) error {
	people := auditPeople{ids: map[string]string{}, names: map[string]string{}}
	if err := each(tx, `SELECT id, username FROM users`, func(scan func(...any) error) error {
		var id, name string
		if err := scan(&id, &name); err != nil {
			return err
		}
		people.ids[name], people.names[rbac.Actor(id)] = id, name
		return nil
	}); err != nil {
		return err
	}
	changed := map[int64]string{}
	if err := each(tx, `SELECT id, actor, action, detail FROM audit WHERE detail != ''`, func(scan func(...any) error) error {
		var id int64
		var actor, action, detail string
		if err := scan(&id, &actor, &action, &detail); err != nil {
			return err
		}
		if text := people.rewrite(actor, action, detail); text != detail {
			changed[id] = text
		}
		return nil
	}); err != nil {
		return err
	}
	for id, text := range changed {
		if _, err := tx.Exec(`UPDATE audit SET detail = ? WHERE id = ?`, text, id); err != nil {
			return err
		}
	}
	return nil
}

func each(tx *sql.Tx, query string, row func(scan func(...any) error) error) error {
	rows, err := tx.Query(query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// auditPeople are the hub's users: their ids by username, and their usernames by actor.
type auditPeople struct{ ids, names map[string]string }

var (
	auditNameAndID = regexp.MustCompile(`([a-z0-9._-]+) \((u[0-9a-f]{12})\)`)
	auditTakeover  = regexp.MustCompile(`^(took over from |taken over by )([a-z0-9._-]+)$`)
	auditTaken     = regexp.MustCompile(`^(refused: that account already belongs to )([a-z0-9._-]+)(: .*)$`)
)

// rewrite is an entry's text with each username the hubs of version 15 wrote there replaced; a text of another form stays as it is.
func (p auditPeople) rewrite(actor, action, detail string) string {
	byName := func(form *regexp.Regexp) string {
		m := form.FindStringSubmatch(detail)
		if m == nil || p.ids[m[2]] == "" {
			return detail
		}
		return m[1] + rbac.Actor(p.ids[m[2]]) + strings.Join(m[3:], "")
	}
	switch action {
	case "role.set", "quota.set", "operator.grant", "operator.revoke", "user.disable", "user.enable", "identity.remove": // bob (u0123456789ab)
		return auditNameAndID.ReplaceAllStringFunc(detail, func(text string) string {
			m := auditNameAndID.FindStringSubmatch(text)
			if p.ids[m[1]] != m[2] {
				return text
			}
			return rbac.Actor(m[2])
		})
	case "agent.attach", "agent.detach":
		return byName(auditTakeover)
	case "identity.link":
		return byName(auditTaken)
	case "user.create": // the person is the actor
		if name := p.names[actor]; name != "" {
			return strings.TrimPrefix(detail, name+", ")
		}
	case "user.signin":
		if name := p.names[actor]; name != "" && detail == fmt.Sprintf("refused: password for %q", name) {
			return "refused: password"
		}
	}
	return detail
}
