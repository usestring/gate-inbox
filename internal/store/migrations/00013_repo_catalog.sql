-- The repositories the signed-in GitHub account can see, so a short name in a
-- session's text ("widgets#12") can be told apart from one that means two
-- repositories, without asking GitHub about each name it meets.
-- internal/store/repocatalog.go says how it is filled and trusted.
--
-- Everything is keyed by host and viewer (the login, lowercased), so a switch
-- of account reads a different catalog instead of mixing two. Repositories are
-- keyed by GitHub's numeric ID, which survives a rename or a transfer.
--
-- New tables only, which an older build never names.

-- +goose Up
CREATE TABLE repo_catalog (
	host         TEXT    NOT NULL,
	viewer       TEXT    NOT NULL,
	repo_id      INTEGER NOT NULL,
	owner        TEXT    NOT NULL,
	name         TEXT    NOT NULL,
	fork         INTEGER NOT NULL DEFAULT 0,
	parent_owner TEXT    NOT NULL DEFAULT '',
	parent_name  TEXT    NOT NULL DEFAULT '',
	archived     INTEGER NOT NULL DEFAULT 0,
	-- Seen in a complete listing at least once. Only such a repository can
	-- make a short name mean one owner.
	confirmed    INTEGER NOT NULL DEFAULT 0,
	last_seen    INTEGER NOT NULL,
	PRIMARY KEY (host, viewer, repo_id)
) WITHOUT ROWID;

-- Every owner and name a repository has been seen under, its current one
-- included: a renamed or transferred repository keeps its old name as a
-- candidate for that short name.
CREATE TABLE repo_catalog_names (
	host      TEXT    NOT NULL,
	viewer    TEXT    NOT NULL,
	repo_id   INTEGER NOT NULL,
	owner     TEXT    NOT NULL COLLATE NOCASE,
	name      TEXT    NOT NULL COLLATE NOCASE,
	confirmed INTEGER NOT NULL DEFAULT 0,
	last_seen INTEGER NOT NULL,
	PRIMARY KEY (host, viewer, repo_id, owner, name)
) WITHOUT ROWID;

-- One row per host and viewer: when the last complete listing finished, when
-- the next may start, the lease of the process listing now, and a generation
-- that moves on every write so a reader knows to reload.
CREATE TABLE repo_catalog_refresh (
	host         TEXT    NOT NULL,
	viewer       TEXT    NOT NULL,
	complete_at  INTEGER NOT NULL DEFAULT 0,
	listed_at    INTEGER NOT NULL DEFAULT 0,
	next_at      INTEGER NOT NULL DEFAULT 0,
	early_at     INTEGER NOT NULL DEFAULT 0,
	lease_holder TEXT    NOT NULL DEFAULT '',
	lease_until  INTEGER NOT NULL DEFAULT 0,
	generation   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (host, viewer)
) WITHOUT ROWID;

-- Short names a session wrote that the catalog did not hold: pending until a
-- listing has looked for them, then missed for a day, during which the name
-- cannot bring a listing forward again.
CREATE TABLE repo_catalog_wanted (
	host      TEXT    NOT NULL,
	viewer    TEXT    NOT NULL,
	name      TEXT    NOT NULL COLLATE NOCASE,
	asked_at  INTEGER NOT NULL,
	missed_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (host, viewer, name)
) WITHOUT ROWID;

-- +goose Down
DROP TABLE repo_catalog_wanted;
DROP TABLE repo_catalog_refresh;
DROP TABLE repo_catalog_names;
DROP TABLE repo_catalog;
