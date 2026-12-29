-- Which snooze a session set on itself. A row's snooze is its own while
-- self_snooze_until equals muted_until on a muted row; any other write of the
-- mute (the board's key, another session, an older build that never names
-- this column) gives muted_until a new value, so the snooze stops reading as
-- self-set without anybody having to clear this column.
-- internal/store/selfsnooze.go says how it is read and written.
--
-- A column with a constant default is safe beside an older build that still
-- has the database open: it never names the column.

-- +goose Up
ALTER TABLE sessions ADD COLUMN self_snooze_until INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE sessions DROP COLUMN self_snooze_until;
