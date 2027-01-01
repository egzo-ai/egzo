package store

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"testing"
)

const bob, alice = "u0123456789ab", "ufedcba987654"

// oldTexts are audit entries as 0.24.0 wrote them, by alice, and the text each has now.
var oldTexts = []struct{ action, old, now string }{
	{"role.set", `bob (u0123456789ab): "user" -> "admin"`, `user:u0123456789ab: "user" -> "admin"`},
	{"user.create", "alice-l.m_2, with a password", "with a password"},
	{"agent.attach", "took over from bob", "took over from user:u0123456789ab"},
	{"files.view", "notes: bob (u0123456789ab)", "notes: bob (u0123456789ab)"}, // not a form that named a person
}

// at15 makes a database of 0.24.0 with two users, a message and oldTexts. It returns its path.
func at15(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hub.db")
	db := raw(t, path)
	defer db.Close()
	run := func(statements string, args ...any) {
		t.Helper()
		if _, err := db.Exec(statements, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(initial)
	run(`PRAGMA user_version = 15;
		INSERT INTO users (id, username, created_at) VALUES (?, 'bob', 1), (?, 'alice-l.m_2', 1)`, bob, alice)
	run(`INSERT INTO user_passwords (user_id, hash, updated_at) VALUES (?, 'hash', 1)`, bob)
	run(`INSERT INTO projects (id, key, name, state, created_at) VALUES ('p', 'key', 'web', 'approved', 1)`)
	run(`INSERT INTO messages (id, project, at, sender, recipient, kind, subject, text, re, choices, outcome)
		VALUES ('m1', 'p', 1000, 'user:u1', 'agent:a', 'request', 's', 't', '', '', '')`)
	for i, e := range oldTexts {
		run(`INSERT INTO audit (id, at, actor, action, project, agent_id, detail, allowed, client) VALUES (?, ?, ?, ?, 'p', 'a', ?, 1, '10.0.0.1')`,
			10*(i+1), 1000+i, "user:"+alice, e.action, e.old)
	}
	return path
}

func TestTheInitialMigrationIsNeverEdited(t *testing.T) {
	if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(initial))); sum != "68d4c2027bd0193f58a87d58ee26948067be3c477a3f1822688516f5b5c6645e" {
		t.Error("initial.sql changed: the databases of 0.24.0 do not have the change, add a migration instead")
	}
}

func TestTheAuditOf0240KeepsItsEntriesAndNamesPeopleById(t *testing.T) {
	s, err := Open(at15(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, e := range oldTexts {
		var user, detail string
		if err := s.db.QueryRow(`SELECT user_id, detail FROM audit WHERE id = ?`, 10*(i+1)).Scan(&user, &detail); err != nil {
			t.Fatal(err)
		}
		if user != alice || detail != e.now {
			t.Errorf("%s: %q by %s became %q by %s, want %q", e.action, e.old, alice, detail, user, e.now)
		}
	}
	for table, n := range map[string]int{"audit": len(oldTexts), "users": 2, "user_passwords": 1, "messages": 1} {
		if got := count(t, s, table); got != n {
			t.Errorf("%d rows of %s, want %d", got, table, n)
		}
	}
}
