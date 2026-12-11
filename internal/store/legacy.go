package store

import (
	"slices"
	"strings"
)

// The legacy step: how state.db's schema was brought up to date before it had
// versioned migrations. Every start replayed this list, tolerating the
// "duplicate column" an ALTER that had already run returns, so a database from
// any older build reached the current shape.
//
// It is frozen. A database with no goose version table is replayed through it
// one last time and then stamped at BaselineVersion (see migrate.go); one
// created since is built by migrations/ alone. A schema change goes in a new
// migration under migrations/, never here: a database already stamped never
// runs this again.

// The token ledger: what Gate Inbox typed or returned into a session, and
// which idle sessions it woke. Rows are written by package tokentelemetry
// and read by `gate-inbox tokens`; they never leave this file.
//
// Neither table references sessions(id). A row outlives the session it
// names, which the archive sweep deletes a week after it ends, and the
// report still wants that week counted.
var tokenTables = []string{
	`CREATE TABLE IF NOT EXISTS token_events (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		at         INTEGER NOT NULL,
		feature    TEXT NOT NULL,
		detail     TEXT NOT NULL DEFAULT '',
		sender     TEXT NOT NULL DEFAULT '',
		receiver   TEXT NOT NULL DEFAULT '',
		message_id INTEGER NOT NULL DEFAULT 0,
		chars      INTEGER NOT NULL,
		tokens     INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS token_events_at ON token_events (at)`,
	`CREATE TABLE IF NOT EXISTS cache_wakes (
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
	)`,
	`CREATE INDEX IF NOT EXISTS cache_wakes_at ON cache_wakes (at)`,
}

// Sessions another board launched here. See remotelaunch.go.
var remoteLaunchTables = []string{
	`CREATE TABLE IF NOT EXISTS remote_launches (
		session_id  TEXT PRIMARY KEY,
		grant_name  TEXT NOT NULL,
		parent_id   TEXT NOT NULL DEFAULT '',
		parent_name TEXT NOT NULL DEFAULT '',
		created_at  INTEGER NOT NULL
	)`,
}

// Sessions this board launched on a worker. See remotechild.go.
var remoteChildTables = []string{
	`CREATE TABLE IF NOT EXISTS remote_children (
		parent_id  TEXT NOT NULL,
		host       TEXT NOT NULL,
		session_id TEXT NOT NULL,
		name       TEXT NOT NULL DEFAULT '',
		tool       TEXT NOT NULL DEFAULT '',
		directory  TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		settled_at INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (parent_id, host, session_id)
	)`,
}

// The Pi gate proposals trial (config [pi_gate_proposals], package
// piproposals): the calls Pi's gate blocked, and the fixes a model proposed
// for a call shape it kept blocking. Rows are written only while the trial is
// on. Neither table references sessions(id): a pattern spans sessions, and
// outlives the ones it was seen in.
var piGateTables = []string{
	`CREATE TABLE IF NOT EXISTS pi_gate_blocks (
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
	)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_blocks_shape ON pi_gate_blocks (shape, at)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_blocks_at ON pi_gate_blocks (at)`,
	`CREATE TABLE IF NOT EXISTS pi_gate_proposals (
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
	)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_proposals_shape ON pi_gate_proposals (shape)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_proposals_at ON pi_gate_proposals (at)`,
}

func (s *Store) replayLegacySchema() error {
	_, err := s.exec(s.db, `
CREATE TABLE IF NOT EXISTS sessions (
	id             TEXT PRIMARY KEY,
	name           TEXT NOT NULL,
	tool           TEXT NOT NULL,
	cwd            TEXT NOT NULL,
	group_name     TEXT NOT NULL,
	status         TEXT NOT NULL,
	archived       INTEGER NOT NULL DEFAULT 0,
	created_at     INTEGER NOT NULL,
	last_status_at INTEGER NOT NULL,
	agent_session_id TEXT NOT NULL DEFAULT '',
	pending_inputs TEXT NOT NULL DEFAULT '[]',
	pending_claimed INTEGER NOT NULL DEFAULT 0,
	launch_prompt  TEXT NOT NULL DEFAULT '',
	model          TEXT NOT NULL DEFAULT '',
	account        TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS groups (
	name       TEXT PRIMARY KEY,
	sort_order INTEGER NOT NULL DEFAULT 0,
	path       TEXT NOT NULL DEFAULT '',
	archived   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);`)
	if err != nil {
		return err
	}
	// Migrate older databases that predate the group default-path column
	// and the session sort-order column.
	migrations := []string{
		`ALTER TABLE groups ADD COLUMN path TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN acked INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN agent_session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN archived INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN snapshot TEXT NOT NULL DEFAULT ''`,
		// The three worktree columns are no longer read or written: the
		// manager stopped creating worktrees. They stay in the schema so an
		// older store opens unchanged and a downgraded binary finds them.
		`ALTER TABLE sessions ADD COLUMN worktree_repo TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN worktree_branch TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN worktree TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN agent_launched_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN retired_agent_session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN pending_inputs TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE sessions ADD COLUMN pending_claimed INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN parent_id TEXT NOT NULL DEFAULT ''`,
		// The session that actually called create_session, which parent_id
		// stopped being the moment a child spawned one. See spawner.go.
		`ALTER TABLE sessions ADD COLUMN spawned_by TEXT NOT NULL DEFAULT ''`,
		// Every existing row's best available answer, and the same one
		// spawnerColumn's fallback gives. Safe to re-run: a backfilled row is
		// no longer empty, and the one writer that clears spawned_by --
		// PlaceSession, on a release -- clears parent_id with it, so this
		// cannot put back what a release just gave up. The rows misfiled
		// before the column existed are backfilled to the root they were
		// hoisted to, because the session that really spawned them was never
		// recorded anywhere.
		`UPDATE sessions SET spawned_by = parent_id WHERE spawned_by = '' AND parent_id != ''`,
		`ALTER TABLE sessions ADD COLUMN launch_prompt TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN model TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN account TEXT NOT NULL DEFAULT ''`,
		// The parent's "(+N done)" outlives the rows it counts: the archive
		// retention sweep deletes a child seven days on, and a count derived
		// from the sessions table would shrink under the badge as it went.
		`CREATE TABLE IF NOT EXISTS child_archives (
			parent_id TEXT PRIMARY KEY,
			done      INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS session_inbox (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id   TEXT    NOT NULL,
			sender_id    TEXT    NOT NULL,
			sender_name  TEXT    NOT NULL,
			body         TEXT    NOT NULL,
			fingerprint  TEXT    NOT NULL,
			sent_at      INTEGER NOT NULL,
			claimed_at   INTEGER NOT NULL DEFAULT 0,
			delivered_at INTEGER NOT NULL DEFAULT 0,
			read_at      INTEGER NOT NULL DEFAULT 0
		)`,
		`ALTER TABLE session_inbox ADD COLUMN dropped_at INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX IF NOT EXISTS session_inbox_queue ON session_inbox (session_id, delivered_at, id)`,
		`CREATE INDEX IF NOT EXISTS session_inbox_sender ON session_inbox (session_id, sender_id, sent_at)`,
		`ALTER TABLE session_inbox ADD COLUMN subject TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE session_inbox ADD COLUMN superseded_by INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE session_inbox ADD COLUMN interrupt INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE session_inbox ADD COLUMN drop_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE session_inbox ADD COLUMN conversation_digest TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE session_inbox ADD COLUMN in_reply_to_message_id INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX IF NOT EXISTS session_inbox_reply ON session_inbox (in_reply_to_message_id, id) WHERE in_reply_to_message_id != 0`,
		`CREATE INDEX IF NOT EXISTS session_inbox_subject ON session_inbox (session_id, sender_id, subject, delivered_at)`,
		`CREATE TABLE IF NOT EXISTS child_rests (
			child_id   TEXT PRIMARY KEY,
			parent_id  TEXT NOT NULL,
			child_name TEXT NOT NULL,
			body       TEXT NOT NULL,
			quiet      INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id               TEXT PRIMARY KEY,
			title            TEXT NOT NULL,
			body             TEXT NOT NULL DEFAULT '',
			owner_session_id TEXT NOT NULL DEFAULT '',
			state            TEXT NOT NULL DEFAULT 'pending',
			created_at       INTEGER NOT NULL DEFAULT 0,
			updated_at       INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS tasks_claimable ON tasks (state, created_at)`,
		`CREATE TABLE IF NOT EXISTS task_deps (
			task_id       TEXT NOT NULL,
			depends_on_id TEXT NOT NULL,
			PRIMARY KEY (task_id, depends_on_id)
		)`,
		`CREATE INDEX IF NOT EXISTS task_deps_reverse ON task_deps (depends_on_id)`,
		`CREATE TABLE IF NOT EXISTS file_reservations (
			id          TEXT    PRIMARY KEY,
			session_id  TEXT    NOT NULL,
			pattern     TEXT    NOT NULL,
			mode        TEXT    NOT NULL DEFAULT 'exclusive',
			note        TEXT    NOT NULL DEFAULT '',
			acquired_at INTEGER NOT NULL DEFAULT 0,
			expires_at  INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS file_reservations_holder ON file_reservations (session_id, pattern)`,
		`CREATE INDEX IF NOT EXISTS file_reservations_live ON file_reservations (expires_at)`,
		`ALTER TABLE file_reservations ADD COLUMN resolved_path TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE file_reservations ADD COLUMN match_glob TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN tmux_socket TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN tmux_pane_id TEXT NOT NULL DEFAULT ''`,
		// Existing rows default to the one source automatic naming may never
		// touch. A database written before this column existed carries no
		// record of who named its rows, and guessing wrong in that direction
		// overwrites somebody's own name; guessing wrong in the other
		// direction only leaves a row looking the way it already looks.
		`ALTER TABLE sessions ADD COLUMN name_source TEXT NOT NULL DEFAULT 'user'`,
		// Rows archived before this column existed get a zero stamp, which
		// the sweep reads as "no clock started" and leaves alone. Backdating
		// them to the migration would delete somebody's archive on the first
		// poll after an upgrade; leaving them costs one manual pass.
		`ALTER TABLE sessions ADD COLUMN archived_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN priority INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE groups ADD COLUMN priority INTEGER NOT NULL DEFAULT 0`,
		// The tier that replaced those flags. A new column rather than a
		// widening of the old one because the flag's 0 means "unmarked"
		// and a tier's 0 would mean "urgent": reusing the column would
		// promote every untriaged session on the board at once.
		`ALTER TABLE sessions ADD COLUMN priority_tier TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN priority_tier TEXT NOT NULL DEFAULT ''`,
		// Marks made before tiers existed become High: the operator said
		// this one goes before the others, and High is that sentence on
		// the new scale. Urgent is not, because it now outranks rows a
		// marked row used to tie with.
		//
		// Safe to re-run on every start because the writers keep the old
		// flag in step (see SetPriority): a tier cleared by hand clears
		// the flag with it, so this cannot resurrect what somebody just
		// cleared.
		`UPDATE sessions SET priority_tier = 'high' WHERE priority = 1 AND priority_tier = ''`,
		`UPDATE groups SET priority_tier = 'high' WHERE priority = 1 AND priority_tier = ''`,
		`CREATE TABLE IF NOT EXISTS session_prs (
			session_id TEXT NOT NULL,
			url        TEXT NOT NULL,
			first_seen INTEGER NOT NULL,
			PRIMARY KEY (session_id, url)
		)`,
		// Work items attached to a session that no forge or tracker answers
		// for, such as a page it published. sessionwork.go carries why.
		`CREATE TABLE IF NOT EXISTS session_work (
			session_id TEXT NOT NULL,
			source     TEXT NOT NULL,
			kind       TEXT NOT NULL,
			item_id    TEXT NOT NULL,
			url        TEXT NOT NULL,
			title      TEXT NOT NULL DEFAULT '',
			first_seen INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (session_id, source, kind, item_id)
		)`,
		`CREATE TABLE IF NOT EXISTS work_seen (
			key     TEXT PRIMARY KEY,
			seen_at INTEGER NOT NULL
		)`,
		// Resolved pull request and ticket state, so a restart does not ask
		// about the whole board at once. Keyed by the reference rather than
		// by session, because two sessions routinely name the same pull
		// request. forgestate.go carries why storing this is safe.
		`CREATE TABLE IF NOT EXISTS forge_prs (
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
			fetched_at     INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS forge_tickets (
			key        TEXT PRIMARY KEY,
			identifier TEXT NOT NULL,
			title      TEXT NOT NULL DEFAULT '',
			state      TEXT NOT NULL DEFAULT '',
			state_type TEXT NOT NULL DEFAULT '',
			assignee   TEXT NOT NULL DEFAULT '',
			url        TEXT NOT NULL DEFAULT '',
			fetched_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS forge_prs_age ON forge_prs (fetched_at)`,
		`CREATE INDEX IF NOT EXISTS forge_tickets_age ON forge_tickets (fetched_at)`,
		`ALTER TABLE sessions ADD COLUMN role TEXT NOT NULL DEFAULT ''`,
		// A replacement an extension holds, recorded before its pane starts
		// so a board killed mid-hold leaves something the next start can
		// abort. See RecordHold.
		`CREATE TABLE IF NOT EXISTS replace_holds (
			fresh_id   TEXT PRIMARY KEY,
			old_id     TEXT NOT NULL,
			owner      TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`ALTER TABLE sessions ADD COLUMN replaced_by TEXT NOT NULL DEFAULT ''`,
		// Why a session's agent was ended, when somebody ended it on
		// purpose. See sessionend.go.
		`CREATE TABLE IF NOT EXISTS session_ends (
			session_id TEXT PRIMARY KEY,
			reason     TEXT NOT NULL,
			launched   INTEGER NOT NULL,
			ended_at   INTEGER NOT NULL
		)`,
		// A child its spawner asked to keep, and when the spawner last read
		// or waited on it. See childretire.go.
		`ALTER TABLE sessions ADD COLUMN keep_child INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN spawner_read_at INTEGER NOT NULL DEFAULT 0`,
		// The [providers.<name>] profile a session launched on, kept so a
		// revive comes back on it. A name, never its key.
		`ALTER TABLE sessions ADD COLUMN provider TEXT NOT NULL DEFAULT ''`,
		// Every answer Gate Inbox keys into a child's dialog, written before
		// the first keystroke. See dialoganswers.go.
		`CREATE TABLE IF NOT EXISTS dialog_answers (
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
		)`,
		`CREATE INDEX IF NOT EXISTS dialog_answers_target ON dialog_answers (target_session, target_tool_use_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS dialog_answers_evidence ON dialog_answers (evidence_tool_use_id, question_hash) WHERE evidence_tool_use_id != ''`,
		`CREATE TABLE IF NOT EXISTS native_approvals (
			session_id TEXT NOT NULL,
			version    TEXT NOT NULL,
			signature  TEXT NOT NULL,
			observed   INTEGER NOT NULL,
			state      TEXT NOT NULL,
			evidence   TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (session_id, version)
		)`,
		// When GitHub last saw a pull request change, which orders the rail's
		// rows of one rank newest first. Zero on rows saved before it existed.
		`ALTER TABLE forge_prs ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0`,
		// The verified parent channel: spent seals and relay attestations.
		// The keys are kept out of this file. See parentchannel.go.
		`CREATE TABLE IF NOT EXISTS seal_uses (
			message_id INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			used_at    INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS relay_attestations (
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
		)`,
		// Permissions a parent granted its child on its user's approval. See
		// grants.go.
		`CREATE TABLE IF NOT EXISTS permission_grants (
			id                   INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id           TEXT NOT NULL,
			kind                 TEXT NOT NULL,
			value                TEXT NOT NULL,
			by_session           TEXT NOT NULL,
			evidence_tool_use_id TEXT NOT NULL,
			created_at           INTEGER NOT NULL,
			revoked_at           INTEGER NOT NULL DEFAULT 0,
			revoked_by           TEXT NOT NULL DEFAULT ''
		)`,
		// One dialog can ask several questions, each approving its own grant,
		// so an approval is spent per question rather than per dialog.
		`ALTER TABLE permission_grants ADD COLUMN question_hash TEXT NOT NULL DEFAULT ''`,
		// When a grant lapses; zero never. See grants.go.
		`ALTER TABLE permission_grants ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`,
		`CREATE UNIQUE INDEX IF NOT EXISTS permission_grants_active ON permission_grants (session_id, kind, value) WHERE revoked_at = 0`,
		// The operator's persistent mute: a stored flag, so a muted session
		// stays out of triage across polls and restarts until it is
		// explicitly unmuted. See Session.Muted.
		`ALTER TABLE sessions ADD COLUMN muted INTEGER NOT NULL DEFAULT 0`,
		// When a snooze lifts; zero for a mute with no end. See
		// Session.MutedUntil.
		`ALTER TABLE sessions ADD COLUMN muted_until INTEGER NOT NULL DEFAULT 0`,
		// A group that pins its path starts every session spawned into it
		// there. See PinnedPath.
		`ALTER TABLE groups ADD COLUMN pin_path INTEGER NOT NULL DEFAULT 0`,
		// Whether a session launches with its CLI's skip-permissions flag,
		// and whether the sessions it spawns do. See Session.SkipPermissions.
		`ALTER TABLE sessions ADD COLUMN skip_permissions INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN children_skip_permissions INTEGER NOT NULL DEFAULT 0`,
		// Asks for the operator's review, one row per ask. See reviews.go.
		`CREATE TABLE IF NOT EXISTS review_requests (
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
			PRIMARY KEY (repo, number, trigger, trigger_id)
		)`,
		// Inline comments drafted on a pull request before one review
		// submits them. See ReviewDraft.
		`CREATE TABLE IF NOT EXISTS review_drafts (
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
		)`,
		`CREATE INDEX IF NOT EXISTS review_drafts_pr ON review_drafts (repo, number)`,
		// The head a review session was started on. See ReviewRequest.SessionHead.
		`ALTER TABLE review_requests ADD COLUMN session_head TEXT NOT NULL DEFAULT ''`,
		// A review difficulty set by hand, empty for the guess. See difficulty.go.
		`ALTER TABLE review_requests ADD COLUMN difficulty TEXT NOT NULL DEFAULT ''`,
		// The session that put a task on the list, which scopes a bare
		// claim to the caller's fleet. Rows from before it read ''. See
		// tasks.go.
		`ALTER TABLE tasks ADD COLUMN created_by TEXT NOT NULL DEFAULT ''`,
		// The one session allowed to claim a task, empty for anyone. See
		// tasks.go.
		`ALTER TABLE tasks ADD COLUMN assignee TEXT NOT NULL DEFAULT ''`,
		// What the finisher said came of a task: the outcome, a PR link,
		// what is left. Rows finished before it, and every unfinished row,
		// read ''. See FinishTask.
		`ALTER TABLE tasks ADD COLUMN note TEXT NOT NULL DEFAULT ''`,
		// OpenedPRs walks replacements backwards, joining on replaced_by,
		// for every live row on every work pass. Without this SQLite built
		// a throwaway index per call by reading every session row, pane
		// snapshot and all: about 3ms a call on an 800-row board.
		`CREATE INDEX IF NOT EXISTS sessions_replaced_by ON sessions (replaced_by)`,
		// A review ask's base branch and whether GitHub reads it as
		// conflicting, so its review session resolves the conflict. See
		// ReviewRequest.Conflicting.
		`ALTER TABLE review_requests ADD COLUMN base_ref TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE review_requests ADD COLUMN conflicting INTEGER NOT NULL DEFAULT 0`,
		// When an ended agent had come to rest, if it was at rest when it
		// was ended. See RecordEnd.
		`ALTER TABLE session_ends ADD COLUMN rested_at INTEGER NOT NULL DEFAULT 0`,
		// The session that published a work item, which differs from the
		// one it is filed under when that one tracks the publisher. See
		// SessionWork.AttachedBy.
		`ALTER TABLE session_work ADD COLUMN attached_by TEXT NOT NULL DEFAULT ''`,
		// The live list, in board order: WHERE archived = 0 ORDER BY
		// group_name, sort_order, created_at, rowid, and rowid ends every
		// index. Without it each list read every row, filed ones and their
		// launch prompts included, then sorted what was left: about 10MB a
		// read on a board with 1000 rows, several reads a second. Built once
		// on the first start that has it, which reads the table once.
		`CREATE INDEX IF NOT EXISTS sessions_list ON sessions (archived, group_name, sort_order, created_at)`,
	}
	for _, migration := range slices.Concat(migrations, tokenTables, piGateTables, remoteLaunchTables, remoteChildTables) {
		if _, err := s.exec(s.db, migration); err != nil {
			if !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
		}
	}
	if err := s.addOperatorAt(); err != nil {
		return err
	}
	// The provider a keeper took a session off, so the relaunch after the
	// provider comes back puts it on again. See Session.FallbackFrom. It is
	// added after operator_at so a fresh board and an upgraded one hold the
	// sessions columns in the same order.
	if _, err := s.exec(s.db, `ALTER TABLE sessions ADD COLUMN provider_fallback_from TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	// The reasoning level picked for a session. See Session.Effort. Added
	// after provider_fallback_from for the same reason that one follows
	// operator_at.
	if _, err := s.exec(s.db, `ALTER TABLE sessions ADD COLUMN effort TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return s.BackfillNameSource()
}

// addOperatorAt adds the operator_at column and, only in the start that adds
// it, backfills each existing row with its last_status_at. A row from before
// the column has no record of its last operator turn, and its last status
// change is the latest that turn can have been, so the backfill never makes a
// session look as if it has waited longer than it has. Run on every start, the
// backfill would also stamp rows created since with whatever their agent last
// did, which is the clock the column exists to replace.
func (s *Store) addOperatorAt() error {
	if _, err := s.exec(s.db, `ALTER TABLE sessions ADD COLUMN operator_at INTEGER NOT NULL DEFAULT 0`); err != nil {
		if strings.Contains(err.Error(), "duplicate column") {
			return nil
		}
		return err
	}
	_, err := s.exec(s.db, `UPDATE sessions SET operator_at = last_status_at`)
	return err
}
