-- How long pull requests took on the review queue, so the board can size how
-- far ahead it briefs the operator's own pull requests. A prep row runs from
-- the board starting a briefing session to that session's first pr_brief
-- write; an operator row is one visit to the pull request's page or chat,
-- counting only time the operator was active. Each row keeps the pull
-- request's size and shape as they were, which the estimate is read against.
-- internal/store/prtimings.go says more.

-- +goose Up
CREATE TABLE pr_timings (
	id          INTEGER PRIMARY KEY,
	repo        TEXT    NOT NULL,
	number      INTEGER NOT NULL,
	kind        TEXT    NOT NULL,
	session_id  TEXT    NOT NULL DEFAULT '',
	started_at  INTEGER NOT NULL,
	ended_at    INTEGER NOT NULL DEFAULT 0,
	seconds     REAL    NOT NULL DEFAULT 0,
	lines       INTEGER NOT NULL DEFAULT 0,
	files       INTEGER NOT NULL DEFAULT 0,
	draft       INTEGER NOT NULL DEFAULT 0,
	conflicting INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX pr_timings_open_prep ON pr_timings (repo, number, session_id) WHERE ended_at = 0;

-- +goose Down
DROP TABLE pr_timings;
