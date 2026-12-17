-- When the operator was at the machine, and when each dialog was up, first
-- looked at and answered, so the time an agent waits on a gate can be counted
-- in minutes someone could have answered it rather than wall-clock minutes
-- that include nights and meetings.
--
-- operator_presence holds one row per stretch of activity: machine-wide input
-- (or input to the board where the machine's idle time can't be read), closed
-- once input stops for a few minutes. It records when, never what was typed.
--
-- dialog_views is one row per time a session went to waiting. tool and
-- agent_session_id are copied from the session when the row opens, so a
-- report can split by harness and join to the agent's own transcript after
-- the session row has gone.

-- +goose Up
CREATE TABLE operator_presence (
	started_at INTEGER PRIMARY KEY,
	ended_at   INTEGER NOT NULL,
	source     TEXT    NOT NULL
);

CREATE TABLE dialog_views (
	id               INTEGER PRIMARY KEY,
	session_id       TEXT    NOT NULL,
	tool             TEXT    NOT NULL DEFAULT '',
	agent_session_id TEXT    NOT NULL DEFAULT '',
	up_at            INTEGER NOT NULL,
	first_viewed_at  INTEGER,
	answered_at      INTEGER
);
CREATE INDEX dialog_views_open ON dialog_views (session_id) WHERE answered_at IS NULL;

-- +goose Down
DROP TABLE dialog_views;
DROP TABLE operator_presence;
