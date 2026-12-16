package compat

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// TestCLIVerbsNeverMigrate runs the built binary's verbs against a state.db
// one migration behind it, as a development build run without
// GATE_INBOX_HOME found the live one on 2026-12-16: its `spawn` and `kill`
// migrated the database forward, and the installed board and `gi` could not
// start until someone stepped it back by hand. Every verb must leave it at
// its version; only `db up` (or the board's start) moves it.
func TestCLIVerbsNeverMigrate(t *testing.T) {
	exe := buildBinary(t)
	s := newScratch(t)
	path := filepath.Join(s.home, "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	down, err := store.MigrateDown(context.Background(), path, -1)
	if err != nil {
		t.Fatal(err)
	}
	older := down.To

	runIn := func(args ...string) (string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Env = s.env()
		cmd.Dir = s.root
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatalf("run %v: %v", args, err)
		}
		return out.String(), code
	}
	version := func() int64 {
		t.Helper()
		status, err := store.Status(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		return status.Version
	}

	for _, args := range [][]string{
		{"kill", "gi_nope"},
		{"sessions"},
		{"spawn", "--prompt", "hello"},
		{"send", "gi_nope", "hello"},
		{"config", "get", "editor"},
	} {
		out, code := runIn(args...)
		if got := version(); got != older {
			t.Fatalf("%v moved state.db from version %d to %d:\n%s", args, older, got, out)
		}
		if args[0] == "kill" || args[0] == "sessions" {
			if code == 0 || !strings.Contains(out, "older than this gate-inbox build") {
				t.Errorf("%v exited %d without saying the database is older:\n%s", args, code, out)
			}
		}
	}

	if out, code := runIn("db", "up"); code != 0 {
		t.Fatalf("db up exited %d:\n%s", code, out)
	}
	if got := version(); got != store.KnownVersion() {
		t.Fatalf("version %d after db up, want %d", got, store.KnownVersion())
	}
	// The scratch world has no tmux, so the verb fails further on, but no
	// longer on the database.
	if out, _ := runIn("sessions"); strings.Contains(out, "older than this gate-inbox build") {
		t.Fatalf("sessions still refuses after db up:\n%s", out)
	}
}
