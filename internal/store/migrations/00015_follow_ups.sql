-- Follow-ups a session scheduled for itself: a note of what to check, the
-- earliest time to check it, and optionally a typed condition the board
-- watches (a GitHub Actions run, a pull request's checks or its merge or
-- close, another session finishing) and a deadline. When the time or the
-- condition is met, or the deadline passes, the board queues the note in the
-- session's inbox, which wakes it if it hibernated.
-- internal/store/followup.go says how rows are written and read.
--
-- state is pending, fired or cancelled. At most one follow-up per session is
-- pending: scheduling again replaces it. A fire moves the row out of pending
-- and queues its message in one transaction, so a follow-up never fires twice
-- and never fires without its message.
--
-- A new table is safe beside an older build that still has the database
-- open: it never names it.

-- +goose Up
CREATE TABLE follow_ups (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id  TEXT    NOT NULL,
    note        TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    target      TEXT    NOT NULL DEFAULT '',
    not_before  INTEGER NOT NULL,
    deadline    INTEGER NOT NULL DEFAULT 0,
    state       TEXT    NOT NULL DEFAULT 'pending',
    next_check  INTEGER NOT NULL DEFAULT 0,
    checks      INTEGER NOT NULL DEFAULT 0,
    failures    INTEGER NOT NULL DEFAULT 0,
    last_seen   TEXT    NOT NULL DEFAULT '',
    last_error  TEXT    NOT NULL DEFAULT '',
    outcome     TEXT    NOT NULL DEFAULT '',
    chain       INTEGER NOT NULL DEFAULT 0,
    previous    TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    ended_at    INTEGER NOT NULL DEFAULT 0,
    message_id  INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX follow_ups_one_pending ON follow_ups (session_id) WHERE state = 'pending';
CREATE INDEX follow_ups_session ON follow_ups (session_id, id);

-- +goose Down
DROP TABLE follow_ups;
