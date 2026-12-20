// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Agent is an agent the hub saw in a project, removed or not. Every reference to an agent is its id, in its project: the name is for
// people to read, and another agent of the project may have it later.
type Agent struct {
	Project  string
	ID       string
	Name     string
	Template string
	Owner    string // who it works for in the end: user:<id> or operator, or who spawned it
	// GitName, GitEmail and GitCoAuthor are the commit identity fixed at spawn: kept after the agent is removed, for its history.
	GitName, GitEmail string
	GitCoAuthor       bool
	Created           time.Time
	Removed           time.Time // zero while the project has it
}

// Gone reports whether the agent was removed.
func (a Agent) Gone() bool { return !a.Removed.IsZero() }

// SeenAgent is an agent a project says it has.
type SeenAgent struct {
	ID, Name, Template, Owner string
	GitName, GitEmail         string
	GitCoAuthor               bool
}

const agentColumns = `project, id, name, template, owner, git_name, git_email, git_coauthor, created_at, removed_at`

func scanAgent(row scanner) (Agent, error) {
	var a Agent
	var created int64
	var removed sql.NullInt64
	if err := row.Scan(&a.Project, &a.ID, &a.Name, &a.Template, &a.Owner, &a.GitName, &a.GitEmail, &a.GitCoAuthor, &created, &removed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Agent{}, ErrNotFound
		}
		return Agent{}, err
	}
	a.Created = time.UnixMilli(created)
	if removed.Valid {
		a.Removed = time.UnixMilli(removed.Int64)
	}
	return a, nil
}

// SeeAgents records every agent a project has, at: the new ones are added, their names and templates kept up to date, and those of
// the project it no longer has are removed. agents is all of them, from a project that answered: an agent missing from it is gone.
func (s *Store) SeeAgents(ctx context.Context, project string, agents []SeenAgent, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // a no-op once committed
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS seen_agents (id TEXT PRIMARY KEY)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM temp.seen_agents`); err != nil {
		return err
	}
	for _, a := range agents {
		if a.ID == "" {
			continue // not an agent the hub can refer to
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agents (project, id, name, template, owner, git_name, git_email, git_coauthor, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project, id) DO UPDATE SET name = excluded.name, template = excluded.template, owner = excluded.owner,
			git_name = excluded.git_name, git_email = excluded.git_email, git_coauthor = excluded.git_coauthor, removed_at = NULL`,
			project, a.ID, a.Name, a.Template, a.Owner, a.GitName, a.GitEmail, a.GitCoAuthor, at.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO temp.seen_agents (id) VALUES (?)`, a.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agents SET removed_at = ? WHERE project = ? AND removed_at IS NULL
		AND id NOT IN (SELECT id FROM temp.seen_agents)`, at.UnixMilli(), project); err != nil {
		return err
	}
	return tx.Commit()
}

// Agent reads an agent of a project by its id, removed or not.
func (s *Store) Agent(ctx context.Context, project, id string) (Agent, error) {
	return scanAgent(s.db.QueryRowContext(ctx, `SELECT `+agentColumns+` FROM agents WHERE project = ? AND id = ?`, project, id))
}

// AgentsOf lists every agent the hub saw in a project, removed or not, by id.
func (s *Store) AgentsOf(ctx context.Context, project string) (map[string]Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentColumns+` FROM agents WHERE project = ?`, project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := map[string]Agent{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out[a.ID] = a
	}
	return out, rows.Err()
}

// AgentsFor lists the agents that work for owner (user:<id>) in every project, removed ones too: each project's by name, newest first
// among those that share one.
func (s *Store) AgentsFor(ctx context.Context, owner string) ([]Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentColumns+` FROM agents WHERE owner = ? ORDER BY project, name, created_at DESC`, owner)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	var out []Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
