CREATE TABLE users (
	id TEXT PRIMARY KEY,
	username TEXT NOT NULL UNIQUE COLLATE NOCASE, -- disabled users keep theirs: a name is never freed
	is_operator INTEGER NOT NULL DEFAULT 0,
	disabled_at INTEGER,                          -- null: enabled
	project_quota INTEGER NOT NULL DEFAULT 0,     -- how many projects they may connect; an operator is not held to it
	created_at INTEGER NOT NULL,
	last_login_at INTEGER
);
CREATE TABLE user_passwords (
	user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	hash TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE user_identities (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	issuer TEXT NOT NULL,
	subject TEXT NOT NULL,
	email TEXT NOT NULL DEFAULT '',
	email_verified INTEGER NOT NULL DEFAULT 0,
	name TEXT NOT NULL DEFAULT '',
	preferred_username TEXT NOT NULL DEFAULT '',
	picture_url TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_login_at INTEGER NOT NULL,
	UNIQUE (issuer, subject),
	UNIQUE (user_id, issuer)
);
-- A project is a registration: a link that presented a key and a link code (projects.go). Its id is what everything else is keyed by.
CREATE TABLE projects (
	id TEXT PRIMARY KEY,
	key BLOB NOT NULL UNIQUE,             -- the link's public key, which is how the hub knows it
	name TEXT NOT NULL,                   -- as the link says: two projects may have the same one
	host TEXT NOT NULL DEFAULT '',        -- the machine it says it runs on
	release TEXT NOT NULL DEFAULT '',     -- the egzo it says it runs
	templates TEXT NOT NULL DEFAULT '[]', -- JSON, what it said when it registered
	state TEXT NOT NULL,                  -- approved or revoked
	owner TEXT REFERENCES users(id) ON DELETE SET NULL, -- who made the code it came with
	message TEXT NOT NULL DEFAULT '',     -- why it was revoked
	created_at INTEGER NOT NULL,
	decided_at INTEGER,
	offline_since INTEGER                 -- Unix milliseconds; null while its link is connected
);
CREATE INDEX projects_state ON projects (state, created_at);
-- Every agent the hub saw in a project, removed or not (agents.go): what every agent reference points to, and how the hub names an agent
-- that is gone. An agent is its instance id: a name can come back, an id never does.
-- Keyed by project too: a project speaks for itself only, and an id one project reports never names another project's agent.
CREATE TABLE agents (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	id TEXT NOT NULL,                     -- the instance id
	name TEXT NOT NULL,                   -- for people to read: another agent of the project may have it later
	template TEXT NOT NULL DEFAULT '',
	owner TEXT NOT NULL DEFAULT '',       -- who it works for in the end (links.Agent.Owner): who may see its history depends on it
	git_name TEXT NOT NULL DEFAULT '',    -- the commit identity fixed at spawn (links.Agent.GitName, GitEmail, GitCoAuthor)
	git_email TEXT NOT NULL DEFAULT '',
	git_coauthor INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,          -- Unix milliseconds: when the hub first saw it
	removed_at INTEGER,                   -- Unix milliseconds; null while the project has it
	PRIMARY KEY (project, id)
);
CREATE INDEX agents_project ON agents (project, name);
CREATE INDEX agents_owner ON agents (owner); -- a person's agents, on their profile
-- A link code is what lets a project register: a person with quota makes one, and the project presents it, once (linkcodes.go).
CREATE TABLE link_codes (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,            -- SHA-256 of the code: the code itself is shown once and kept nowhere
	created_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE grants (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	PRIMARY KEY (project, user_id)
);
-- An invite is what lets a person in: one code, good once, that grants a role on a project or the flags on a user (invites.go).
CREATE TABLE invites (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,            -- SHA-256 of the code: the code itself is shown once and kept nowhere
	created_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	project TEXT REFERENCES projects(id) ON DELETE CASCADE, -- null: it grants the flags below
	role TEXT NOT NULL DEFAULT '',
	operator INTEGER NOT NULL DEFAULT 0,
	project_quota INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE sessions (
	token_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	method TEXT NOT NULL CHECK (method IN ('password', 'identity')),
	identity_id TEXT REFERENCES user_identities(id) ON DELETE CASCADE, -- set for an identity
	expires_at INTEGER NOT NULL
);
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
	client TEXT NOT NULL DEFAULT ''  -- the address the request came from, as far as the hub can tell (publicurl.ClientIP)
);
CREATE INDEX audit_project ON audit (project, id);
CREATE INDEX audit_actor ON audit (actor, id); -- what a person did, on their profile
-- What the proxies denied, grouped: one row per instance, protocol, host and reason code (docs/hub.md, "Network").
CREATE TABLE denials (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL,              -- '' when the proxy could not tell who it was
	protocol TEXT NOT NULL,
	host TEXT NOT NULL,
	code TEXT NOT NULL,
	event TEXT NOT NULL,                 -- the step that was refused or failed
	decision TEXT NOT NULL,              -- deny or error
	claimed_agent_id TEXT NOT NULL DEFAULT '', -- the agent the client's proxy credentials named, proved or not
	client TEXT NOT NULL DEFAULT '',     -- the address of the latest one
	user_agent TEXT NOT NULL DEFAULT '', -- what the latest client said it was
	actor TEXT NOT NULL DEFAULT '',      -- who spawned the agent, when the hub knew it
	profile TEXT NOT NULL DEFAULT '',
	server TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',       -- the latest reason, for people
	count INTEGER NOT NULL,
	first_at INTEGER NOT NULL,           -- Unix milliseconds
	last_at INTEGER NOT NULL,
	fixed_at INTEGER,                    -- the same instance got through since the last one
	PRIMARY KEY (project, agent_id, claimed_agent_id, protocol, host, code)
);
CREATE INDEX denials_recent ON denials (project, last_at);
-- What the hub did on the projects, and how it went (hub/internal/hub/tasks.go). Times are Unix milliseconds.
CREATE TABLE tasks (
	id TEXT PRIMARY KEY,
	verb TEXT NOT NULL,                  -- spawn, start, stop or rm
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL DEFAULT '',   -- '' until a spawn made the agent
	name TEXT NOT NULL DEFAULT '',       -- the agent's when the task started, a spawn's the name asked for: for people to read
	template TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL,
	state TEXT NOT NULL,                 -- running, done, failed or interrupted
	step TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL,
	ended_at INTEGER,
	dismissed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX tasks_project ON tasks (project, started_at);
CREATE INDEX tasks_open ON tasks (state, dismissed);
-- How far the hub read each project's audit trail: the time of the last event it handled.
CREATE TABLE audit_cursors (
	project TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	at INTEGER NOT NULL                  -- Unix nanoseconds
);
-- How each service's credential went, from the requests the proxy set it on (docs/hub.md, "Services").
-- Times are Unix milliseconds, 0 for never.
CREATE TABLE service_uses (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	service TEXT NOT NULL,
	last_used INTEGER NOT NULL,          -- any answer to a request the credential went with
	last_ok INTEGER NOT NULL,            -- an answer under 400
	last_rejected INTEGER NOT NULL,      -- a 401 or a 403
	rejected_status INTEGER NOT NULL,    -- which of the two, the last time
	PRIMARY KEY (project, service)
);
-- How far the hub read each project's events: the sequence number of the last event it handled.
CREATE TABLE event_cursors (
	project TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL
);
-- Every message of a project the events feed carried (messages.go): the hub's record of who asked what, shown in an agent's activity and
-- its chat. Kept as long as the hub knows the project.
CREATE TABLE messages (
	id TEXT PRIMARY KEY,                 -- the message's id
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	at INTEGER NOT NULL,                 -- Unix milliseconds
	sender TEXT NOT NULL,                -- agent:<id>, user:<id>, operator or egzo
	recipient TEXT NOT NULL,
	kind TEXT NOT NULL,                  -- request, question, resolution, update
	subject TEXT NOT NULL,
	text TEXT NOT NULL,
	re TEXT NOT NULL DEFAULT '',         -- the message it answers or is part of
	choices TEXT NOT NULL DEFAULT '',    -- JSON
	outcome TEXT NOT NULL DEFAULT '',    -- a resolution's; for a request or question, how it was resolved
	resolved_at INTEGER                  -- a request or question, once resolved
);
CREATE INDEX messages_sender ON messages (project, sender, at);
CREATE INDEX messages_recipient ON messages (project, recipient, at);
CREATE INDEX messages_inbox ON messages (recipient, at); -- a person's inbox, across projects
CREATE INDEX messages_re ON messages (project, re);     -- what resolves a message
-- What a user archived from their inbox: an agent's reply or update on a request they sent (messages.go).
CREATE TABLE message_archives (
	id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
	archived_at INTEGER NOT NULL      -- Unix milliseconds
);
-- Inbox archives the project's control sidecar has not been told about yet: a project offline or a link without messages when
-- the person archived gets them on reconnect (messages.go).
CREATE TABLE message_archive_sync (
	id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	actor TEXT NOT NULL,              -- user:<id>, who archived it
	at INTEGER NOT NULL               -- Unix milliseconds
);
CREATE INDEX message_archive_sync_project ON message_archive_sync (project, at);
-- A person signed in to a preview (previews.go): they end with the hub session they came from.
CREATE TABLE preview_tickets (
	token_hash TEXT PRIMARY KEY,
	session_hash TEXT NOT NULL REFERENCES sessions(token_hash) ON DELETE CASCADE,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	preview TEXT NOT NULL,
	path TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE preview_sessions (
	token_hash TEXT PRIMARY KEY,
	session_hash TEXT NOT NULL REFERENCES sessions(token_hash) ON DELETE CASCADE,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	preview TEXT NOT NULL
);
-- The job requests agents make, and how people decide them (hub/internal/hub/jobs.go, #367, #463). The hub hears of them from
-- the events feed, verifies the request's bundle against its hash before keeping it, and keeps the clipped output too: never a
-- secret's value is sent by the hub, but a job's output can hold a secret it printed. The record stays after the job ends.
CREATE TABLE jobs (
	id TEXT NOT NULL,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL,                 -- the agent that asked
	template TEXT NOT NULL DEFAULT '',
	image TEXT NOT NULL DEFAULT '',
	digest TEXT NOT NULL DEFAULT '',
	reference TEXT NOT NULL DEFAULT '',     -- the repository at the digest: repo@sha256:...
	request TEXT NOT NULL DEFAULT '',       -- the sha256 the approval covers
	egress TEXT NOT NULL DEFAULT '',
	timeout TEXT NOT NULL DEFAULT '',
	runtime TEXT NOT NULL DEFAULT '',
	resources TEXT NOT NULL DEFAULT '{}',   -- JSON object of the effective approved limits: cpus, memory, pids
	command TEXT NOT NULL DEFAULT '[]',    -- JSON list of argv strings
	files TEXT NOT NULL DEFAULT '[]',      -- JSON list of bundle file names
	bundle TEXT NOT NULL DEFAULT '{}',     -- JSON object of the bundle's paths to contents, kept for the audit record
	secrets TEXT NOT NULL DEFAULT '[]',    -- JSON list of secret references
	services TEXT NOT NULL DEFAULT '[]',   -- JSON list of service names
	state TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',        -- the non-denial end reason: why a killed run stopped, or why a done job did not run
	denied_reason TEXT NOT NULL DEFAULT '', -- the approver's or egzo's reason when the request was denied
	description TEXT NOT NULL DEFAULT '',   -- the agent's description of what the job does and why
	actor TEXT NOT NULL DEFAULT '',        -- who approved, denied or cancelled it: user:<id>, egzo, or agent:<id>
	decided_at INTEGER,                     -- Unix milliseconds, null until an approval, denial or cancellation
	killed_by TEXT NOT NULL DEFAULT '',    -- timeout or user:<id>: who or what stopped a killed run
	killed_at INTEGER,                      -- Unix milliseconds, null until a kill
	exit INTEGER NOT NULL DEFAULT 0,
	has_exit INTEGER NOT NULL DEFAULT 0,
	stdout TEXT NOT NULL DEFAULT '',        -- clipped output of the run: stdout, stderr, and both in engine order
	stderr TEXT NOT NULL DEFAULT '',
	output TEXT NOT NULL DEFAULT '',
	output_clipped INTEGER NOT NULL DEFAULT 0, -- a stream was cut; output is not the full hash's input
	output_hash TEXT NOT NULL DEFAULT '',   -- sha256 of all the output, even when clipped
	created_at INTEGER NOT NULL,            -- Unix milliseconds
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (project, id)
);
CREATE INDEX jobs_project ON jobs (project, created_at DESC);
CREATE INDEX jobs_agent ON jobs (project, agent_id, created_at DESC);
-- The hub's VAPID key pair for Web Push (RFC 8292): one row, made on first use. The private scalar and public point are base64url.
CREATE TABLE push_vapid (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	private_key TEXT NOT NULL,
	public_key TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
-- One browser's Web Push subscription, opted in by a user (docs/hub.md, "Notifications"). An endpoint belongs to one browser and one user.
-- Times are Unix milliseconds: created_at is the subscribed date, last_success_at and last_failure_at the latest delivery outcomes.
CREATE TABLE push_subscriptions (
	id TEXT PRIMARY KEY,
	endpoint TEXT NOT NULL UNIQUE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	p256dh TEXT NOT NULL,
	auth TEXT NOT NULL,
	user_agent TEXT NOT NULL DEFAULT '',        -- the full User-Agent of the request that subscribed
	created_at INTEGER NOT NULL,
	last_success_at INTEGER NOT NULL DEFAULT 0, -- 0: never delivered
	last_failure_at INTEGER NOT NULL DEFAULT 0, -- 0: never failed
	last_failure_status INTEGER NOT NULL DEFAULT 0 -- HTTP status of the last failure; 0: transport error
);
CREATE INDEX push_subscriptions_user ON push_subscriptions (user_id);
