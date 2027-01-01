package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// raw opens the database at path as Open does, without its migrations.
func raw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func statements(text string) func(*sql.Tx) error {
	return func(tx *sql.Tx) error { _, err := tx.Exec(text); return err }
}

// A made-up history: people, and the notes that name them.
var (
	first  = migration{7, statements(`CREATE TABLE people (id TEXT PRIMARY KEY); CREATE TABLE notes (text TEXT, person TEXT REFERENCES people(id) ON DELETE CASCADE)`)}
	second = migration{8, statements(`CREATE TABLE people_8 (id TEXT PRIMARY KEY, name TEXT NOT NULL); INSERT INTO people_8 SELECT id, 'name of ' || id FROM people;
		DROP TABLE people; ALTER TABLE people_8 RENAME TO people`)}
	third = migration{9, statements(`ALTER TABLE notes ADD COLUMN at INTEGER NOT NULL DEFAULT 0`)}
)

// state is the version, the tables and the notes of a database of that history.
func state(t *testing.T, path string) string {
	t.Helper()
	db := raw(t, path)
	defer db.Close()
	var version int
	var tables, notes sql.NullString
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT group_concat(sql, ';') FROM (SELECT sql FROM sqlite_master ORDER BY name)`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT group_concat(text || ' ' || person) FROM notes`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(version, " ", tables.String, " ", notes.String)
}

// at7 makes a database that had the first migration only, with a note.
func at7(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hub.db")
	db := raw(t, path)
	defer db.Close()
	if backup, err := migrate(db, path, []migration{first}); err != nil || backup != "" {
		t.Fatalf("a new database: %v, backup %q", err, backup)
	}
	if _, err := db.Exec(`INSERT INTO people VALUES ('bob'); INSERT INTO notes VALUES ('hello', 'bob')`); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheMigrationsAreInOrder(t *testing.T) {
	for i := 1; i < len(migrations); i++ {
		if migrations[i].to != migrations[i-1].to+1 {
			t.Errorf("the migration to %d follows the one to %d", migrations[i].to, migrations[i-1].to)
		}
	}
}

func TestAnOlderDatabaseIsBackedUpAndRunsOnlyTheMigrationsItHasNotHad(t *testing.T) {
	path := at7(t)
	db := raw(t, path)
	if _, err := db.Exec(`INSERT INTO people VALUES ('eve'); INSERT INTO notes VALUES ('not in hub.db yet', 'eve')`); err != nil {
		t.Fatal(err)
	}
	if wal, err := os.Stat(path + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("the last rows are not in the write-ahead log: %v", err)
	}
	before := state(t, path)
	backup, err := migrate(db, path, []migration{first, second, third})
	if err != nil {
		t.Fatal(err)
	}
	var note, name string
	var when int
	if err := db.QueryRow(`SELECT text, name, at FROM notes JOIN people ON people.id = person WHERE person = 'bob'`).Scan(&note, &name, &when); err != nil || note != "hello" || name != "name of bob" {
		t.Errorf("after the migrations: %q by %q, %v", note, name, err)
	}
	if _, err := db.Exec(`INSERT INTO notes (text, person) VALUES ('x', 'nobody')`); err == nil {
		t.Error("foreign keys are off after a migration")
	}
	info, err := os.Stat(backup)
	if err != nil || backup != path+".v7" || info.Mode().Perm() != 0o600 {
		t.Fatalf("the backup %q: %v %v", backup, info, err)
	}
	if got := state(t, backup); got != before {
		t.Errorf("the backup is\n%s\nthe database was\n%s", got, before)
	}
	if again, err := migrate(db, path, []migration{first, second, third}); err != nil || again != "" {
		t.Errorf("a second time: %v, backup %q", err, again)
	}
}

func TestAMigrationThatFailsChangesNothing(t *testing.T) {
	path := at7(t)
	before := state(t, path)
	for want, broken := range map[string]migration{
		"no such table": {9, statements(`DROP TABLE notes; DROP TABLE missing`)},
		"row 1 of notes names a row of people that is not there": {9, statements(`DELETE FROM people`)},
	} {
		if _, err := migrate(raw(t, path), path, []migration{first, second, broken}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
		if got := state(t, path); got != before {
			t.Errorf("%s: the database is\n%s\nand was\n%s", want, got, before)
		}
	}
	if _, err := migrate(raw(t, path), path, []migration{first, second, third}); err != nil {
		t.Errorf("once it is fixed: %v", err)
	}
}

func TestADatabaseTooOldOrOfANewerHubIsRefusedUntouched(t *testing.T) {
	for _, c := range []struct {
		version int
		is      error
		says    string
	}{
		{migrations[0].to - 1, ErrOldSchema, "remove "},
		{migrations[len(migrations)-1].to + 1, ErrNewerSchema, "upgrade the hub"},
	} {
		path := filepath.Join(t.TempDir(), "hub.db")
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, c.version)); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = Open(path); !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("version %d: %v", c.version, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
			t.Errorf("version %d: the refused database was changed (%v)", c.version, err)
		}
	}
}
