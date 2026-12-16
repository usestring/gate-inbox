# state.db migrations, snapshots and rollback

`state.db` records its schema version, and every change to its schema is a numbered migration with
a step up and a step down. The migrations are [goose](https://github.com/pressly/goose) SQL files
compiled into the binary, in [`internal/store/migrations/`](../internal/store/migrations/), plus
any [Go migrations](#go-migrations) for changes SQL cannot express. goose
keeps the record of applied versions in a `goose_db_version` table inside `state.db`, except for
compatible migrations after version 8, which are recorded beside it in
`gate_inbox_compatible_versions` (see [Where applied versions are recorded](#where-applied-versions-are-recorded)).
Every schema change is expand-only: see [Changing the schema: expand and contract](#changing-the-schema-expand-and-contract).

## What happens when you upgrade

The board, each session's MCP server and every `gate-inbox` command open `state.db`, but only two
of them ever migrate an existing one forward: the board, when it starts, and `gate-inbox db up`.
Every other process that finds the database older than its build (a session's MCP server, a hook,
`spawn`, `kill`, any other verb, a development build run from a temp dir) leaves the database
exactly as it was: no migration, no snapshot. When every pending migration
[may wait](#migrations-that-may-wait), it works on the database as it is. Otherwise it refuses with an
error that names both versions; reading still works. A new, empty database is built by whichever
process opens it first.

On 2026-12-16 a development build's `spawn`, run without `GATE_INBOX_HOME`, migrated the live
`state.db` forward, and the installed board could not start until it was stepped back by hand. That
is what the rule above prevents.

When the board or `db up` finds migrations pending, it:

1. takes an exclusive lock on `state.db.lock`, next to the database;
2. checks for live processes from older builds that the pending migrations would break (see
   [Compatible migrations](#compatible-migrations)). A compatible migration after version 8
   breaks none of them, so in practice this only matters for a database older than version 8. If
   there are any, it does not migrate. When every pending migration
   [may wait](#migrations-that-may-wait), the board starts on the schema it found and applies them
   later; otherwise it, or `db up`, refuses and names each process;
3. copies the database to `state.db.snapshots/<version>-<UTC time>.db`, named for the version it
   was at;
4. applies each pending migration in its own transaction, and records the database's
   [minimum compatible build](#compatible-migrations).

Any other process that opens the database meanwhile waits for the lock, for up to two minutes. It
then finds nothing left to apply. When nothing is pending, opening the database takes no lock and
no snapshot. It reads the version table and goes on.

## Compatible migrations

Every migration declares, in `migrationCompatible` in
[`internal/store/compat.go`](../internal/store/compat.go), whether a build that does not know it
can still read and write the database safely once it is applied. Adding a table, or a column with a
default, is compatible: the older build never names it. Moving, renaming, retyping or dropping
anything an older build reads or writes is not. `TestEveryMigrationDeclaresCompatibility` fails
for a migration with no entry, and a migration without one counts as not compatible.

The database records its minimum compatible build in SQLite's `user_version` header field: the
newest applied migration that is not compatible. A build that knows that version keeps reading and
writing the database even when it is newer than the build, so a board migrating past a session's
MCP server no longer breaks that server's tools. The value is raised before the migrations run and
set exactly after, and `db down` sets it again. A database with no value recorded (0), which every
build before #1240 leaves, is refused by any build older than it, as before.

Before migrating, the board or `db up` lists the live processes that use the database and that
the pending migrations would break. A build that registered (below) reads the minimum compatible
build, so only a pending migration that is not compatible and that it does not know breaks it. A
build from before this mechanism (every build before #1240) reads `goose_db_version` alone and
refuses any version there newer than its own, so only a pending migration recorded in that table
breaks it: one at version 8 or below, or a breaking one. It finds the processes two ways:

- the board and every MCP server register in `state.db.procs/`, one file each, holding a lock on
  it for as long as they run and naming the newest migration they know; an entry whose lock can be
  taken is stale and removed;
- on Linux, any process whose executable is named `gate-inbox*` (or like the running one), is a
  different binary and has this state directory in its environment, and did not register. Its
  version is unknown and counts as older. Relays are left out, because they never open the
  database and start each worker on the installed binary: every `mcp-relay`, and an `mcp` that has
  a gate-inbox child and is not itself a relay's worker.

If any are live, it does not migrate. When every pending migration may wait, the board starts
anyway (see below). Otherwise, and always for `db up`, it refuses and names each one by pid and
command line. Quit them (restart those sessions, or reconnect their `gate-inbox` MCP server), or
apply the migration anyway with `gate-inbox db up --allow-breaking-migration` or by starting the
board as `gate-inbox --allow-breaking-migration`.

### Migrations that may wait

Every migration also declares, in `migrationRunsWithout` in the same file, whether this build still
works on a database that has not applied it, with what the migration adds switched off. The code
that uses what such a migration adds checks that it is there first. For `00009_archive_reasons`,
archive reasons are not saved or shown until the migration lands (`hasArchiveReasons` in
`internal/store/archivereason.go`).

When the board's migration is held by live older builds and every pending migration may wait, the
board starts on the schema it found and logs the processes that held it. It looks again every
minute and applies the migrations once the last of those processes has gone, without a restart. A
session's MCP server, a hook or a verb from the new build works on that schema too. On 2026-12-16
the board refused to start while any session's older MCP server was live, which lasts until every
session restarts. That is what this prevents. A pending migration that may not wait still holds the
board's start with the refusal above.

The board installs its binary (`$GATE_INBOX_HOME/bin/gate-inbox`) before it opens `state.db` or
does anything else that can fail. Every session's MCP server since #1234 is a relay in front of a
worker, and the relay restarts its worker on the installed binary by itself once the worker owes
the session nothing, so those servers move to the new build without anyone touching them. Only
the `gate-inbox mcp` servers that Claude Code started directly, before the relay existed, stay on
their old build until their session restarts; that is what the next section is for.

## Where applied versions are recorded

On 2026-12-16 a board could not apply `00009_archive_reasons`, a new table declared compatible,
because about 35 `gate-inbox mcp` servers from builds before #1240 were still live. Claude Code had
started them directly, one per session, and nothing restarts them. Those builds read
`goose_db_version` and nothing else: any version there above the newest they carry makes them
refuse the database. So the list never cleared, and every later migration would have waited on it
too.

Builds since then record versions in two places:

- `goose_db_version` holds every migration up to version 8 (`legacyHorizon` in
  [`internal/store/sidetable.go`](../internal/store/sidetable.go)), and any breaking migration.
  This is the chain builds before #1240 see. A breaking migration recorded there still makes them
  refuse the database, which is what should happen.
- `gate_inbox_compatible_versions` holds every compatible migration after version 8. Builds before
  #1240 never read it. To them the database stays at version 8, which they know, and the tables
  those migrations added are ones they never use.

Newer builds read the two tables as one set of applied versions, everywhere: the version check,
what is pending, the minimum compatible build, `db status`, snapshot names, `db down` and
`db rollback`. goose applies and steps down migrations through a store that writes each version
to the table it belongs in and reads both.

- A database whose `goose_db_version` already holds 9, because a board from before this change
  migrated it, is left as it is and read correctly. `db down` removes 9 from whichever table holds it.
- `db down` past the last version in `gate_inbox_compatible_versions` also drops that table, so the
  schema ends up exactly as an older build left it. `db rollback` brings back the table as it was in
  the snapshot.
- A breaking version 10 on top of a compatible 9 goes in `goose_db_version` (`1..8, 10`, with 9
  beside it). Builds before #1240 refuse it as too new, newer builds read `1..10`, and `db down`
  takes 10 and then 9 off their own tables.
- Builds made from #1224 (14 December) up to this change carry 9 as well, and read
  `goose_db_version` alone. If one of them opens a database that has 9 only in
  `gate_inbox_compatible_versions`, it tries to apply 9 itself and fails on the table that is
  already there. One that was live when the board migrated would already have recorded 9 in
  `goose_db_version`, so this happens only when such a build is started afterwards. Those from
  #1234 on run behind a relay, which moves them to the installed binary. To run one of the others,
  including an older board, step the database down to 8 first.
- Never lower `legacyHorizon`. Databases already record the versions above it in the new table.

A database written by a build from before versioned migrations has no version table. The first
open replays the old schema steps over it one last time, which brings any older database up to
date, and records it at version 1, the baseline. Its snapshot is named version `0`. A new database
is built from the migrations alone. The test `TestBaselineMatchesTheLegacySchema` checks that both
routes give the same schema.

## Running an older build again

A build will not write to a database it does not fully understand. It refuses when the database is
at a version newer than the build knows, unless the database's minimum compatible build is one the
build knows (see [Compatible migrations](#compatible-migrations)). It also refuses when the database's applied migrations do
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
| `gate-inbox db up [--allow-breaking-migration]` | Applies this build's pending migrations, after a snapshot, as the board's start does, but refuses instead of waiting while older builds hold them. The only verb that migrates forward. |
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
3. Declare it in `migrationCompatible` in `internal/store/compat.go` as `true`. Every new
   migration must be compatible: a build that does not know it keeps reading and writing the
   database after it. `TestNewMigrationsAreExpandOnly` fails on a migration after version 8 that
   is declared breaking, or whose up step does anything other than add a table, an index or a
   view, add a column that is nullable or has a default, or write rows. Never change the entry
   once it has shipped. Declare it in `migrationRunsWithout` too: `true` only if every use of what
   it adds checks that it is there and does without it otherwise, so the board can start before it
   is applied. Prefer `true` for a new table or column.
4. Re-record the schema golden with `GATE_INBOX_GOLDEN=write go test ./compat/` and review the
   diff.

Rules that keep upgrades safe:

- Follow [expand and contract](#changing-the-schema-expand-and-contract). It is the only way to
  change the schema.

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

## Changing the schema: expand and contract

A migration only ever adds. Builds of every age run against one `state.db` at once: the board,
each session's MCP server (some started weeks ago), hooks and CLI verbs. A migration that takes
away or changes something an older build uses breaks that build while it is still running.
Running builds are never asked to restart for a schema change, and the board never waits for
them. So every change to the schema is made in these steps:

1. **Expand.** A migration adds the new shape beside the old one: a new table, a new column that
   is nullable or has a default, a new index. Declared compatible. Older builds keep using the old
   shape and never touch the new one.
2. **Migrate the code.** This build and later ones write both shapes and read the new one. A
   backfill that copies old rows into the new shape is an `INSERT ... SELECT` or `UPDATE` in its
   own expand migration. If older builds keep writing the old shape, the newer code catches up on
   what they wrote when it reads. A trigger that keeps the two shapes in step, as `00004` does,
   acts on every older build's writes, so the check does not accept one; it needs an
   `allowedBreaking` entry like a contract step.
3. **Stop using the old shape.** A later release stops writing the old shape and stops reading it.
4. **Contract, maybe never.** Leave the old column or table where it is. A column nobody reads
   costs almost nothing in SQLite, and dropping it is a breaking migration: any build still
   running that names it starts failing. If it really has to go, the migration needs an entry in
   `allowedBreaking` in `internal/store/sidetable_test.go`, with the reason, and review of that
   entry. It is recorded in `goose_db_version`, and is applied only once every live build it
   would break has gone. Declare it in `migrationRunsWithout` as well, so the board starts on the
   older schema until then instead of refusing.

Renaming a column is expand (add the new one), migrate (copy and dual-write), and stop using the
old one. Retyping is the same with a new column. Splitting a table means adding the new tables and
backfilling them.

## Go migrations

goose also runs migrations written in Go. A Go migration is a pair of functions, up and down,
registered under a version number. goose orders it among the SQL files by that number, records it
the same way (in `goose_db_version`, or beside it when it is compatible and after version 8), and runs each step in its own transaction. To the version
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
