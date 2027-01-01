-- The tables of a hub of egzo 0.21.2, schema version 15.
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	username TEXT NOT NULL UNIQUE COLLATE NOCASE,
	is_operator INTEGER NOT NULL DEFAULT 0,
	disabled_at INTEGER,
	project_quota INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	last_login_at INTEGER
);
CREATE TABLE IF NOT EXISTS user_passwords (
	user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	hash TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS user_identities (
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
CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	key BLOB NOT NULL UNIQUE,
	name TEXT NOT NULL,
	host TEXT NOT NULL DEFAULT '',
	release TEXT NOT NULL DEFAULT '',
	templates TEXT NOT NULL DEFAULT '[]',
	state TEXT NOT NULL,
	owner TEXT REFERENCES users(id) ON DELETE SET NULL,
	message TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	decided_at INTEGER,
	offline_since INTEGER
);
CREATE INDEX IF NOT EXISTS projects_state ON projects (state, created_at);
CREATE TABLE IF NOT EXISTS agents (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	id TEXT NOT NULL,
	name TEXT NOT NULL,
	template TEXT NOT NULL DEFAULT '',
	owner TEXT NOT NULL DEFAULT '',
	git_name TEXT NOT NULL DEFAULT '',
	git_email TEXT NOT NULL DEFAULT '',
	git_coauthor INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	removed_at INTEGER,
	PRIMARY KEY (project, id)
);
CREATE INDEX IF NOT EXISTS agents_project ON agents (project, name);
CREATE INDEX IF NOT EXISTS agents_owner ON agents (owner);
CREATE TABLE IF NOT EXISTS link_codes (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,
	created_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS grants (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	PRIMARY KEY (project, user_id)
);
CREATE TABLE IF NOT EXISTS invites (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,
	created_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	project TEXT REFERENCES projects(id) ON DELETE CASCADE,
	role TEXT NOT NULL DEFAULT '',
	operator INTEGER NOT NULL DEFAULT 0,
	project_quota INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	method TEXT NOT NULL CHECK (method IN ('password', 'identity')),
	identity_id TEXT REFERENCES user_identities(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS audit (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	at INTEGER NOT NULL,
	actor TEXT NOT NULL,
	action TEXT NOT NULL,
	project TEXT NOT NULL DEFAULT '',
	agent_id TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	allowed INTEGER NOT NULL,
	client TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_project ON audit (project, id);
CREATE INDEX IF NOT EXISTS audit_actor ON audit (actor, id);
CREATE TABLE IF NOT EXISTS denials (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL,
	protocol TEXT NOT NULL,
	host TEXT NOT NULL,
	code TEXT NOT NULL,
	event TEXT NOT NULL,
	decision TEXT NOT NULL,
	claimed_agent_id TEXT NOT NULL DEFAULT '',
	client TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL DEFAULT '',
	profile TEXT NOT NULL DEFAULT '',
	server TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	count INTEGER NOT NULL,
	first_at INTEGER NOT NULL,
	last_at INTEGER NOT NULL,
	fixed_at INTEGER,
	PRIMARY KEY (project, agent_id, claimed_agent_id, protocol, host, code)
);
CREATE INDEX IF NOT EXISTS denials_recent ON denials (project, last_at);
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	verb TEXT NOT NULL,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '',
	template TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL,
	state TEXT NOT NULL,
	step TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL,
	ended_at INTEGER,
	dismissed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS tasks_project ON tasks (project, started_at);
CREATE INDEX IF NOT EXISTS tasks_open ON tasks (state, dismissed);
CREATE TABLE IF NOT EXISTS audit_cursors (
	project TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS service_uses (
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	service TEXT NOT NULL,
	last_used INTEGER NOT NULL,
	last_ok INTEGER NOT NULL,
	last_rejected INTEGER NOT NULL,
	rejected_status INTEGER NOT NULL,
	PRIMARY KEY (project, service)
);
CREATE TABLE IF NOT EXISTS event_cursors (
	project TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
	id TEXT PRIMARY KEY,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	at INTEGER NOT NULL,
	sender TEXT NOT NULL,
	recipient TEXT NOT NULL,
	kind TEXT NOT NULL,
	subject TEXT NOT NULL,
	text TEXT NOT NULL,
	re TEXT NOT NULL DEFAULT '',
	choices TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL DEFAULT '',
	resolved_at INTEGER
);
CREATE INDEX IF NOT EXISTS messages_sender ON messages (project, sender, at);
CREATE INDEX IF NOT EXISTS messages_recipient ON messages (project, recipient, at);
CREATE INDEX IF NOT EXISTS messages_inbox ON messages (recipient, at);
CREATE INDEX IF NOT EXISTS messages_re ON messages (project, re);
CREATE TABLE IF NOT EXISTS preview_tickets (
	token_hash TEXT PRIMARY KEY,
	session_hash TEXT NOT NULL REFERENCES sessions(token_hash) ON DELETE CASCADE,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	preview TEXT NOT NULL,
	path TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS preview_sessions (
	token_hash TEXT PRIMARY KEY,
	session_hash TEXT NOT NULL REFERENCES sessions(token_hash) ON DELETE CASCADE,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	preview TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS jobs (
	id TEXT NOT NULL,
	project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL,
	template TEXT NOT NULL DEFAULT '',
	image TEXT NOT NULL DEFAULT '',
	digest TEXT NOT NULL DEFAULT '',
	reference TEXT NOT NULL DEFAULT '',
	request TEXT NOT NULL DEFAULT '',
	egress TEXT NOT NULL DEFAULT '',
	timeout TEXT NOT NULL DEFAULT '',
	runtime TEXT NOT NULL DEFAULT '',
	resources TEXT NOT NULL DEFAULT '{}',
	command TEXT NOT NULL DEFAULT '[]',
	files TEXT NOT NULL DEFAULT '[]',
	bundle TEXT NOT NULL DEFAULT '{}',
	secrets TEXT NOT NULL DEFAULT '[]',
	services TEXT NOT NULL DEFAULT '[]',
	state TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	denied_reason TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL DEFAULT '',
	decided_at INTEGER,
	killed_by TEXT NOT NULL DEFAULT '',
	killed_at INTEGER,
	exit INTEGER NOT NULL DEFAULT 0,
	has_exit INTEGER NOT NULL DEFAULT 0,
	stdout TEXT NOT NULL DEFAULT '',
	stderr TEXT NOT NULL DEFAULT '',
	output TEXT NOT NULL DEFAULT '',
	output_clipped INTEGER NOT NULL DEFAULT 0,
	output_hash TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (project, id)
);
CREATE INDEX IF NOT EXISTS jobs_project ON jobs (project, created_at DESC);
CREATE INDEX IF NOT EXISTS jobs_agent ON jobs (project, agent_id, created_at DESC);
CREATE TABLE IF NOT EXISTS push_vapid (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	private_key TEXT NOT NULL,
	public_key TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS push_subscriptions (
	id TEXT PRIMARY KEY,
	endpoint TEXT NOT NULL UNIQUE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	p256dh TEXT NOT NULL,
	auth TEXT NOT NULL,
	user_agent TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_success_at INTEGER NOT NULL DEFAULT 0,
	last_failure_at INTEGER NOT NULL DEFAULT 0,
	last_failure_status INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS push_subscriptions_user ON push_subscriptions (user_id);
