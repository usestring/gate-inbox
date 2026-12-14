-- Why each archived session was filed away, in words the board shows on the
-- archived row: the key the operator pressed, the session or command that
-- archived it, or the child sweep's rule. A session's archive said only that
-- it happened, and an operator who found one gone could not tell a mis-keyed
-- ctrl+x from a sweep or another agent's archive_session.
--
-- archived_at is the row's own archived_at when the reason was written. A
-- reason counts only while the two still match, so a session restored and
-- filed again by a path that records nothing shows no reason rather than the
-- old one. A table of its own rather than a sessions column: only the
-- archived view reads it, and the session listing every process runs stays
-- as it is.

-- +goose Up
CREATE TABLE archive_reasons (
	session_id  TEXT    PRIMARY KEY,
	reason      TEXT    NOT NULL,
	archived_at INTEGER NOT NULL
) WITHOUT ROWID;

-- +goose Down
DROP TABLE archive_reasons;
