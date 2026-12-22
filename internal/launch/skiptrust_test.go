package launch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(tmuxtest.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A codex launch with permissions skipped trusts its own directory for that
// launch under every key codex files trust by: the directory, its git root,
// and a linked worktree's main checkout. Prompts on, or a tool not marked,
// carries no override.
func TestSkipLaunchTrustsItsOwnDirectoryForThatLaunch(t *testing.T) {
	tool := config.Tool{Command: "codex", SkipPermissionsFlag: "--dangerously-bypass-approvals-and-sandbox", SkipPermissionsTrustsDir: true}
	main := resolved(t, t.TempDir())
	gitIn(t, main, "init", "-q")
	gitIn(t, main, "-c", "user.email=fixture", "-c", "user.name=fixture", "commit", "-q", "--allow-empty", "-m", "init")
	sub := filepath.Join(main, "sub.dir")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	linkedDir := filepath.Join(resolved(t, t.TempDir()), "wt")
	gitIn(t, main, "worktree", "add", "-q", linkedDir)
	plain := resolved(t, t.TempDir())

	for _, c := range []struct {
		dir  string
		want []string
	}{
		{plain, []string{plain}},
		{sub, []string{sub, main}},
		{linkedDir, []string{linkedDir, main}},
	} {
		got, err := WithSkipPermissions("codex", tool, "codex", c.dir, true)
		if err != nil {
			t.Fatal(err)
		}
		flagged, override, ok := strings.Cut(got, " -c ")
		if !ok || flagged != "codex "+tool.SkipPermissionsFlag {
			t.Fatalf("launch in %s = %q, want the skip flag then one -c override", c.dir, got)
		}
		var entries []string
		for _, dir := range c.want {
			entries = append(entries, `"`+dir+`"={trust_level="trusted"}`)
		}
		if want := tmux.ShellQuote("projects={" + strings.Join(entries, ",") + "}"); override != want {
			t.Errorf("launch in %s: override %s, want %s", c.dir, override, want)
		}
	}

	if got, _ := WithSkipPermissions("codex", tool, "codex", plain, false); got != "codex" {
		t.Errorf("prompts on = %q, want the command unchanged", got)
	}
	unmarked := tool
	unmarked.SkipPermissionsTrustsDir = false
	if got, _ := WithSkipPermissions("codex", unmarked, "codex", plain, true); strings.Contains(got, " -c ") {
		t.Errorf("a tool not marked skip_permissions_trusts_dir got %q", got)
	}
}

// agy takes the same trust as one JSON --settings override, which it reads
// for that launch and never saves.
func TestSkipLaunchTrustsItsDirectoryForAgy(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	tool := cfg.Tools["antigravity"]
	if !tool.SkipPermissionsTrustsDir {
		t.Fatal("the antigravity block does not trust a skip launch's directory")
	}
	dir := filepath.Join(resolved(t, t.TempDir()), "it's here")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := WithSkipPermissions("antigravity", tool, "agy", dir, true)
	if err != nil {
		t.Fatal(err)
	}
	want := "agy --dangerously-skip-permissions --settings " + tmux.ShellQuote(`{"trustedWorkspaces":["`+dir+`"]}`)
	if got != want {
		t.Fatalf("agy skip launch = %q, want %q", got, want)
	}
	if got, _ := WithSkipPermissions("antigravity", tool, "agy", dir, false); got != "agy" {
		t.Errorf("prompts on = %q, want the command unchanged", got)
	}
}

func TestTOMLStringEscapes(t *testing.T) {
	if got, want := tomlString("a\"b\\c\x01"), `"a\"b\\c\u0001"`; got != want {
		t.Fatalf("tomlString = %s, want %s", got, want)
	}
}
