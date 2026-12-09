package grant

import (
	"os"
	"path/filepath"
	"testing"
)

// An allow rule reads a command Parts read by what it runs, and an
// unsandboxed-command grant reads it only as written.
func TestAllowRulesReadAPartByWhatItRuns(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "probe.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	part := func(command string, outside bool) Call {
		t.Helper()
		input := map[string]any{"command": command}
		if outside {
			input["dangerouslyDisableSandbox"] = true
		}
		parts, ok := Parts(Call{Tool: "Bash", Input: input, Cwd: dir})
		if !ok || len(parts) != 1 {
			t.Fatalf("Parts(%q) = %d parts, %v; want 1", command, len(parts), ok)
		}
		return parts[0]
	}
	unsandboxed := Grant{KindUnsandboxed, "tools/probe.sh"}
	for _, c := range []struct {
		name string
		got  bool
		want bool
	}{
		{"unsandboxed grant, as approved", Allows(unsandboxed, part("tools/probe.sh -v", true)), true},
		{"unsandboxed grant, same file", Allows(unsandboxed, part("./tools/probe.sh -v", true)), true},
		// a wrapper or an assignment in front is part of what was approved
		{"unsandboxed grant, wrapped", Allows(unsandboxed, part("timeout 5 tools/probe.sh", true)), false},
		{"unsandboxed grant, assignment", Allows(unsandboxed, part("NO_COLOR=1 tools/probe.sh", true)), false},
		{"rule, wrapped", MatchesAllow("Bash(git status)", part("timeout 5 git status", false)), true},
		{"rule, safe assignment", MatchesAllow("Bash(git status)", part("NO_COLOR=1 git status", false)), true},
		{"rule, assignment that changes the program", MatchesAllow("Bash(git status)", part("GIT_DIR=/x git status", false)), false},
		{"rule, env with a safe assignment", MatchesAllow("Bash(git status)", part("env NO_COLOR=1 git status", false)), true},
		{"rule, env with an assignment that changes the program", MatchesAllow("Bash(git status)", part("env LD_PRELOAD=/x.so git status", false)), false},
		{"rule, outside the sandbox", MatchesAllow("Bash(git status)", part("git status", true)), false},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}
