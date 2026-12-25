package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/egzo-ai/egzo/internal/config"
)

// Job is one job request of a project, as the hub heard of it from the events feed and as people decided it (#367, #463). It
// holds names, the command, the request hash, the description, any denial or end reason, the bundle for the audit record, and the
// clipped output of the run.
type Job struct {
	ID            string
	Project       string
	AgentID       string // the agent that asked
	Template      string
	Image         string
	Digest        string
	Reference     string // the repository at the digest: repo@sha256:...
	Request       string // the sha256 the approval covers
	Egress        string
	Timeout       string
	Runtime       string
	Resources     config.Resources // the effective approved limits (pids always resolved): part of the approval
	Command       []string
	Files         []string          // the bundle's paths
	Bundle        map[string]string // the bundle's contents, verified against Request before stored
	Secrets       []string
	Services      []string
	State         string
	Reason        string // non-denial end reason: why a killed run stopped, or why a done job did not run
	DeniedReason  string // the approver's or egzo's reason when the request was denied
	Description   string // the agent's description of what the job does and why
	Actor         string // who approved, denied or cancelled it: user:<id>, egzo or agent:<id>
	DecidedAt     time.Time
	KilledBy      string // who or what stopped a killed run: timeout or user:<id>
	KilledAt      time.Time
	Exit          int
	HasExit       bool
	Stdout        string // clipped output of the run: stdout, stderr, and both in engine order
	Stderr        string
	Output        string
	OutputClipped bool // a stream was cut; Output is not the hash's full input
	OutputHash    string
	Created       time.Time
	Updated       time.Time
}

const jobColumns = `id, project, agent_id, template, image, digest, reference, request, egress, timeout, runtime, resources, command, files, bundle, secrets, services,
	state, reason, denied_reason, description, actor, decided_at, killed_by, killed_at, exit, has_exit, stdout, stderr, output, output_clipped,
	output_hash, created_at, updated_at`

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

func jsonBundle(bundle map[string]string) string {
	if len(bundle) == 0 {
		return "{}"
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		return "{}"
	}
	return string(data)
}

func cleanJSONBundle(text string) map[string]string {
	var bundle map[string]string
	if text == "" || json.Unmarshal([]byte(text), &bundle) != nil || len(bundle) == 0 {
		return nil
	}
	return bundle
}

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var resources, command, files, bundle, secrets, services string
	var decided, killedAt sql.NullInt64
	var hasExit, outputClipped int
	var created, updated int64
	if err := row.Scan(&j.ID, &j.Project, &j.AgentID, &j.Template, &j.Image, &j.Digest, &j.Reference, &j.Request, &j.Egress, &j.Timeout,
		&j.Runtime, &resources, &command, &files, &bundle, &secrets, &services, &j.State, &j.Reason, &j.DeniedReason, &j.Description, &j.Actor, &decided, &j.KilledBy, &killedAt, &j.Exit, &hasExit,
		&j.Stdout, &j.Stderr, &j.Output, &outputClipped, &j.OutputHash, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, ErrNotFound
		}
		return Job{}, err
	}
	j.Command, j.Files, j.Secrets, j.Services = cleanJSONList(command), cleanJSONList(files), cleanJSONList(secrets), cleanJSONList(services)
	j.Bundle = cleanJSONBundle(bundle)
	j.Resources = cleanJSONResources(resources)
	j.OutputClipped = outputClipped != 0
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

// SaveJob records a job request or an update to it. Every job.* event carries a full snapshot, so the record is upserted as it
// stands; only the hub's own timestamps and the decision's actor are kept across updates. A pending request brings its own files
// and description, even none, so that what an approver reads is never an earlier request's; later states keep them.
func (s *Store) SaveJob(ctx context.Context, j Job) error {
	if j.Created.IsZero() {
		j.Created = time.Now().UTC()
	}
	if j.Updated.IsZero() {
		j.Updated = j.Created
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO jobs (`+jobColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project, id) DO UPDATE SET
			agent_id = excluded.agent_id, template = excluded.template, image = excluded.image, digest = excluded.digest,
			reference = excluded.reference, request = excluded.request, egress = excluded.egress, timeout = excluded.timeout, runtime = excluded.runtime,
			resources = excluded.resources,
			command = excluded.command, files = excluded.files,
			bundle = CASE WHEN excluded.state = 'pending' OR (excluded.bundle != '{}' AND excluded.bundle != '') THEN excluded.bundle ELSE jobs.bundle END,
			secrets = excluded.secrets, services = excluded.services,
			state = excluded.state,
			reason = CASE WHEN excluded.reason != '' THEN excluded.reason ELSE jobs.reason END,
			denied_reason = CASE WHEN excluded.denied_reason != '' THEN excluded.denied_reason ELSE jobs.denied_reason END,
			description = CASE WHEN excluded.state = 'pending' OR excluded.description != '' THEN excluded.description ELSE jobs.description END,
			actor = CASE WHEN excluded.actor != '' THEN excluded.actor ELSE jobs.actor END,
			decided_at = CASE WHEN excluded.decided_at IS NOT NULL THEN excluded.decided_at ELSE jobs.decided_at END,
			killed_by = excluded.killed_by,
			killed_at = CASE WHEN excluded.killed_at IS NOT NULL THEN excluded.killed_at ELSE jobs.killed_at END,
			exit = excluded.exit, has_exit = excluded.has_exit,
			stdout = CASE WHEN excluded.stdout != '' THEN excluded.stdout ELSE jobs.stdout END,
			stderr = CASE WHEN excluded.stderr != '' THEN excluded.stderr ELSE jobs.stderr END,
			output = CASE WHEN excluded.output != '' THEN excluded.output ELSE jobs.output END,
			output_clipped = CASE WHEN excluded.output_clipped != 0 THEN excluded.output_clipped ELSE jobs.output_clipped END,
			output_hash = CASE WHEN excluded.output_hash != '' THEN excluded.output_hash ELSE jobs.output_hash END,
			created_at = MIN(jobs.created_at, excluded.created_at),
			updated_at = MAX(jobs.updated_at, excluded.updated_at)
		WHERE `+jobStateRank("excluded.state")+` > `+jobStateRank("jobs.state")+`
			OR (`+jobStateRank("excluded.state")+` = `+jobStateRank("jobs.state")+` AND excluded.updated_at >= jobs.updated_at)`,
		j.ID, j.Project, j.AgentID, j.Template, j.Image, j.Digest, j.Reference, j.Request, j.Egress, j.Timeout, j.Runtime, jsonResources(j.Resources),
		jsonList(j.Command), jsonList(j.Files), jsonBundle(j.Bundle), jsonList(j.Secrets), jsonList(j.Services), j.State, j.Reason, j.DeniedReason, j.Description, j.Actor,
		nullTime(j.DecidedAt), j.KilledBy, nullTime(j.KilledAt), j.Exit, boolInt(j.HasExit), j.Stdout, j.Stderr, j.Output, boolInt(j.OutputClipped), j.OutputHash,
		j.Created.UnixMilli(), j.Updated.UnixMilli())
	return err
}

// jobStateRank is the order of the job states, as SQL: a snapshot may advance the state, or update the
// same state, but an out-of-order or replayed older one may not move it backwards.
func jobStateRank(column string) string {
	return `CASE ` + column + ` WHEN 'pending' THEN 0 WHEN 'approving' THEN 1 WHEN 'approved' THEN 2 WHEN 'running' THEN 3
		WHEN 'done' THEN 4 WHEN 'denied' THEN 4 WHEN 'cancelled' THEN 4 WHEN 'killed' THEN 4 ELSE -1 END`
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
	return s.jobs(ctx, `WHERE project = ? AND agent_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, project, agent, limit)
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
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET state = ?, actor = ?, denied_reason = CASE WHEN ? != '' THEN ? ELSE denied_reason END,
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
