-- The structured brief a review session records on a pull request with the
-- pr_brief tool, one per pull request: a later brief replaces the earlier one.
-- Until now the briefing lived only as free text in the session's chat, so
-- the queue and the pull request page could not show it. head_sha is the
-- commit the brief read; once the pull request's head moves past it the
-- brief is out of date. internal/store/prbriefs.go says more.

-- +goose Up
CREATE TABLE pr_briefs (
	repo       TEXT    NOT NULL,
	number     INTEGER NOT NULL,
	head_sha   TEXT    NOT NULL DEFAULT '',
	session_id TEXT    NOT NULL DEFAULT '',
	summary    TEXT    NOT NULL DEFAULT '',
	relevance  TEXT    NOT NULL DEFAULT '',
	evidence   TEXT    NOT NULL DEFAULT '',
	risks      TEXT    NOT NULL DEFAULT '',
	conflicts  TEXT    NOT NULL DEFAULT '',
	split      TEXT    NOT NULL DEFAULT '',
	status     TEXT    NOT NULL DEFAULT '',
	next_step  TEXT    NOT NULL DEFAULT '',
	written_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (repo, number)
) WITHOUT ROWID;

-- +goose Down
DROP TABLE pr_briefs;
