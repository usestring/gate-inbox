package sessioncmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// A linked worktree counts as trusted when the main checkout it was added
// from is, because that is the entry Claude Code reads for it; a worktree of
// a repository nobody trusted does not, and neither does a trusted
// directory above a repository's root.
func TestClaudeTrustsALinkedWorktreeOfATrustedRepository(t *testing.T) {
	root := resolvedTempDir(t)
	trusted := filepath.Join(root, "repo")
	gitInit(t, trusted)
	gitRun(t, trusted, "-c", "user.email=t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	linked := filepath.Join(trusted, "worktrees", "feature")
	gitRun(t, trusted, "worktree", "add", "-q", "-b", "feature", linked)
	linkedSub := filepath.Join(linked, "pkg")
	if err := os.MkdirAll(linkedSub, 0o755); err != nil {
		t.Fatal(err)
	}

	stranger := filepath.Join(root, "other")
	gitInit(t, stranger)
	gitRun(t, stranger, "-c", "user.email=t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	strangerLinked := filepath.Join(root, "other-feature")
	gitRun(t, stranger, "worktree", "add", "-q", "-b", "feature", strangerLinked)

	// Trust held on a plain parent of a repository: Claude Code stops its
	// walk at the working tree's root, so it does not reach this.
	parent := filepath.Join(root, "work")
	inParent := filepath.Join(parent, "repo")
	gitInit(t, inParent)

	// Trust on a directory between the launch and the working tree's root.
	packages := filepath.Join(trusted, "packages")
	api := filepath.Join(packages, "api")
	if err := os.MkdirAll(api, 0o755); err != nil {
		t.Fatal(err)
	}

	state := filepath.Join(t.TempDir(), ".claude.json")
	body, _ := json.Marshal(map[string]any{"projects": map[string]any{
		trusted: map[string]any{"hasTrustDialogAccepted": true},
		parent:  map[string]any{"hasTrustDialogAccepted": true},
	}})
	if err := os.WriteFile(state, body, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dir string
		want      bool
	}{
		{"a worktree of a trusted repository", linked, true},
		{"a subdirectory of that worktree", linkedSub, true},
		{"a worktree of an untrusted repository", strangerLinked, false},
		{"the untrusted repository itself", stranger, false},
		{"a repository under a trusted plain directory", inParent, false},
	} {
		if got := claudeTrusts(state, tc.dir); got != tc.want {
			t.Errorf("%s: claudeTrusts(%q) = %v, want %v", tc.name, tc.dir, got, tc.want)
		}
	}

	// Trust on packages covers packages/api: the walk up to the root meets it.
	only := filepath.Join(t.TempDir(), ".claude.json")
	body, _ = json.Marshal(map[string]any{"projects": map[string]any{
		packages: map[string]any{"hasTrustDialogAccepted": true},
	}})
	if err := os.WriteFile(only, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if !claudeTrusts(only, api) {
		t.Errorf("trust on %q did not cover %q beneath it in the same repository", packages, api)
	}
	if claudeTrusts(only, trusted) {
		t.Errorf("trust on %q leaked up to the repository root %q", packages, trusted)
	}
}

// A bare repository's worktree has no main checkout to borrow trust from, so
// nothing but its own entry counts, whatever sits beside the bare directory.
func TestClaudeTrustsNoMainCheckoutForABareRepository(t *testing.T) {
	root := resolvedTempDir(t)
	seed := filepath.Join(root, "seed")
	gitInit(t, seed)
	gitRun(t, seed, "-c", "user.email=t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	bare := filepath.Join(root, "repo.git")
	gitRun(t, root, "clone", "-q", "--bare", seed, bare)
	linked := filepath.Join(root, "feature")
	gitRun(t, bare, "worktree", "add", "-q", "-b", "feature", linked)
	if got := mainCheckout(linked); got != "" {
		t.Fatalf("a bare repository's worktree found main checkout %q, want none", got)
	}
	state := filepath.Join(t.TempDir(), ".claude.json")
	body, _ := json.Marshal(map[string]any{"projects": map[string]any{
		root: map[string]any{"hasTrustDialogAccepted": true},
		bare: map[string]any{"hasTrustDialogAccepted": true},
	}})
	if err := os.WriteFile(state, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if claudeTrusts(state, linked) {
		t.Errorf("a bare repository's worktree borrowed trust it has no main checkout for")
	}
}

// The pin moves a spawn only when the directory was defaulted or lies outside
// the pin; one asked for at or under the pin, symlinked or not, opens where
// the launch would have opened anyway.
func TestPinnedLaunchHonoursADirectoryInsideThePin(t *testing.T) {
	root := resolvedTempDir(t)
	pinned := filepath.Join(root, "repo")
	inside := filepath.Join(pinned, "worktrees", "feature")
	outside := filepath.Join(root, "elsewhere")
	for _, dir := range []string{inside, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkIn := filepath.Join(root, "link-in")
	if err := os.Symlink(inside, linkIn); err != nil {
		t.Fatal(err)
	}
	linkOut := filepath.Join(pinned, "link-out")
	if err := os.Symlink(outside, linkOut); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dir string
		asked     bool
		want      string
	}{
		{"a directory inside the pin", inside, true, inside},
		{"the pinned directory itself", pinned, true, pinned},
		{"a symlink resolving inside the pin", linkIn, true, linkIn},
		{"a directory outside the pin", outside, true, pinned},
		{"a symlink under the pin resolving outside it", linkOut, true, pinned},
		{"no directory asked for", inside, false, pinned},
	} {
		if got := pinnedLaunch(tc.dir, tc.dir, pinned, tc.asked); got != tc.want {
			t.Errorf("%s: pinnedLaunch = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := pinnedLaunch(outside, outside, "", true); got != outside {
		t.Errorf("no pin: pinnedLaunch = %q, want %q", got, outside)
	}
}

// resolvedTempDir is a temporary directory with symlinks resolved, so paths
// built under it compare equal to the resolved ones git reports.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A child sent into a submodule of a fresh worktree -- a directory Claude Code
// has never trusted, outside both the caller's tree and the group pin -- opens
// in the worktree around it, which Claude trusts through its main checkout,
// rather than in the caller's directory with the submodule granted by
// --add-dir, which raises the add-directory dialog every time.
func TestLaunchDirectoryOpensASubmoduleOfANewWorktreeInTheWorktree(t *testing.T) {
	root := resolvedTempDir(t)
	main := filepath.Join(root, "repo")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	gitInit(t, main)
	for _, args := range [][]string{
		{"-C", main, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", main, "worktree", "add", "-q", filepath.Join(root, "checkouts", "feature")},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	linked := filepath.Join(root, "checkouts", "feature")
	submodule := filepath.Join(linked, "lib")
	if err := os.MkdirAll(submodule, 0o755); err != nil {
		t.Fatal(err)
	}
	gitInit(t, submodule)
	state := filepath.Join(t.TempDir(), ".claude.json")
	body, _ := json.Marshal(map[string]any{"projects": map[string]any{
		main: map[string]any{"hasTrustDialogAccepted": true},
	}})
	if err := os.WriteFile(state, body, 0o600); err != nil {
		t.Fatal(err)
	}
	prev := trustedByCLI
	t.Cleanup(func() { trustedByCLI = prev })
	trustedByCLI = func(store, dir string) bool { return store == "claude" && claudeTrusts(state, dir) }

	tool := config.Tool{TrustStore: "claude"}
	launch := launchDirectory(tool, main, submodule)
	if launch != linked {
		t.Fatalf("a spawn into a new worktree's submodule = %q, want the worktree %q", launch, linked)
	}
	if got := pinnedLaunch(launch, submodule, main, true); got != linked {
		t.Errorf("a pin on the main checkout moved the worktree launch to %q, want %q", got, linked)
	}
	if got := pinnedLaunch(launch, submodule, main, false); got != main {
		t.Errorf("a defaulted directory = %q, want the pin %q", got, main)
	}
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	gitInit(t, other)
	if got := pinnedLaunch(other, other, main, true); got != main {
		t.Errorf("another repository outside the pin = %q, want the pin %q", got, main)
	}
	if got := launchDirectory(config.Tool{}, main, submodule); got != main {
		t.Errorf("a tool with no trust_store = %q, want the caller's %q", got, main)
	}
}
