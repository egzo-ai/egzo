package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
)

// Job is one job request of a project, as the hub heard of it from the events feed and as people decided it (#367). It holds
// names, the command, the request hash and the outcome, never a bundle's contents or a secret's value.
type Job struct {
	ID         string
	Project    string
	Agent      string
	Template   string
	Image      string
	Digest     string
	Reference  string // the repository at the digest: repo@sha256:...
	Request    string // the sha256 the approval covers
	Egress     string
	Timeout    string
	Runtime    string
	Resources  config.Resources // the effective approved limits (pids always resolved): part of the approval
	Command    []string
	Files      []string // the bundle's paths, never its contents
	Secrets    []string
	Services   []string
	State      string
	Reason     string
	Actor      string // who approved, denied or cancelled it: user:<id>, egzo or agent:<name>
	DecidedAt  time.Time
	KilledBy   string // who or what stopped a killed run: timeout or user:<id>
	KilledAt   time.Time
	Exit       int
	HasExit    bool
	OutputHash string
	Created    time.Time
	Updated    time.Time
}

const jobColumns = `id, project, agent, template, image, digest, reference, request, egress, timeout, runtime, resources, command, files, secrets, services,
	state, reason, actor, decided_at, killed_by, killed_at, exit, has_exit, output_hash, created_at, updated_at`

func jsonList(list []string) string {
	if len(list) == 0 {
		return "[]"
	}
	data, _ := json.Marshal(list)
	return string(data)
}

func cleanJSONList(text string) []string {
	var list []string
	if text == "" || json.Unmarshal([]byte(text), &list) != nil || list == nil {
		return []string{}
	}
	return list
}

func jsonResources(r config.Resources) string {
	data, err := json.Marshal(r)
	if err != nil {
		return "{}"
	}
	return string(data)
}

func cleanJSONResources(text string) config.Resources {
	var r config.Resources
	if text == "" || json.Unmarshal([]byte(text), &r) != nil {
		return config.Resources{}
	}
	return r
}

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var resources, command, files, secrets, services string
	var decided, killedAt sql.NullInt64
	var hasExit int
	var created, updated int64
	if err := row.Scan(&j.ID, &j.Project, &j.Agent, &j.Template, &j.Image, &j.Digest, &j.Reference, &j.Request, &j.Egress, &j.Timeout,
		&j.Runtime, &resources, &command, &files, &secrets, &services, &j.State, &j.Reason, &j.Actor, &decided, &j.KilledBy, &killedAt, &j.Exit, &hasExit,
		&j.OutputHash, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, ErrNotFound
		}
		return Job{}, err
	}
	j.Command, j.Files, j.Secrets, j.Services = cleanJSONList(command), cleanJSONList(files), cleanJSONList(secrets), cleanJSONList(services)
	j.Resources = cleanJSONResources(resources)
	if decided.Valid {
		j.DecidedAt = time.UnixMilli(decided.Int64).UTC()
	}
	if killedAt.Valid {
		j.KilledAt = time.UnixMilli(killedAt.Int64).UTC()
	}
	j.HasExit = hasExit == 1
	j.Created, j.Updated = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return j, nil
}

// SaveJob records a job request or an update to it. A field an event did not carry keeps what the hub already knew. Created stays
// the first time the hub heard of the job. SaveJob runs on the hub's one database connection, so no transaction is needed to merge.
func (s *Store) SaveJob(ctx context.Context, j Job) error {
	if j.Created.IsZero() {
		j.Created = time.Now().UTC()
	}
	if j.Updated.IsZero() {
		j.Updated = j.Created
	}
	old, err := s.JobByID(ctx, j.Project, j.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err == nil {
		mergeJob(&j, old)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO jobs (`+jobColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project, id) DO UPDATE SET
			agent = excluded.agent, template = excluded.template, image = excluded.image, digest = excluded.digest,
			reference = excluded.reference, request = excluded.request, egress = excluded.egress, timeout = excluded.timeout, runtime = excluded.runtime,
			resources = excluded.resources,
			command = excluded.command, files = excluded.files, secrets = excluded.secrets, services = excluded.services,
			state = excluded.state, reason = excluded.reason, actor = excluded.actor, decided_at = excluded.decided_at,
			killed_by = excluded.killed_by, killed_at = excluded.killed_at,
			exit = excluded.exit, has_exit = excluded.has_exit, output_hash = excluded.output_hash,
			created_at = MIN(jobs.created_at, excluded.created_at), updated_at = excluded.updated_at`,
		j.ID, j.Project, j.Agent, j.Template, j.Image, j.Digest, j.Reference, j.Request, j.Egress, j.Timeout, j.Runtime, jsonResources(j.Resources),
		jsonList(j.Command), jsonList(j.Files), jsonList(j.Secrets), jsonList(j.Services), j.State, j.Reason, j.Actor,
		nullTime(j.DecidedAt), j.KilledBy, nullTime(j.KilledAt), j.Exit, boolInt(j.HasExit), j.OutputHash, j.Created.UnixMilli(), j.Updated.UnixMilli())
	return err
}

// mergeJob keeps what the new event did not carry from the record the hub already has.
func mergeJob(next *Job, old Job) {
	next.Created = old.Created
	if next.Agent == "" {
		next.Agent = old.Agent
	}
	if next.Template == "" {
		next.Template = old.Template
	}
	if next.Image == "" {
		next.Image = old.Image
	}
	if next.Digest == "" {
		next.Digest = old.Digest
	}
	if next.Reference == "" {
		next.Reference = old.Reference
	}
	if next.Request == "" {
		next.Request = old.Request
	}
	if next.Egress == "" {
		next.Egress = old.Egress
	}
	if next.Timeout == "" {
		next.Timeout = old.Timeout
	}
	if next.Runtime == "" {
		next.Runtime = old.Runtime
	}
	if next.Resources == (config.Resources{}) {
		next.Resources = old.Resources
	}
	if len(next.Command) == 0 {
		next.Command = old.Command
	}
	if len(next.Files) == 0 {
		next.Files = old.Files
	}
	if len(next.Secrets) == 0 {
		next.Secrets = old.Secrets
	}
	if len(next.Services) == 0 {
		next.Services = old.Services
	}
	if next.State == "" {
		next.State = old.State
	}
	if next.Reason == "" {
		next.Reason = old.Reason
	}
	if next.Actor == "" {
		next.Actor = old.Actor
	}
	if next.DecidedAt.IsZero() {
		next.DecidedAt = old.DecidedAt
	}
	if next.KilledBy == "" {
		next.KilledBy = old.KilledBy
	}
	if next.KilledAt.IsZero() {
		next.KilledAt = old.KilledAt
	}
	if !next.HasExit {
		next.Exit, next.HasExit = old.Exit, old.HasExit
	}
	if next.OutputHash == "" {
		next.OutputHash = old.OutputHash
	}
	if next.Updated.Before(old.Updated) {
		next.Updated = old.Updated
	}
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// JobByID reads one job of a project; ErrNotFound when the hub has none.
func (s *Store) JobByID(ctx context.Context, project, id string) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE project = ? AND id = ?`, project, id))
}

func (s *Store) jobs(ctx context.Context, query string, args ...any) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs `+query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports a failed read
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// JobsOf lists the latest jobs of a project, newest request first.
func (s *Store) JobsOf(ctx context.Context, project string, limit int) ([]Job, error) {
	return s.jobs(ctx, `WHERE project = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, project, limit)
}

// JobsOfAgent lists the latest job requests of one agent of a project, newest first.
func (s *Store) JobsOfAgent(ctx context.Context, project, agent string, limit int) ([]Job, error) {
	return s.jobs(ctx, `WHERE project = ? AND agent = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, project, agent, limit)
}

// PendingJobsOf lists the jobs of a project waiting for a decision, newest request first.
func (s *Store) PendingJobsOf(ctx context.Context, project string) ([]Job, error) {
	return s.jobs(ctx, `WHERE project = ? AND state IN ('pending', 'approving') ORDER BY created_at DESC, rowid DESC LIMIT 200`, project)
}

// DecideJob records a person's approval or denial of a pending job, with who, when and why (the reason is empty for an approval).
// It only changes a job still waiting for a decision: a later state (running, done) is never moved back by a slow answer. It returns
// whether the record changed.
func (s *Store) DecideJob(ctx context.Context, project, id, state, actor, reason string, at time.Time) (bool, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET state = ?, actor = ?, reason = CASE WHEN ? != '' THEN ? ELSE reason END,
		decided_at = ?, updated_at = ? WHERE project = ? AND id = ? AND state IN ('pending', 'approving')`,
		state, actor, reason, reason, at.UnixMilli(), at.UnixMilli(), project, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RecordJobKill records who asked to stop a running job, and when, in its own fields: the approval's actor and decided_at stay
// what they were, and the state does not move (the link reports the end itself).
func (s *Store) RecordJobKill(ctx context.Context, project, id, actor string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET killed_by = ?, killed_at = ?, updated_at = ? WHERE project = ? AND id = ? AND state IN ('running', 'killed')`,
		actor, at.UnixMilli(), at.UnixMilli(), project, id)
	return err
}
