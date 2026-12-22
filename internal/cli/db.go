package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/usestring/gate-inbox/extension/cmdline"
	"github.com/usestring/gate-inbox/internal/singleton"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	usageDBStatus   = `db status [--json] [--db <path>]`
	usageDBBackups  = `db backups [--json] [--db <path>]`
	usageDBRollback = `db rollback <snapshot> [--json] [--db <path>]`
	usageDBDown     = `db down [--to <version>] [--json] [--db <path>]`
	usageDBUp       = `db up [--allow-breaking-migration] [--json] [--db <path>]`
)

func dbSection() section {
	return groupSection("State database", "db",
		"state.db's schema version, the snapshots taken before each migration, and the ways back",
		[]command{
			{name: "status", usage: usageDBStatus, about: "print state.db's schema version, the migrations this build would apply, and its snapshots; reads only", run: configCommand(runDBStatus)},
			{name: "backups", usage: usageDBBackups, about: "list the snapshots taken before each migration, newest first; the last five are kept", run: configCommand(runDBBackups)},
			{name: "rollback", usage: usageDBRollback, about: "with the board stopped, replace state.db's contents with a snapshot, after snapshotting it as it is", run: configCommand(runDBRollback)},
			{name: "up", usage: usageDBUp, about: "apply this build's pending migrations, after a snapshot; the board does this when it starts, and no other verb ever does", run: configCommand(runDBUp)},
			{name: "down", usage: usageDBDown, about: "with the board stopped, run the down step of each migration above --to (one step by default), after a snapshot; for handing state.db to an older build", run: configCommand(runDBDown)},
		})
}

// dbFlags declares the flags every db verb shares and returns the database
// the verb acts on.
func dbFlags(set *flag.FlagSet, configDir string) func() string {
	db := set.String("db", "", "state.db to act on instead of the board's own, such as a copy")
	return func() string {
		if *db != "" {
			return *db
		}
		return filepath.Join(configDir, "state.db")
	}
}

func runDBStatus(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageDBStatus)
	asJSON := cmdline.JSONFlag(set)
	path := dbFlags(set, configDir)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	status, err := store.Status(context.Background(), path())
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, status, describeStatus(status))
}

func describeStatus(status store.SchemaStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", status.Path)
	switch {
	case !status.Exists:
		fmt.Fprintf(&b, "not created yet; the first start builds it at version %d\n", status.Known)
	case !status.Tracked:
		fmt.Fprintf(&b, "schema version: none recorded (written by a build from before versioned migrations)\n")
		fmt.Fprintf(&b, "the next start snapshots it, brings it up to the baseline and stamps it at version %d\n", store.BaselineVersion)
	case status.Compatible:
		fmt.Fprintf(&b, "schema version: %d, newer than this build knows (%d), but every migration past it is compatible, so this build still reads and writes it\n", status.Version, status.Known)
	case status.Version > status.Known:
		fmt.Fprintf(&b, "schema version: %d, newer than this build knows (%d); this build will not write to it\n", status.Version, status.Known)
		fmt.Fprintf(&b, "run the newer build, or see `gate-inbox db backups` and `gate-inbox db rollback`\n")
	default:
		fmt.Fprintf(&b, "schema version: %d (this build knows up to %d)\n", status.Version, status.Known)
	}
	if status.MinBuild > 0 {
		fmt.Fprintf(&b, "minimum compatible build: one that knows version %d\n", status.MinBuild)
	}
	if len(status.Pending) == 0 {
		b.WriteString("pending: none\n")
	} else {
		b.WriteString("pending (applied by the board's next start or `" + program + " db up`):\n")
		for _, migration := range status.Pending {
			fmt.Fprintf(&b, "  %s\n", migration.Name)
		}
	}
	if len(status.Snapshots) == 0 {
		b.WriteString("snapshots: none")
	} else {
		fmt.Fprintf(&b, "snapshots: %d in %s, newest %s", len(status.Snapshots), store.SnapshotDir(status.Path), status.Snapshots[0].Name)
	}
	return b.String()
}

func runDBBackups(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageDBBackups)
	asJSON := cmdline.JSONFlag(set)
	path := dbFlags(set, configDir)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	snapshots, err := store.Snapshots(path())
	if err != nil {
		return err
	}
	if *asJSON {
		if snapshots == nil {
			snapshots = []store.Snapshot{}
		}
		return cmdline.Emit(out, true, snapshots, "")
	}
	if len(snapshots) == 0 {
		_, err := fmt.Fprintf(out, "no snapshots in %s; one is taken before each migration\n", store.SnapshotDir(path()))
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "snapshot\tversion\ttaken\tsize")
	for _, snapshot := range snapshots {
		fmt.Fprintf(w, "%s\t%d\t%s\t%d KB\n", snapshot.Name, snapshot.Version, snapshot.TakenAt.Local().Format(time.DateTime), snapshot.Size>>10)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "in %s; restore one with `%s db rollback <snapshot>`\n", store.SnapshotDir(path()), program)
	return err
}

// boardStopped refuses a verb that changes state.db under a running board,
// which holds what it read in memory and would write it straight back. It
// applies only to the board's own database, not a copy named with --db.
func boardStopped(configDir, path string) error {
	own := filepath.Join(configDir, "state.db")
	if !sameFile(own, path) {
		return nil
	}
	running, err := singleton.Running(configDir)
	if err != nil {
		return fmt.Errorf("cannot tell whether a board is running: %w", err)
	}
	if running {
		return fmt.Errorf("a board is running on %s; quit it first, then run this again", configDir)
	}
	return nil
}

func sameFile(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA == nil && errB == nil && absA == absB {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func runDBRollback(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageDBRollback)
	asJSON := cmdline.JSONFlag(set)
	path := dbFlags(set, configDir)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	if err := boardStopped(configDir, path()); err != nil {
		return err
	}
	result, err := store.Rollback(context.Background(), path(), operands[0])
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "restored %s: %s is at schema version %d\n", result.Restored.Name, path(), result.Restored.Version)
	if result.Saved.Name != "" {
		fmt.Fprintf(&b, "the database as it was is snapshot %s; `%s db rollback %s` undoes this\n", result.Saved.Name, program, result.Saved.Name)
	}
	if known := store.KnownVersion(); result.Restored.Version < known {
		fmt.Fprintf(&b, "this build migrates it to version %d again the next time it opens it; start the build that matches version %d to keep it there", known, result.Restored.Version)
	}
	return cmdline.Emit(out, *asJSON, result, strings.TrimSuffix(b.String(), "\n"))
}

func runDBDown(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageDBDown)
	asJSON := cmdline.JSONFlag(set)
	to := set.Int64("to", -1, "the version to step back to; one migration back by default, never below the baseline")
	path := dbFlags(set, configDir)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	if err := boardStopped(configDir, path()); err != nil {
		return err
	}
	result, err := store.MigrateDown(context.Background(), path(), *to)
	if err != nil {
		return err
	}
	human := fmt.Sprintf("stepped %s down from version %d to %d; the database as it was is snapshot %s\n"+
		"this build migrates it forward again the next time it opens it; start the build that matches version %d to keep it there",
		path(), result.From, result.To, result.Saved.Name, result.To)
	if result.ConfigFile != "" {
		human += "\nwrote your settings to " + result.ConfigFile + " for the older build to read"
	}
	return cmdline.Emit(out, *asJSON, result, human)
}

// UpResult is what `db up` did.
type UpResult struct {
	Path string `json:"path"`
	From int64  `json:"from"`
	To   int64  `json:"to"`
}

// runDBUp is the one verb besides the board's start that migrates state.db
// forward. Before a migration older builds cannot work beside, it refuses
// while processes from such builds still use the database, unless
// --allow-breaking-migration says to go ahead.
func runDBUp(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageDBUp)
	asJSON := cmdline.JSONFlag(set)
	allowBreaking := set.Bool("allow-breaking-migration", false, "apply a migration older builds cannot work beside even while processes from them still use the database")
	path := dbFlags(set, configDir)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	before, err := store.Status(context.Background(), path())
	if err != nil {
		return err
	}
	store.AllowMigrations()
	if *allowBreaking {
		store.AllowBreakingMigrations()
	}
	// Not Open, which leaves the database behind when live older builds
	// hold a migration that may wait: asked to migrate, say why it cannot.
	if err := store.MigrateNow(path()); err != nil {
		return err
	}
	after, err := store.Status(context.Background(), path())
	if err != nil {
		return err
	}
	result := UpResult{Path: path(), From: before.Version, To: after.Version}
	human := fmt.Sprintf("%s is at schema version %d; nothing was pending", result.Path, result.To)
	if result.To != result.From || !before.Exists {
		human = fmt.Sprintf("migrated %s from schema version %d to %d", result.Path, result.From, result.To)
	}
	return cmdline.Emit(out, *asJSON, result, human)
}
