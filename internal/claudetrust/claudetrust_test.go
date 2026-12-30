package claudetrust

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// realTemp is a temporary directory under its resolved path, the spelling
// git answers with.
func realTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(tmuxtest.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// gitFile makes root/name a folder whose .git file points at gitDir.
func gitFile(t *testing.T, root, name, gitDir string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// gitLink makes root/name a folder whose .git is a symlink to target.
func gitLink(t *testing.T, root, name, target string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Record writes a Claude Code state file trusting dirs, as Claude Code
// would after its dialog. Tests only: the package itself never writes one.
func record(t *testing.T, path string, dirs ...string) {
	t.Helper()
	projects := map[string]any{}
	for _, dir := range dirs {
		projects[dir] = map[string]bool{"hasTrustDialogAccepted": true}
	}
	raw, _ := json.Marshal(map[string]any{"projects": projects})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFolderFollowsClaudeCodesTrustRecord(t *testing.T) {
	root := realTemp(t)
	state := filepath.Join(root, ".claude.json")
	repo := filepath.Join(root, "repo")
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "-c", "user.email=t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "x")
	linked := filepath.Join(root, "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "feature", linked)
	clone := filepath.Join(root, "clone")
	git(t, root, "clone", "-q", repo, clone)
	// Folders whose .git file merely names the trusted repository: one
	// points at its git directory, one at the linked worktree's entry.
	claimsRepo := gitFile(t, root, "claims-repo", filepath.Join(repo, ".git"))
	claimsEntry := gitFile(t, root, "claims-entry", filepath.Join(repo, ".git", "worktrees", "wt"))
	// Folders whose .git is a link to the linked worktree's own .git file,
	// by absolute and by relative path, and a folder that is itself a link
	// to the worktree.
	linksAbsolute := gitLink(t, root, "links-absolute", filepath.Join(linked, ".git"))
	linksRelative := gitLink(t, root, "links-relative", filepath.Join("..", "wt", ".git"))
	aliased := filepath.Join(root, "aliased")
	if err := os.Symlink(linked, aliased); err != nil {
		t.Fatal(err)
	}

	// No record at all trusts nothing.
	if Folder(state, repo) {
		t.Fatal("a missing record trusted a folder")
	}
	record(t, state, repo)
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{repo, true},
		// Claude Code walks up to the root of the working tree...
		{sub, true},
		// ...and maps a linked worktree to its main checkout.
		{linked, true},
		// A fresh clone is a folder of its own.
		{clone, false},
		// A .git file alone makes no folder a worktree of anything.
		{claimsRepo, false},
		{claimsEntry, false},
		// Nor does a .git that only links to a worktree's .git file...
		{linksAbsolute, false},
		{linksRelative, false},
		// ...while the worktree reached through a link to it is the worktree.
		{aliased, true},
		{"", false},
		{"relative", false},
	} {
		if got := Folder(state, tc.dir); got != tc.want {
			t.Errorf("Folder(%q) = %v, want %v", tc.dir, got, tc.want)
		}
	}
	// A record that does not parse, or cannot be read, trusts nothing.
	if err := os.WriteFile(state, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Folder(state, repo) {
		t.Error("a malformed record trusted a folder")
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if Folder(state, repo) {
		t.Error("an unreadable record trusted a folder")
	}
}

func TestStatePathFollowsAMovedConfigDirectory(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if got := StatePath("/h/.claude", "/h"); got != "/h/.claude.json" {
		t.Errorf("default = %q", got)
	}
	if got := StatePath("/cfg", "/h"); got != "/cfg/.claude.json" {
		t.Errorf("moved = %q", got)
	}
	if got := StatePath("", "/h"); got != "/h/.claude.json" {
		t.Errorf("unset = %q", got)
	}
	// Claude Code moves the file whenever the variable is set, so naming
	// the default directory explicitly still moves it inside.
	t.Setenv("CLAUDE_CONFIG_DIR", "/h/.claude")
	if got := StatePath("/h/.claude", "/h"); got != filepath.Join("/h", ".claude", ".claude.json") {
		t.Errorf("explicit default = %q", got)
	}
}
