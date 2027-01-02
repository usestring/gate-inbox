package readyagent

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustStamp(t *testing.T, root string) string {
	t.Helper()
	digest, ok := treeStamp(root)
	if !ok {
		t.Fatalf("treeStamp(%s) ran past its bounds", root)
	}
	return digest
}

// edit rewrites path with the same length and a later time, so only
// following the link to it can tell.
func edit(t *testing.T, path string) {
	t.Helper()
	mustWrite(t, path, "edited")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

// Skill folders are often links into a repository: an edit behind a linked
// root or a linked skill folder changes the stamp.
func TestTreeStampFollowsLinkedRootsAndFolders(t *testing.T) {
	repo := t.TempDir()
	mustWrite(t, filepath.Join(repo, "skills", "linked", "SKILL.md"), "before")
	mustWrite(t, filepath.Join(repo, "tree", "own", "SKILL.md"), "before")

	home := t.TempDir()
	root := filepath.Join(home, "linked-root")
	if err := os.Symlink(filepath.Join(repo, "tree"), root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "skills", "linked"), filepath.Join(repo, "tree", "linked")); err != nil {
		t.Fatal(err)
	}

	base := mustStamp(t, root)
	edit(t, filepath.Join(repo, "tree", "own", "SKILL.md"))
	afterRoot := mustStamp(t, root)
	if afterRoot == base {
		t.Fatal("an edit under a linked root left the stamp alone")
	}
	edit(t, filepath.Join(repo, "skills", "linked", "SKILL.md"))
	if mustStamp(t, root) == afterRoot {
		t.Fatal("an edit to SKILL.md inside a linked skill folder left the stamp alone")
	}
}

// A link back to a folder being walked is recorded, not followed forever.
func TestTreeStampStopsAtALinkLoop(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "skill", "SKILL.md"), "x")
	if err := os.Symlink(root, filepath.Join(root, "skill", "back")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("self", filepath.Join(root, "self")); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- mustStamp(t, root) }()
	select {
	case first := <-done:
		if mustStamp(t, root) != first {
			t.Fatal("a tree with a loop stamped differently twice")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("treeStamp followed a link loop")
	}
}

// A tree past the entry or depth bound can't be checked, so its Context
// matches nothing and no agent is composed for it.
func TestATreePastTheBoundsIsUnchecked(t *testing.T) {
	wide := t.TempDir()
	for i := 0; i <= treeMaxEntries; i++ {
		mustWrite(t, filepath.Join(wide, fmt.Sprintf("f%05d", i)), "")
	}
	if _, ok := treeStamp(wide); ok {
		t.Fatal("a tree past the entry bound was stamped as checked")
	}
	deep := t.TempDir()
	path := deep
	for i := 0; i <= treeMaxDepth; i++ {
		path = filepath.Join(path, "d")
	}
	mustWrite(t, filepath.Join(path, "SKILL.md"), "")
	if _, ok := treeStamp(deep); ok {
		t.Fatal("a tree past the depth bound was stamped as checked")
	}

	home := t.TempDir()
	if err := os.Symlink(wide, filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wide, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Kind: ToolClaude, Tool: ToolClaude, Dir: t.TempDir()}
	for i := 0; i <= treeMaxEntries; i++ {
		mustWrite(t, filepath.Join(wide, "skills", fmt.Sprintf("s%05d", i)), "")
	}
	if got := Context(spec, ContextInputs{Home: home, Now: time.Now()}); got != Unchecked {
		t.Fatalf("Context = %q, want Unchecked", got)
	}
}

// One warmer pass stamps a skills folder of about 250 linked skills; it
// runs every readyTick, so its cost is logged for the PR.
func TestTreeStampCostOver250LinkedSkills(t *testing.T) {
	repo, root := t.TempDir(), t.TempDir()
	for i := 0; i < 250; i++ {
		skill := filepath.Join(repo, fmt.Sprintf("skill-%03d", i))
		mustWrite(t, filepath.Join(skill, "SKILL.md"), "x")
		mustWrite(t, filepath.Join(skill, "references", "notes.md"), "x")
		mustWrite(t, filepath.Join(skill, "scripts", "run.sh"), "x")
		if err := os.Symlink(skill, filepath.Join(root, filepath.Base(skill))); err != nil {
			t.Fatal(err)
		}
	}
	mustStamp(t, root)
	const passes = 20
	start := time.Now()
	for range passes {
		mustStamp(t, root)
	}
	t.Logf("one pass over 250 linked skills (1,750 entries): %v", time.Since(start)/passes)
}

// A skill's installed dependencies and hidden folders are not entered, so
// a browser library inside one does not run the walk past its bounds.
func TestTreeStampSkipsDependencyAndHiddenFolders(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "skill", "SKILL.md"), "x")
	for i := 0; i <= treeMaxEntries; i++ {
		mustWrite(t, filepath.Join(root, "skill", "node_modules", "lib", fmt.Sprintf("f%05d", i)), "")
	}
	mustWrite(t, filepath.Join(root, "skill", ".git", "a", "b", "c", "d", "e", "f", "HEAD"), "")
	base := mustStamp(t, root)
	edit(t, filepath.Join(root, "skill", "SKILL.md"))
	if mustStamp(t, root) == base {
		t.Fatal("an edit to SKILL.md beside a dependency folder left the stamp alone")
	}
}
