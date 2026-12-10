# state.db migrations, snapshots and rollback

`state.db` records its schema version, and every change to its schema is a numbered migration with
a step up and a step down. The migrations are [goose](https://github.com/pressly/goose) SQL files
compiled into the binary, in [`internal/store/migrations/`](../internal/store/migrations/), plus
any [Go migrations](#go-migrations) for changes SQL cannot express. goose
keeps the record of applied versions in a `goose_db_version` table inside `state.db`.

## What happens when you upgrade

The board, each session's MCP server and every `gate-inbox` command open `state.db`. The first one
to start on a new build finds migrations pending. That process:

1. takes an exclusive lock on `state.db.lock`, next to the database;
2. copies the database to `state.db.snapshots/<version>-<UTC time>.db`, named for the version it
   was at;
3. applies each pending migration in its own transaction.

Any other process that opens the database meanwhile waits for the lock, for up to two minutes. It
then finds nothing left to apply. When nothing is pending, opening the database takes no lock and
no snapshot. It reads the version table and goes on.

A database written by a build from before versioned migrations has no version table. The first
open replays the old schema steps over it one last time, which brings any older database up to
date, and records it at version 1, the baseline. Its snapshot is named version `0`. A new database
is built from the migrations alone. The test `TestBaselineMatchesTheLegacySchema` checks that both
routes give the same schema.

## Running an older build again

A build will not write to a database it does not fully understand. It refuses when the database is
at a version newer than the build knows. It also refuses when the database's applied migrations do
not match the build's: one is applied that the build lacks, or the build has one, older than the
database's newest, that was never applied. Either way, the error names the versions. Reading still
works (`gate-inbox db status`, `gate-inbox sweep`).

To go back to an older build, stop the board first, then do one of these:

- with the newer build, run `gate-inbox db down --to <version>`, using the newest version the
  older build knows;
- with either build, restore a snapshot taken at that version or earlier with
  `gate-inbox db rollback <snapshot>`.

Builds from before versioned migrations do not check the version. They open any database and
only add tables and columns that are missing, so they run safely on the baseline schema. A
migration that moves data to a new place would leave them writing to the old place. Before going
back that far, step down to the baseline or restore a version `0` snapshot.

## Commands

| Command | What it does |
|---|---|
| `gate-inbox db status` | The schema version, the migrations this build would apply, and the snapshots. Reads only. |
| `gate-inbox db backups` | The snapshots, newest first, with the version each was taken at. |
| `gate-inbox db rollback <snapshot>` | Replaces the database's contents with a snapshot, named by file name or path. |
| `gate-inbox db down [--to <version>]` | Runs the down step of every migration above `<version>`, one migration by default, never below the baseline. |

Each takes `--db <path>` to work on a copy instead of the board's own database, and `--json`.
`rollback` and `down` refuse while a board is running on that database, because a running board
would write back what it had already read. Both snapshot the database before they change it, so
either can be undone with another `rollback`. After either one, the next open by the build you ran
migrates the database forward again, so start the older build before anything else opens it.

## Snapshots

A snapshot is a full copy of the database made with SQLite's `VACUUM INTO`, written under a
temporary name and renamed into place once complete. Migrations and `db down` keep the newest
five and delete older ones. Other files in the directory are left alone. `db rollback` deletes
none, because the snapshot it restores may be the oldest of the five. The directory is created
private to your user.

`rollback` copies the snapshot into the existing database through SQLite's online backup API. It
does not rename files. Session MCP servers can keep the database open while the board is stopped,
and SQLite can corrupt a database that is renamed or deleted while a connection has it open (see
[How to corrupt an SQLite database file](https://www.sqlite.org/howtocorrupt.html), section 2.4).
The backup writes every page in one transaction under the database's own locks, so the restore is
all or nothing, and connections that were open see the restored data from their next read.

## Writing a migration

1. Add `internal/store/migrations/<NNNNN>_<what>.sql` using the next free number. Do not use a
   timestamp: two branches that pick the same number fail `TestEveryMigrationFileIsNumbered`, and
   the second to merge renumbers.
2. Give it both steps:

   ```sql
   -- +goose Up
   ALTER TABLE sessions ADD COLUMN example TEXT NOT NULL DEFAULT '';

   -- +goose Down
   ALTER TABLE sessions DROP COLUMN example;
   ```

   The down step must undo the up step exactly. `TestEveryMigrationRoundTrips` runs up, down and
   up again for every migration and compares the schema after each step.
3. Re-record the schema golden with `GATE_INBOX_GOLDEN=write go test ./compat/` and review the
   diff.

Rules that keep upgrades safe:

- Never edit a migration that has shipped, or the frozen list in `internal/store/legacy.go`.
  Change the schema with a new migration.
- Add before you remove. A board or MCP server from the previous release may already have the
  database open when the new build migrates it, and it keeps running on the new schema. Add a
  column or table with a default in one release, and drop or rename the old one in a later
  release.
- Keep a migration short. It runs inside a write transaction, and other writers wait up to five
  seconds for it before they fail. A large data rewrite belongs in batches, or in its own
  migration marked `-- +goose NO TRANSACTION`.
- Mind SQLite's `ALTER TABLE` limits. `DROP COLUMN` fails on an indexed, key or referenced column.
  A change it cannot make takes the twelve-step table rebuild from the SQLite documentation.
- The down step must not lose data. If the up step moved data to a new place, the down step moves
  it back, or the up step leaves the old copy in place until a later release removes it. A down
  step may drop only what its up step created and nothing else still needs.
- Write a Go migration only when SQL cannot express the change. See the next section.

## Go migrations

goose also runs migrations written in Go. A Go migration is a pair of functions, up and down,
registered under a version number. goose orders it among the SQL files by that number, records it
in `goose_db_version` the same way, and runs each step in its own transaction. To the version
check, the snapshots and `db status`, `db down` and `db rollback`, it is the same as a SQL
migration.

Pick Go over SQL when the change needs logic that SQL cannot express in a statement or two, for
example:

- parsing a value stored as JSON or TOML text and writing its fields to their own columns or rows;
- reading a file outside the database, such as `config.toml`, and importing it;
- a rewrite that has to decide row by row, beyond what `CASE` handles cleanly.

Adding a column, a table or an index, or a backfill with `UPDATE ... SET ... = (SELECT ...)`,
stays in SQL. SQL migrations are easier to review and are frozen as written. A Go migration
calls code that can change later, so it must use only the `*sql.Tx` it is given, plain SQL and
the standard library. It must not call `Store` methods or anything else that follows the current
schema.

To add one:

1. Take the next free number, shared with the SQL files, and create
   `internal/store/<NNNNN>_<what>.go` in package `store`.
2. Register both steps from the file's `init`, named for the file:

   ```go
   func init() {
       goMigrations = append(goMigrations, goMigration{
           Name: "00004_split_settings.go",
           Up:   splitSettingsUp,
           Down: splitSettingsDown,
       })
   }

   func splitSettingsUp(ctx context.Context, tx *sql.Tx) error { ... }
   func splitSettingsDown(ctx context.Context, tx *sql.Tx) error { ... }
   ```

   The store turns goose's global registry off, so `goose.AddMigrationContext` has no effect
   here. `goMigrations` is the one list the store applies (`newMigrator`) and counts
   (`Migrations` and `KnownVersion`). A migration goose applies that `KnownVersion` did not count
   would make the next open refuse the database as too new.
3. `TestEveryMigrationFileIsNumbered` checks that the name is numbered, that it matches a file,
   and that both steps are set. `TestEveryMigrationRoundTrips` runs it up, down and up again
   with the SQL files. Add a test for the data it moves. The `settingCopies` migration in
   `migrate_test.go` shows the shape.

## Where state.db is going

- `state.db` is the durable home for the board's state. New state goes in its tables, not in new
  files next to it.
- Configuration is moving into SQLite too. `config.toml` stays as an import and export format: a
  migration imports it once, and commands export the configuration back to TOML for editing,
  review and sharing.
- Migrations add before they remove, as in the rules above. Data moves to its new place in one
  release, and the old place goes in a later one, after every build that reads it has been
  replaced.
- A down step never loses data. `db down` puts the database back where the previous build can use
  it, with everything written since still there. A snapshot restore returns to the snapshot's
  contents, and the database it replaced is kept as a snapshot of its own.
