-- The schema as it stood when state.db moved to versioned migrations. A new
-- database is built from this file and the ones after it. A database from an
-- older build is brought here by the legacy step in legacy.go, which also
-- carries why each column exists, and is then stamped at this version without
-- running it. TestBaselineMatchesTheLegacySchema holds the two to the same
-- schema.

-- +goose Up
CREATE TABLE sessions (
	id                        TEXT PRIMARY KEY,
	name                      TEXT NOT NULL,
	tool                      TEXT NOT NULL,
	cwd                       TEXT NOT NULL,
	group_name                TEXT NOT NULL,
	status                    TEXT NOT NULL,
	archived                  INTEGER NOT NULL DEFAULT 0,
	created_at                INTEGER NOT NULL,
	last_status_at            INTEGER NOT NULL,
	agent_session_id          TEXT NOT NULL DEFAULT '',
	pending_inputs            TEXT NOT NULL DEFAULT '[]',
	pending_claimed           INTEGER NOT NULL DEFAULT 0,
	launch_prompt             TEXT NOT NULL DEFAULT '',
	model                     TEXT NOT NULL DEFAULT '',
	account                   TEXT NOT NULL DEFAULT '',
	sort_order                INTEGER NOT NULL DEFAULT 0,
	acked                     INTEGER NOT NULL DEFAULT 0,
	snapshot                  TEXT NOT NULL DEFAULT '',
	worktree_repo             TEXT NOT NULL DEFAULT '',
	worktree_branch           TEXT NOT NULL DEFAULT '',
	agent_launched_at         INTEGER NOT NULL DEFAULT 0,
	retired_agent_session_id  TEXT NOT NULL DEFAULT '',
	parent_id                 TEXT NOT NULL DEFAULT '',
	spawned_by                TEXT NOT NULL DEFAULT '',
	tmux_socket               TEXT NOT NULL DEFAULT '',
	tmux_pane_id              TEXT NOT NULL DEFAULT '',
	name_source               TEXT NOT NULL DEFAULT 'user',
	archived_at               INTEGER NOT NULL DEFAULT 0,
	priority                  INTEGER NOT NULL DEFAULT 0,
	priority_tier             TEXT NOT NULL DEFAULT '',
	role                      TEXT NOT NULL DEFAULT '',
	replaced_by               TEXT NOT NULL DEFAULT '',
	keep_child                INTEGER NOT NULL DEFAULT 0,
	spawner_read_at           INTEGER NOT NULL DEFAULT 0,
	provider                  TEXT NOT NULL DEFAULT '',
	muted                     INTEGER NOT NULL DEFAULT 0,
	muted_until               INTEGER NOT NULL DEFAULT 0,
	skip_permissions          INTEGER NOT NULL DEFAULT 0,
	children_skip_permissions INTEGER NOT NULL DEFAULT 0,
	operator_at               INTEGER NOT NULL DEFAULT 0,
	provider_fallback_from    TEXT NOT NULL DEFAULT '',
	effort                    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE groups (
	name          TEXT PRIMARY KEY,
	sort_order    INTEGER NOT NULL DEFAULT 0,
	path          TEXT NOT NULL DEFAULT '',
	archived      INTEGER NOT NULL DEFAULT 0,
	worktree      TEXT NOT NULL DEFAULT '',
	priority      INTEGER NOT NULL DEFAULT 0,
	priority_tier TEXT NOT NULL DEFAULT '',
	pin_path      INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE child_archives (
	parent_id TEXT PRIMARY KEY,
	done      INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE session_inbox (
	id                     INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id             TEXT    NOT NULL,
	sender_id              TEXT    NOT NULL,
	sender_name            TEXT    NOT NULL,
	body                   TEXT    NOT NULL,
	fingerprint            TEXT    NOT NULL,
	sent_at                INTEGER NOT NULL,
	claimed_at             INTEGER NOT NULL DEFAULT 0,
	delivered_at           INTEGER NOT NULL DEFAULT 0,
	read_at                INTEGER NOT NULL DEFAULT 0,
	dropped_at             INTEGER NOT NULL DEFAULT 0,
	subject                TEXT NOT NULL DEFAULT '',
	superseded_by          INTEGER NOT NULL DEFAULT 0,
	interrupt              INTEGER NOT NULL DEFAULT 0,
	drop_reason            TEXT NOT NULL DEFAULT '',
	conversation_digest    TEXT NOT NULL DEFAULT '',
	in_reply_to_message_id INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX session_inbox_queue ON session_inbox (session_id, delivered_at, id);
CREATE INDEX session_inbox_sender ON session_inbox (session_id, sender_id, sent_at);
CREATE INDEX session_inbox_reply ON session_inbox (in_reply_to_message_id, id) WHERE in_reply_to_message_id != 0;
CREATE INDEX session_inbox_subject ON session_inbox (session_id, sender_id, subject, delivered_at);

CREATE TABLE child_rests (
	child_id   TEXT PRIMARY KEY,
	parent_id  TEXT NOT NULL,
	child_name TEXT NOT NULL,
	body       TEXT NOT NULL,
	quiet      INTEGER NOT NULL
);

CREATE TABLE tasks (
	id               TEXT PRIMARY KEY,
	title            TEXT NOT NULL,
	body             TEXT NOT NULL DEFAULT '',
	owner_session_id TEXT NOT NULL DEFAULT '',
	state            TEXT NOT NULL DEFAULT 'pending',
	created_at       INTEGER NOT NULL DEFAULT 0,
	updated_at       INTEGER NOT NULL DEFAULT 0,
	created_by       TEXT NOT NULL DEFAULT '',
	assignee         TEXT NOT NULL DEFAULT '',
	note             TEXT NOT NULL DEFAULT ''
);
CREATE INDEX tasks_claimable ON tasks (state, created_at);

CREATE TABLE task_deps (
	task_id       TEXT NOT NULL,
	depends_on_id TEXT NOT NULL,
	PRIMARY KEY (task_id, depends_on_id)
);
CREATE INDEX task_deps_reverse ON task_deps (depends_on_id);

CREATE TABLE file_reservations (
	id            TEXT    PRIMARY KEY,
	session_id    TEXT    NOT NULL,
	pattern       TEXT    NOT NULL,
	mode          TEXT    NOT NULL DEFAULT 'exclusive',
	note          TEXT    NOT NULL DEFAULT '',
	acquired_at   INTEGER NOT NULL DEFAULT 0,
	expires_at    INTEGER NOT NULL DEFAULT 0,
	resolved_path TEXT NOT NULL DEFAULT '',
	match_glob    TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX file_reservations_holder ON file_reservations (session_id, pattern);
CREATE INDEX file_reservations_live ON file_reservations (expires_at);

CREATE TABLE session_prs (
	session_id TEXT NOT NULL,
	url        TEXT NOT NULL,
	first_seen INTEGER NOT NULL,
	PRIMARY KEY (session_id, url)
);

CREATE TABLE session_work (
	session_id  TEXT NOT NULL,
	source      TEXT NOT NULL,
	kind        TEXT NOT NULL,
	item_id     TEXT NOT NULL,
	url         TEXT NOT NULL,
	title       TEXT NOT NULL DEFAULT '',
	first_seen  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	attached_by TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (session_id, source, kind, item_id)
);

CREATE TABLE work_seen (
	key     TEXT PRIMARY KEY,
	seen_at INTEGER NOT NULL
);

CREATE TABLE forge_prs (
	key            TEXT PRIMARY KEY,
	repo           TEXT NOT NULL,
	number         INTEGER NOT NULL,
	title          TEXT NOT NULL DEFAULT '',
	state          TEXT NOT NULL DEFAULT '',
	checks         TEXT NOT NULL DEFAULT '',
	review         TEXT NOT NULL DEFAULT '',
	url            TEXT NOT NULL DEFAULT '',
	mergeable      INTEGER NOT NULL DEFAULT 1,
	head_ref       TEXT NOT NULL DEFAULT '',
	failing_checks INTEGER NOT NULL DEFAULT 0,
	fetched_at     INTEGER NOT NULL DEFAULT 0,
	updated_at     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE forge_tickets (
	key        TEXT PRIMARY KEY,
	identifier TEXT NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	state      TEXT NOT NULL DEFAULT '',
	state_type TEXT NOT NULL DEFAULT '',
	assignee   TEXT NOT NULL DEFAULT '',
	url        TEXT NOT NULL DEFAULT '',
	fetched_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX forge_prs_age ON forge_prs (fetched_at);
CREATE INDEX forge_tickets_age ON forge_tickets (fetched_at);

CREATE TABLE replace_holds (
	fresh_id   TEXT PRIMARY KEY,
	old_id     TEXT NOT NULL,
	owner      TEXT NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE session_ends (
	session_id TEXT PRIMARY KEY,
	reason     TEXT NOT NULL,
	launched   INTEGER NOT NULL,
	ended_at   INTEGER NOT NULL,
	rested_at  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE dialog_answers (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	target_session       TEXT NOT NULL,
	target_tool_use_id   TEXT NOT NULL,
	question_hash        TEXT NOT NULL,
	answer               TEXT NOT NULL,
	by_session           TEXT NOT NULL,
	mode                 TEXT NOT NULL,
	evidence_tool_use_id TEXT NOT NULL DEFAULT '',
	created_at           INTEGER NOT NULL,
	state                TEXT NOT NULL
);
CREATE INDEX dialog_answers_target ON dialog_answers (target_session, target_tool_use_id);
CREATE UNIQUE INDEX dialog_answers_evidence ON dialog_answers (evidence_tool_use_id, question_hash) WHERE evidence_tool_use_id != '';

CREATE TABLE native_approvals (
	session_id TEXT NOT NULL,
	version    TEXT NOT NULL,
	signature  TEXT NOT NULL,
	observed   INTEGER NOT NULL,
	state      TEXT NOT NULL,
	evidence   TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (session_id, version)
);

CREATE TABLE seal_uses (
	message_id INTEGER PRIMARY KEY,
	session_id TEXT NOT NULL,
	used_at    INTEGER NOT NULL
);

CREATE TABLE relay_attestations (
	nonce                TEXT PRIMARY KEY,
	message_id           INTEGER NOT NULL UNIQUE,
	target_session       TEXT NOT NULL,
	by_session           TEXT NOT NULL,
	evidence_tool_use_id TEXT NOT NULL,
	header               TEXT NOT NULL,
	question             TEXT NOT NULL,
	options              TEXT NOT NULL,
	answer               TEXT NOT NULL,
	answered_at          INTEGER NOT NULL,
	created_at           INTEGER NOT NULL,
	spent_at             INTEGER NOT NULL DEFAULT 0,
	noted_at             INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE permission_grants (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id           TEXT NOT NULL,
	kind                 TEXT NOT NULL,
	value                TEXT NOT NULL,
	by_session           TEXT NOT NULL,
	evidence_tool_use_id TEXT NOT NULL,
	created_at           INTEGER NOT NULL,
	revoked_at           INTEGER NOT NULL DEFAULT 0,
	revoked_by           TEXT NOT NULL DEFAULT '',
	question_hash        TEXT NOT NULL DEFAULT '',
	expires_at           INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX permission_grants_active ON permission_grants (session_id, kind, value) WHERE revoked_at = 0;

CREATE TABLE review_requests (
	repo         TEXT NOT NULL,
	number       INTEGER NOT NULL,
	trigger      TEXT NOT NULL,
	trigger_id   TEXT NOT NULL,
	title        TEXT NOT NULL DEFAULT '',
	author       TEXT NOT NULL DEFAULT '',
	url          TEXT NOT NULL DEFAULT '',
	head_sha     TEXT NOT NULL DEFAULT '',
	draft        INTEGER NOT NULL DEFAULT 0,
	additions    INTEGER NOT NULL DEFAULT 0,
	deletions    INTEGER NOT NULL DEFAULT 0,
	changed      INTEGER NOT NULL DEFAULT 0,
	checks       TEXT NOT NULL DEFAULT '',
	triggered_at INTEGER NOT NULL DEFAULT 0,
	state        TEXT NOT NULL DEFAULT 'pending',
	session_id   TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	session_head TEXT NOT NULL DEFAULT '',
	difficulty   TEXT NOT NULL DEFAULT '',
	base_ref     TEXT NOT NULL DEFAULT '',
	conflicting  INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (repo, number, trigger, trigger_id)
);

CREATE TABLE review_drafts (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	repo         TEXT NOT NULL,
	number       INTEGER NOT NULL,
	head_sha     TEXT NOT NULL DEFAULT '',
	path         TEXT NOT NULL,
	line         INTEGER NOT NULL,
	side         TEXT NOT NULL DEFAULT 'RIGHT',
	body         TEXT NOT NULL,
	kind         TEXT NOT NULL DEFAULT 'finding',
	context      TEXT NOT NULL DEFAULT '',
	author       TEXT NOT NULL,
	session_id   TEXT NOT NULL DEFAULT '',
	state        TEXT NOT NULL DEFAULT 'proposed',
	submitted_at INTEGER NOT NULL DEFAULT 0,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
);
CREATE INDEX review_drafts_pr ON review_drafts (repo, number);

CREATE INDEX sessions_replaced_by ON sessions (replaced_by);
CREATE INDEX sessions_list ON sessions (archived, group_name, sort_order, created_at);

CREATE TABLE token_events (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	at         INTEGER NOT NULL,
	feature    TEXT NOT NULL,
	detail     TEXT NOT NULL DEFAULT '',
	sender     TEXT NOT NULL DEFAULT '',
	receiver   TEXT NOT NULL DEFAULT '',
	message_id INTEGER NOT NULL DEFAULT 0,
	chars      INTEGER NOT NULL,
	tokens     INTEGER NOT NULL
);
CREATE INDEX token_events_at ON token_events (at);

CREATE TABLE cache_wakes (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	at             INTEGER NOT NULL,
	receiver       TEXT NOT NULL,
	sender         TEXT NOT NULL DEFAULT '',
	feature        TEXT NOT NULL,
	message_id     INTEGER NOT NULL DEFAULT 0,
	idle_s         INTEGER NOT NULL,
	transcript     TEXT NOT NULL DEFAULT '',
	offset_bytes   INTEGER NOT NULL DEFAULT 0,
	state          INTEGER NOT NULL DEFAULT 0,
	cache_creation INTEGER NOT NULL DEFAULT 0,
	cache_read     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX cache_wakes_at ON cache_wakes (at);

CREATE TABLE pi_gate_blocks (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	at       INTEGER NOT NULL,
	session  TEXT NOT NULL DEFAULT '',
	shape    TEXT NOT NULL,
	tool     TEXT NOT NULL,
	input    TEXT NOT NULL DEFAULT '{}',
	cwd      TEXT NOT NULL DEFAULT '',
	decision TEXT NOT NULL,
	layer    TEXT NOT NULL DEFAULT '',
	reason   TEXT NOT NULL DEFAULT '',
	p_deny   REAL
);
CREATE INDEX pi_gate_blocks_shape ON pi_gate_blocks (shape, at);
CREATE INDEX pi_gate_blocks_at ON pi_gate_blocks (at);

CREATE TABLE pi_gate_proposals (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	at            INTEGER NOT NULL,
	shape         TEXT NOT NULL,
	blocks        INTEGER NOT NULL DEFAULT 0,
	kind          TEXT NOT NULL,
	rules         TEXT NOT NULL DEFAULT '[]',
	danger        TEXT NOT NULL DEFAULT '',
	hint          TEXT NOT NULL DEFAULT '',
	reason        TEXT NOT NULL DEFAULT '',
	check_note    TEXT NOT NULL DEFAULT '',
	status        TEXT NOT NULL,
	decided_at    INTEGER NOT NULL DEFAULT 0,
	model         TEXT NOT NULL DEFAULT '',
	input_tokens  INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd      REAL NOT NULL DEFAULT 0,
	cost_source   TEXT NOT NULL DEFAULT '',
	duration_ms   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX pi_gate_proposals_shape ON pi_gate_proposals (shape);
CREATE INDEX pi_gate_proposals_at ON pi_gate_proposals (at);

CREATE TABLE remote_launches (
	session_id  TEXT PRIMARY KEY,
	grant_name  TEXT NOT NULL,
	parent_id   TEXT NOT NULL DEFAULT '',
	parent_name TEXT NOT NULL DEFAULT '',
	created_at  INTEGER NOT NULL
);

CREATE TABLE remote_children (
	parent_id  TEXT NOT NULL,
	host       TEXT NOT NULL,
	session_id TEXT NOT NULL,
	name       TEXT NOT NULL DEFAULT '',
	tool       TEXT NOT NULL DEFAULT '',
	directory  TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	settled_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (parent_id, host, session_id)
);

-- A new database has no names to classify, so the one-time backfill in
-- namesource.go is marked done, as the legacy step leaves it. An older build
-- opened on this database would otherwise run it over names people chose.
INSERT INTO settings (key, value) VALUES ('name_source_backfill', '1');

-- +goose Down
DROP TABLE remote_children;
DROP TABLE remote_launches;
DROP TABLE pi_gate_proposals;
DROP TABLE pi_gate_blocks;
DROP TABLE cache_wakes;
DROP TABLE token_events;
DROP TABLE review_drafts;
DROP TABLE review_requests;
DROP TABLE permission_grants;
DROP TABLE relay_attestations;
DROP TABLE seal_uses;
DROP TABLE native_approvals;
DROP TABLE dialog_answers;
DROP TABLE session_ends;
DROP TABLE replace_holds;
DROP TABLE forge_tickets;
DROP TABLE forge_prs;
DROP TABLE work_seen;
DROP TABLE session_work;
DROP TABLE session_prs;
DROP TABLE file_reservations;
DROP TABLE task_deps;
DROP TABLE tasks;
DROP TABLE child_rests;
DROP TABLE session_inbox;
DROP TABLE child_archives;
DROP TABLE settings;
DROP TABLE groups;
DROP TABLE sessions;
