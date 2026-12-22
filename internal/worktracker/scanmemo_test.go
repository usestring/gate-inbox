package worktracker

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// A row whose text has not changed is found holding what it held, and a
// change to the text, to the repository it is read against, or to the
// submodule names is read afresh.
func TestDiscoverRescansOnlyWhatChanged(t *testing.T) {
	now := time.Unix(1700000000, 0)
	f := &fakeForge{health: forge.Health{OK: true}}
	git := &switchableGit{fakeGit: fakeGit{remote: "https://github.com/example-org/sample-repo.git", names: map[string]string{"go": "example-org/go"}}}
	tr := tracker(t, git, f, &now)
	session := Session{ID: "s1", Dir: "/repo", Text: "working on PR #39 and go#7", Live: true}

	first := tr.Discover(session)
	again := tr.Discover(session)
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("an unchanged row read %v, then %v", first, again)
	}
	if !hasPR(first, "example-org/sample-repo", 39) || !hasPR(first, "example-org/go", 7) {
		t.Fatalf("refs = %v, want PR 39 in sample-repo and 7 in go", first)
	}

	session.Text += "\nalso PR #40"
	if got := tr.Discover(session); !hasPR(got, "example-org/sample-repo", 40) {
		t.Fatalf("a changed text was not read again: %v", got)
	}

	git.remote = "https://github.com/example-org/other.git"
	if got := tr.Discover(session); !hasPR(got, "example-org/other", 39) {
		t.Fatalf("a changed remote was not read again: %v", got)
	}

	git.names = map[string]string{"go": "example-org/go-next"}
	tr.names = map[string]namedRepos{}
	if got := tr.Discover(session); !hasPR(got, "example-org/go-next", 7) {
		t.Fatalf("changed submodule names were not read again: %v", got)
	}

	// A caller editing what it was handed cannot reach the kept scan.
	got := tr.Discover(session)
	for i := range got {
		got[i].Number = 0
	}
	if again := tr.Discover(session); !hasPR(again, "example-org/other", 39) {
		t.Fatalf("an edit to a returned slice reached the kept scan: %v", again)
	}

	// A row that leaves the board leaves the memo.
	tr.Refresh(nil)
	if _, kept := tr.scans["s1"]; kept {
		t.Fatalf("the scan outlived its row")
	}
}

type switchableGit struct{ fakeGit }

func (g *switchableGit) Remote(string) (string, bool)   { return g.remote, g.remote != "" }
func (g *switchableGit) Names(string) map[string]string { return g.names }

func hasPR(refs []workspec.Ref, repo string, number int) bool {
	for _, ref := range refs {
		if ref.Kind == workspec.KindPR && ref.Repo == repo && ref.Number == number {
			return true
		}
	}
	return false
}

// A work pass over a board of the operator's shape: 800 rows, each with a
// launch prompt and a screen's worth of text, nothing changed since the last
// pass.
func BenchmarkDiscoverAnUnchangedBoard(b *testing.B) {
	now := time.Unix(1700000000, 0)
	f := &fakeForge{health: forge.Health{OK: true}}
	tr := New(fakeGit{remote: "https://github.com/example-org/sample-repo.git"}, f, f)
	tr.Now = func() time.Time { return now }
	screen := strings.Repeat("⏺ Bash(go test ./...)\n  ⎿  ok  example-org/sample-repo#12 https://github.com/example-org/sample-repo/pull/9\n", 60)
	sessions := make([]Session, 800)
	for i := range sessions {
		sessions[i] = Session{ID: fmt.Sprintf("s%04d", i), Dir: "/repo", Text: "Fix ABC-100002 in PR #39\n" + screen}
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, s := range sessions {
			tr.Discover(s)
		}
	}
}
