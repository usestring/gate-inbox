package grant

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestHasMetaAgreesWithTheShells runs each command under bash and zsh, where
// installed, and checks that a command HasMeta passes never runs the touch
// hidden in it, and that each hidden touch the shells do run is reported.
func TestHasMetaAgreesWithTheShells(t *testing.T) {
	commands := []string{
		`printf %s "fix(touch ran): x"`,
		`printf %s 'map(touch ran)'`,
		`printf %s "a; touch ran"`,
		`printf %s 'x' # $(touch ran)`,
		`printf %s "$(touch ran)"`,
		"printf %s \"`touch ran`\"",
		`printf %s (touch ran)`,
		`printf %s =(touch ran)`,
		`printf %s *(e:'touch ran':)`,
		`printf %s "x" ; touch ran`,
	}
	for _, shell := range []string{"bash", "zsh"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s not installed", shell)
			continue
		}
		for _, command := range commands {
			dir := t.TempDir()
			cmd := exec.Command(path, "-c", command)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			_ = cmd.Run()
			_, err := os.Stat(filepath.Join(dir, "ran"))
			ran := err == nil
			if ran && !HasMeta(command) {
				t.Errorf("%s ran a hidden command in %q, which HasMeta passed", shell, command)
			}
		}
	}
	for _, command := range commands[:4] {
		if HasMeta(command) {
			t.Errorf("HasMeta(%q) = true, want false for text the shell does not run", command)
		}
	}
}
