-- A session's migration link and the opening its migration was handed move
-- from settings rows keyed by the session's id (migration_link/<id> and
-- migration_opening/<id>) to columns of the session's own row. Every session
-- listing read both through a correlated subquery per row, two settings
-- lookups a row on every listing the board, its extensions and each MCP
-- server make. An empty column is a session with no link, or no opening.
--
-- The up step copies the rows and leaves them where they are. A board or a
-- session's MCP server from an older build may still have the database open,
-- and it goes on reading and writing the rows; deleting them would unlink
-- every session it shows. A later migration deletes them once no build that
-- reads them can still be running.
--
-- Down writes the columns back over the rows, so a rollback keeps every link
-- and opening a session holds. It first drops the rows of sessions deleted
-- since, which this build no longer clears: an older build inserts a new
-- session's opening row without expecting one already there, and ids are
-- reused.

-- +goose Up
ALTER TABLE sessions ADD COLUMN migration_link TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN migration_opening TEXT NOT NULL DEFAULT '';

UPDATE sessions
   SET migration_link = (SELECT value FROM settings WHERE key = 'migration_link/' || sessions.id)
 WHERE EXISTS (SELECT 1 FROM settings WHERE key = 'migration_link/' || sessions.id);

UPDATE sessions
   SET migration_opening = (SELECT value FROM settings WHERE key = 'migration_opening/' || sessions.id)
 WHERE EXISTS (SELECT 1 FROM settings WHERE key = 'migration_opening/' || sessions.id);

-- Unlinking a session finds the rest of its block by link.
CREATE INDEX sessions_migration_link ON sessions (migration_link) WHERE migration_link != '';

-- +goose Down
DELETE FROM settings
 WHERE (substr(key, 1, length('migration_link/')) = 'migration_link/'
        AND substr(key, length('migration_link/') + 1) NOT IN (SELECT id FROM sessions))
    OR (substr(key, 1, length('migration_opening/')) = 'migration_opening/'
        AND substr(key, length('migration_opening/') + 1) NOT IN (SELECT id FROM sessions));

INSERT INTO settings (key, value)
SELECT 'migration_link/' || id, migration_link FROM sessions WHERE migration_link != ''
    ON CONFLICT(key) DO UPDATE SET value = excluded.value;

INSERT INTO settings (key, value)
SELECT 'migration_opening/' || id, migration_opening FROM sessions WHERE migration_opening != ''
    ON CONFLICT(key) DO UPDATE SET value = excluded.value;

DROP INDEX sessions_migration_link;
ALTER TABLE sessions DROP COLUMN migration_opening;
ALTER TABLE sessions DROP COLUMN migration_link;
