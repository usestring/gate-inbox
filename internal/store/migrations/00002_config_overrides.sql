-- The operator's config, moved out of config.toml. Only the settings an
-- operator chose are kept, one row per dotted key with its value as JSON, so
-- every setting they never touched follows the defaults of the build that
-- reads it. internal/store/configoverrides.go and docs/configuration.md say
-- more.
--
-- config_history is every change to those rows: the value before and after,
-- grouped by change, the unit `gate-inbox config revert` undoes. The newest
-- change number is the config's revision, which every process compares to
-- tell whether the config it resolved is still current.
--
-- config_imports records each config.toml folded into the rows, with the
-- file's hash, size and modification time: the file stays for older builds,
-- and the board tells that copy from one changed since.

-- +goose Up
CREATE TABLE config_overrides (
	key        TEXT    PRIMARY KEY,
	value      TEXT    NOT NULL,
	source     TEXT    NOT NULL,
	updated_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE config_history (
	id        INTEGER PRIMARY KEY,
	change    INTEGER NOT NULL,
	key       TEXT    NOT NULL,
	old_value TEXT,
	new_value TEXT,
	source    TEXT    NOT NULL,
	at        INTEGER NOT NULL
);

CREATE INDEX config_history_change ON config_history (change);

CREATE TABLE config_imports (
	id       INTEGER PRIMARY KEY,
	at       INTEGER NOT NULL,
	change   INTEGER NOT NULL DEFAULT 0,
	files    TEXT    NOT NULL,
	report   TEXT    NOT NULL DEFAULT '',
	snapshot TEXT    NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE config_imports;
DROP TABLE config_history;
DROP TABLE config_overrides;
