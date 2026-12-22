-- A session's migration link and the opening its migration was handed move
-- from settings rows keyed by the session's id (migration_link/<id> and
-- migration_opening/<id>) to columns of the session's own row. Every session
-- listing read both through a correlated subquery per row, two settings
-- lookups a row on every listing the board, its extensions and each MCP
-- server make. An empty column is a session with no link, or no opening.
--
-- The up step copies the rows and leaves them where they are. A board or a
-- session's MCP server from an older build may still have the database open
-- for hours after an update, and it goes on reading and writing the rows.
-- Triggers keep the two in step whichever build writes: a write to either
-- side is copied to the other, so a link one build makes or clears is the
-- link the other reads. Each copy writes only a value that differs, which is
-- what ends the chain when the copy fires the trigger on the other side,
-- with recursive triggers on or off. A later migration drops the triggers
-- and deletes the rows once no build that reads them can still be running.
--
-- Down drops the triggers, then writes the columns back over the rows. They
-- match already, but the rollback does not count on it. It first drops the
-- rows of sessions that no longer exist: an older build inserts a new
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

-- An older build's writes, copied to the columns. GLOB rather than LIKE,
-- where the key's "_" would match any character.
-- +goose StatementBegin
CREATE TRIGGER settings_migration_insert AFTER INSERT ON settings
WHEN NEW.key GLOB 'migration_link/*' OR NEW.key GLOB 'migration_opening/*'
BEGIN
	UPDATE sessions SET migration_link = NEW.value
	 WHERE NEW.key GLOB 'migration_link/*'
	   AND id = substr(NEW.key, length('migration_link/') + 1) AND migration_link != NEW.value;
	UPDATE sessions SET migration_opening = NEW.value
	 WHERE NEW.key GLOB 'migration_opening/*'
	   AND id = substr(NEW.key, length('migration_opening/') + 1) AND migration_opening != NEW.value;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER settings_migration_update AFTER UPDATE ON settings
WHEN NEW.key GLOB 'migration_link/*' OR NEW.key GLOB 'migration_opening/*'
BEGIN
	UPDATE sessions SET migration_link = NEW.value
	 WHERE NEW.key GLOB 'migration_link/*'
	   AND id = substr(NEW.key, length('migration_link/') + 1) AND migration_link != NEW.value;
	UPDATE sessions SET migration_opening = NEW.value
	 WHERE NEW.key GLOB 'migration_opening/*'
	   AND id = substr(NEW.key, length('migration_opening/') + 1) AND migration_opening != NEW.value;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER settings_migration_delete AFTER DELETE ON settings
WHEN OLD.key GLOB 'migration_link/*' OR OLD.key GLOB 'migration_opening/*'
BEGIN
	UPDATE sessions SET migration_link = ''
	 WHERE OLD.key GLOB 'migration_link/*'
	   AND id = substr(OLD.key, length('migration_link/') + 1) AND migration_link != '';
	UPDATE sessions SET migration_opening = ''
	 WHERE OLD.key GLOB 'migration_opening/*'
	   AND id = substr(OLD.key, length('migration_opening/') + 1) AND migration_opening != '';
END;
-- +goose StatementEnd

-- This build's writes, copied to the rows: an empty column deletes its row,
-- any other value updates or adds it. A new row runs this too, which also
-- clears rows a reused id left behind before an older build adds its own.
-- +goose StatementBegin
CREATE TRIGGER sessions_migration_insert AFTER INSERT ON sessions
BEGIN
	DELETE FROM settings WHERE key = 'migration_link/' || NEW.id AND NEW.migration_link = '';
	UPDATE settings SET value = NEW.migration_link
	 WHERE key = 'migration_link/' || NEW.id AND NEW.migration_link != '' AND value != NEW.migration_link;
	INSERT INTO settings (key, value) SELECT 'migration_link/' || NEW.id, NEW.migration_link
	 WHERE NEW.migration_link != '' AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'migration_link/' || NEW.id);
	DELETE FROM settings WHERE key = 'migration_opening/' || NEW.id AND NEW.migration_opening = '';
	UPDATE settings SET value = NEW.migration_opening
	 WHERE key = 'migration_opening/' || NEW.id AND NEW.migration_opening != '' AND value != NEW.migration_opening;
	INSERT INTO settings (key, value) SELECT 'migration_opening/' || NEW.id, NEW.migration_opening
	 WHERE NEW.migration_opening != '' AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'migration_opening/' || NEW.id);
END;
-- +goose StatementEnd

-- Fires only on an update that sets either column, so the status writes a
-- session takes all day never run it.
-- +goose StatementBegin
CREATE TRIGGER sessions_migration_update AFTER UPDATE OF migration_link, migration_opening ON sessions
WHEN NEW.migration_link != OLD.migration_link OR NEW.migration_opening != OLD.migration_opening
BEGIN
	DELETE FROM settings WHERE key = 'migration_link/' || NEW.id AND NEW.migration_link = '';
	UPDATE settings SET value = NEW.migration_link
	 WHERE key = 'migration_link/' || NEW.id AND NEW.migration_link != '' AND value != NEW.migration_link;
	INSERT INTO settings (key, value) SELECT 'migration_link/' || NEW.id, NEW.migration_link
	 WHERE NEW.migration_link != '' AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'migration_link/' || NEW.id);
	DELETE FROM settings WHERE key = 'migration_opening/' || NEW.id AND NEW.migration_opening = '';
	UPDATE settings SET value = NEW.migration_opening
	 WHERE key = 'migration_opening/' || NEW.id AND NEW.migration_opening != '' AND value != NEW.migration_opening;
	INSERT INTO settings (key, value) SELECT 'migration_opening/' || NEW.id, NEW.migration_opening
	 WHERE NEW.migration_opening != '' AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'migration_opening/' || NEW.id);
END;
-- +goose StatementEnd

-- A deleted session's rows go with it, for the reused-id reason above.
-- +goose StatementBegin
CREATE TRIGGER sessions_migration_delete AFTER DELETE ON sessions
BEGIN
	DELETE FROM settings WHERE key IN ('migration_link/' || OLD.id, 'migration_opening/' || OLD.id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER sessions_migration_delete;
DROP TRIGGER sessions_migration_update;
DROP TRIGGER sessions_migration_insert;
DROP TRIGGER settings_migration_delete;
DROP TRIGGER settings_migration_update;
DROP TRIGGER settings_migration_insert;

DELETE FROM settings
 WHERE (key GLOB 'migration_link/*'
        AND substr(key, length('migration_link/') + 1) NOT IN (SELECT id FROM sessions))
    OR (key GLOB 'migration_opening/*'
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
