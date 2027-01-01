package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const bob, alice = "u0123456789ab", "ufedcba987654"

// oldTexts are audit entries as the hubs of version 15 wrote them, by alice, and the text each has now.
var oldTexts = []struct{ action, old, now string }{
	{"role.set", `bob (u0123456789ab): "user" -> "admin"`, `user:u0123456789ab: "user" -> "admin"`},
	{"role.set", `refused: the last owner: bob (u0123456789ab): "owner" -> ""`, `refused: the last owner: user:u0123456789ab: "owner" -> ""`},
	{"quota.set", "bob (u0123456789ab): 3", "user:u0123456789ab: 3"},
	{"operator.grant", "bob (u0123456789ab), by invite n1", "user:u0123456789ab, by invite n1"},
	{"operator.revoke", "refused: the last operator: bob (u0123456789ab)", "refused: the last operator: user:u0123456789ab"},
	{"user.disable", "refused: an operator: bob (u0123456789ab)", "refused: an operator: user:u0123456789ab"},
	{"user.enable", "bob (u0123456789ab)", "user:u0123456789ab"},
	{"identity.remove", "bob@corp.com at https://idp, from bob (u0123456789ab)", "bob@corp.com at https://idp, from user:u0123456789ab"},
	{"user.create", "alice-l.m_2, with a password", "with a password"},
	{"user.create", "alice-l.m_2, at https://idp", "at https://idp"},
	{"user.signin", `refused: password for "alice-l.m_2"`, "refused: password"},
	{"agent.attach", "took over from bob", "took over from user:u0123456789ab"},
	{"agent.detach", "taken over by bob", "taken over by user:u0123456789ab"},
	{"identity.link", "refused: that account already belongs to bob: b@corp.com at https://idp", "refused: that account already belongs to user:u0123456789ab: b@corp.com at https://idp"},
	// not one of these forms, or nobody the hub knows
	{"agent.attach", "took over from carol", "took over from carol"},
	{"agent.attach", "open", "open"},
	{"quota.set", "carol (u0123456789ab): 3", "carol (u0123456789ab): 3"},
	{"files.view", "notes: bob (u0123456789ab)", "notes: bob (u0123456789ab)"},
	{"agent.spawn", "", ""},
}

// at15 makes a database of a release of egzo, with two users, a request and its reply, and oldTexts. It returns its path.
func at15(t *testing.T, release string) string {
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
	tables := initial // 0.24.0
	if release != "0.24.0" {
		text, err := os.ReadFile("testdata/schema-" + release + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		tables = string(text)
	}
	run(tables)
	run(`PRAGMA user_version = 15;
		INSERT INTO users (id, username, created_at) VALUES (?, 'bob', 1), (?, 'alice-l.m_2', 1)`, bob, alice)
	run(`INSERT INTO user_passwords (user_id, hash, updated_at) VALUES (?, 'hash', 1)`, bob)
	run(`INSERT INTO projects (id, key, name, state, created_at) VALUES ('p', 'key', 'web', 'approved', 1)`)
	for _, m := range [][]any{
		{"m1", "user:u1", "agent:a", "request", "", ""},
		{"m2", "agent:a", "user:u1", "update", "m1", ""},
		{"m3", "agent:a", "user:u1", "resolution", "m1", "done"},
		{"m4", "operator", "user:u1", "resolution", "m1", "failed"},
		{"m5", "user:u1", "agent:a", "resolution", "m1", "done"},
	} {
		run(`INSERT INTO messages (id, project, at, sender, recipient, kind, subject, text, re, choices, outcome) VALUES (?, 'p', 1000, ?, ?, ?, 's', 't', ?, '', ?)`, m...)
	}
	for i, e := range oldTexts {
		run(`INSERT INTO audit (id, at, actor, action, project, agent_id, detail, allowed, client) VALUES (?, ?, ?, ?, 'p', 'a', ?, 1, '10.0.0.1')`,
			10*(i+1), 1000+i, "user:"+alice, e.action, e.old)
	}
	run(`INSERT INTO audit (at, actor, action, detail, allowed) VALUES (1, 'link', 'project.unlink', 'web on laptop', 1),
		(1, 'hub', 'invite.revoke', '', 1), (1, 'operator', 'agent.rm', '', 1), (1, 'agent:i1', 'job.request', '', 1)`)
	return path
}

// layout is the tables and indexes of a database, without the comments and the spacing of their definitions.
func layout(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var name, text string
		if err := rows.Scan(&name, &text); err != nil {
			t.Fatal(err)
		}
		text = regexp.MustCompile(`--[^\n]*`).ReplaceAllString(text, "")
		found[name] = strings.Join(strings.Fields(text), " ")
	}
	return found
}

// It also fails when initial.sql is edited: the database of a release would not have the change.
func TestTheDatabaseOfAReleaseBecomesLikeANewOneAndKeepsWhatItHad(t *testing.T) {
	want := layout(t, open(t).db)
	for release, archived := range map[string]int{"0.21.2": 3, "0.24.0": 0} {
		t.Run(release, func(t *testing.T) {
			s, err := Open(at15(t, release))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			got := layout(t, s.db)
			for name := range want {
				if got[name] != want[name] {
					t.Errorf("%s is\n%s\nin a new database\n%s", name, got[name], want[name])
				}
			}
			if len(got) != len(want) {
				t.Errorf("%d tables and indexes, a new database has %d", len(got), len(want))
			}
			for i, e := range oldTexts {
				var at, allowed int
				var actor, user, action, project, agent, detail, client string
				if err := s.db.QueryRow(`SELECT at, actor, user_id, action, project, agent_id, detail, allowed, client FROM audit WHERE id = ?`, 10*(i+1)).
					Scan(&at, &actor, &user, &action, &project, &agent, &detail, &allowed, &client); err != nil {
					t.Fatal(err)
				}
				if detail != e.now {
					t.Errorf("%s: %q became %q, want %q", e.action, e.old, detail, e.now)
				}
				if at != 1000+i || actor != "user:"+alice || user != alice || action != e.action || project != "p" || agent != "a" || allowed != 1 || client != "10.0.0.1" {
					t.Errorf("%s: the rest of the entry changed", e.action)
				}
			}
			for table, n := range map[string]int{
				"audit WHERE actor = 'operator' AND action = 'project.unlink'": 1,
				"audit": len(oldTexts) + 4, "users": 2, "user_passwords": 1, "messages": 5, "message_archives": archived,
			} {
				if got := count(t, s, table); got != n {
					t.Errorf("%d rows of %s, want %d", got, table, n)
				}
			}
		})
	}
}

func TestAnAuditEntryOfAnActorTheHubDoesNotKnowStopsTheMigration(t *testing.T) {
	for _, actor := range []string{"somebody", "user:nobody"} {
		path := at15(t, "0.24.0")
		if _, err := raw(t, path).Exec(`INSERT INTO audit (id, at, actor, action, allowed) VALUES (999, 1, ?, 'x', 1)`, actor); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil || !strings.Contains(err.Error(), `audit entry 999: "`+actor+`"`) {
			t.Errorf("%s: %v", actor, err)
		}
	}
}
