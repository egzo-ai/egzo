package store

import (
	"database/sql"
	_ "embed"
	"fmt"
	"os"
)

// migration brings a database to a version of the tables, from the version before it.
type migration struct {
	to int // kept in SQLite's user_version
	up func(*sql.Tx) error
}

// migrations make the hub's database: a new one runs them all, an older one those it has not had. The first makes the tables, so a database
// of an earlier version is refused. A change of the tables is a new migration, at the end: one that was released is not edited.
//
// They run in one transaction with foreign keys off, and the keys are checked at the end: a migration may make a table again that others name.
var migrations = []migration{
	{15, func(tx *sql.Tx) error { _, err := tx.Exec(initial); return err }}, // egzo 0.24
	{16, auditActors},
}

//go:embed initial.sql
var initial string

// migrate brings the database at path to the last version, and returns the backup it made of one that was not new.
func migrate(db *sql.DB, path string, migrations []migration) (backup string, err error) {
	var version, tables int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return "", err
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'`).Scan(&tables); err != nil {
		return "", err
	}
	last := migrations[len(migrations)-1].to
	switch {
	case version > last:
		return "", ErrNewerSchema
	case version == last:
		return "", nil
	case tables > 0 && version < migrations[0].to:
		return "", ErrOldSchema
	case tables > 0:
		if backup, err = backUp(db, path, version); err != nil {
			return "", fmt.Errorf("back it up before its migration: %w", err)
		}
	}
	// it has no effect in a transaction; db has one connection
	if _, err := db.Exec(`PRAGMA foreign_keys = 0`); err != nil {
		return "", err
	}
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }() // committed below; a failed rollback changes nothing
	for _, m := range migrations {
		if m.to <= version {
			continue
		}
		if err := m.up(tx); err != nil {
			return "", fmt.Errorf("migrate it to version %d (nothing is changed): %w", m.to, err)
		}
	}
	if err := checkForeignKeys(tx); err != nil {
		return "", fmt.Errorf("migrate it to version %d (nothing is changed): %w", last, err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, last)); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	_, err = db.Exec(`PRAGMA foreign_keys = 1`)
	return backup, err
}

// backUp copies the database at path, as it is at version, to a file beside it that only the hub's user reads: it holds password hashes.
func backUp(db *sql.DB, path string, version int) (backup string, err error) {
	backup = fmt.Sprintf("%s.v%d", path, version)
	part := backup + ".part" // a copy that was cut short never has the backup's name
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			_, _ = f.Close(), os.Remove(part) // the error before is the one to report
		}
	}()
	if _, err := db.Exec(`VACUUM INTO ?`, part); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return backup, os.Rename(part, backup)
}

// checkForeignKeys says the first row that names one that is not there.
func checkForeignKeys(tx *sql.Tx) error {
	rows, err := tx.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	if rows.Next() {
		var table, parent string
		var row sql.NullInt64
		var key int
		if err := rows.Scan(&table, &row, &parent, &key); err != nil {
			return err
		}
		return fmt.Errorf("row %d of %s names a row of %s that is not there", row.Int64, table, parent)
	}
	return rows.Err()
}
