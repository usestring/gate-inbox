package grant

import (
	"os"
	"path/filepath"
	"testing"
)

// Parts reads a line as the simple commands it runs, each with the directory
// it runs in and each word as the shell passes it.
func TestPartsReadsEachCommandWhereItRuns(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	call := Call{Tool: "Bash", Input: map[string]any{"command": `cd sub && grep -E 'a|b' "my file" | tail -n 2`}, Cwd: dir}
	parts, ok := Parts(call)
	if !ok || len(parts) != 3 {
		t.Fatalf("Parts = %d parts, %v; want 3", len(parts), ok)
	}
	if !parts[0].Parsed.Cd {
		t.Errorf("first part is not read as the cd")
	}
	for _, p := range parts[1:] {
		if p.Cwd != filepath.Join(dir, "sub") || p.Session != dir {
			t.Errorf("%q runs in %q from session %q", p.Input["command"], p.Cwd, p.Session)
		}
	}
	grep := parts[1].Parsed.Words
	if got := grep[2]; got.Value != "a|b" || !got.Meta || !got.Literal {
		t.Errorf("quoted pattern = %+v, want the literal a|b marked Meta", got)
	}
	if got := grep[3]; got.Value != "my file" || got.Meta {
		t.Errorf("quoted file = %+v, want my file with no Meta", got)
	}
	if got := parts[1].Input["command"]; got != `grep -E 'a|b' 'my file'` {
		t.Errorf("part command = %q", got)
	}
	// a line the reader cannot follow is refused whole
	for _, line := range []string{"echo $(id)", "(cd sub; ls)", "ls &"} {
		if _, ok := Parts(Call{Tool: "Bash", Input: map[string]any{"command": line}, Cwd: dir}); ok {
			t.Errorf("Parts(%q) read a line it cannot follow", line)
		}
	}
}
