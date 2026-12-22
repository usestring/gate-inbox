package testbin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestInstallReusesABuildUntilTheSourceChanges(t *testing.T) {
	cacheDir = t.TempDir()
	t.Cleanup(func() { cacheDir = "" })
	module := t.TempDir()
	write(t, filepath.Join(module, "go.mod"), "module example.test/testbin\n\ngo 1.27\n")
	write(t, filepath.Join(module, "main.go"), "package main\n\nfunc main() { println(\"first\") }\n")
	spec := Spec{Dir: module, Target: ".", Env: append(tmuxtest.Environ(), "GOWORK=off", "GOFLAGS=")}

	first := filepath.Join(t.TempDir(), "bin")
	if err := Install(first, spec); err != nil {
		t.Fatal(err)
	}
	// A new test process: nothing remembered in memory, only the cache on disk.
	clear(inProc)
	again := filepath.Join(t.TempDir(), "bin")
	if err := Install(again, spec); err != nil {
		t.Fatal(err)
	}
	if !sameFile(t, first, again) {
		t.Fatal("the second install rebuilt unchanged source")
	}
	if got := run(t, again); got != "first" {
		t.Fatalf("cached binary printed %q", got)
	}
	// A write through one caller's link would change every later run's binary.
	if f, err := os.OpenFile(again, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Fatal("an installed binary is writable, so a write through it would change the cached build")
	}

	write(t, filepath.Join(module, "main.go"), "package main\n\nfunc main() { println(\"second\") }\n")
	clear(inProc)
	changed := filepath.Join(t.TempDir(), "bin")
	if err := Install(changed, spec); err != nil {
		t.Fatal(err)
	}
	if got := run(t, changed); got != "second" {
		t.Fatalf("after a source change the binary printed %q, want a rebuild", got)
	}

	clear(inProc)
	flagged := filepath.Join(t.TempDir(), "bin")
	if err := Install(flagged, Spec{Dir: module, Target: ".", Env: spec.Env, Flags: []string{"-ldflags", "-s"}}); err != nil {
		t.Fatal(err)
	}
	if sameFile(t, changed, flagged) {
		t.Fatal("different build flags shared a cached binary")
	}
}

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	ai, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	bi, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(ai, bi)
}

func run(t *testing.T, bin string) string {
	t.Helper()
	out, err := exec.Command(bin).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", bin, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
