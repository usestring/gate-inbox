package hostmove

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// fakeBoard records the calls a move makes on it, in order, across both
// boards.
type fakeBoard struct {
	name                            string
	log                             *[]string
	exportErr, importErr, finishErr error
	abortErr                        error
}

func (b fakeBoard) Name() string { return b.name }

func (b fakeBoard) Export(id string) (sessioncmd.MoveExport, error) {
	*b.log = append(*b.log, b.name+" export "+id)
	return sessioncmd.MoveExport{Session: id, Digest: "d1", Cwd: "/src/repo/sub"}, b.exportErr
}

func (b fakeBoard) Import(export sessioncmd.MoveExport, directory string) (sessioncmd.Session, error) {
	*b.log = append(*b.log, b.name+" import "+export.Session+" in "+directory)
	if b.importErr != nil {
		return sessioncmd.Session{}, b.importErr
	}
	return sessioncmd.Session{ID: "new1", Running: true}, nil
}

func (b fakeBoard) Finish(id, digest string) (sessioncmd.Session, error) {
	*b.log = append(*b.log, b.name+" finish "+id+" "+digest)
	return sessioncmd.Session{ID: id, Archived: true}, b.finishErr
}

func (b fakeBoard) Abort(id string) error {
	*b.log = append(*b.log, b.name+" abort "+id)
	return b.abortErr
}

func boards(from, to fakeBoard) (fakeBoard, fakeBoard, *[]string) {
	log := &[]string{}
	from.log, to.log = log, log
	return from, to, log
}

func here(string) func(sessioncmd.MoveExport) (string, error) {
	return func(sessioncmd.MoveExport) (string, error) { return "/there", nil }
}

// The source ends only after the target started, with the digest it
// exported.
func TestMoveEndsTheSourceOnlyAfterTheTargetStarted(t *testing.T) {
	from, to, log := boards(fakeBoard{name: "a"}, fakeBoard{name: "b"})
	result, err := Move(from, to, "s1", here(""))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a export s1", "b import s1 in /there", "a finish s1 d1"}
	if !slices.Equal(*log, want) {
		t.Fatalf("calls = %q; want %q", *log, want)
	}
	if result.Moved.ID != "new1" || !result.Source.Archived {
		t.Fatalf("result = %+v", result)
	}
}

// A target that did not start leaves the source alone.
func TestMoveLeavesTheSourceWhenTheTargetRefuses(t *testing.T) {
	from, to, log := boards(fakeBoard{name: "a"}, fakeBoard{name: "b", importErr: errors.New("too big")})
	if _, err := Move(from, to, "s1", here("")); err == nil || !strings.Contains(err.Error(), "still runs on a") {
		t.Fatalf("Move = %v", err)
	}
	if slices.ContainsFunc(*log, func(call string) bool { return strings.HasPrefix(call, "a finish") }) {
		t.Fatalf("the source was ended after a refused import: %q", *log)
	}
}

// A source that would not end, such as one that wrote more after the
// export, keeps the conversation: the target's copy is taken back.
func TestMoveTakesTheTargetBackWhenTheSourceWillNotEnd(t *testing.T) {
	from, to, log := boards(fakeBoard{name: "a", finishErr: sessioncmd.ErrMoveDiverged}, fakeBoard{name: "b"})
	_, err := Move(from, to, "s1", here(""))
	if !errors.Is(err, sessioncmd.ErrMoveDiverged) {
		t.Fatalf("Move = %v", err)
	}
	if last := (*log)[len(*log)-1]; last != "b abort new1" {
		t.Fatalf("calls = %q; want the target taken back last", *log)
	}
}

func TestMoveSaysWhenBothSidesMayBeRunning(t *testing.T) {
	from, to, _ := boards(fakeBoard{name: "a", finishErr: errors.New("ssh dropped")}, fakeBoard{name: "b", abortErr: errors.New("ssh dropped")})
	if _, err := Move(from, to, "s1", here("")); err == nil || !strings.Contains(err.Error(), "both places") {
		t.Fatalf("Move = %v", err)
	}
}

func TestMoveDoesNotCallAnUnconfirmedImportARefusal(t *testing.T) {
	from, to, _ := boards(fakeBoard{name: "a"}, fakeBoard{name: "b", importErr: remotehost.ErrUnconfirmed})
	if _, err := Move(from, to, "s1", here("")); err == nil || !strings.Contains(err.Error(), "may have started") {
		t.Fatalf("Move = %v", err)
	}
}

func TestWithinMapsBetweenCheckouts(t *testing.T) {
	for _, c := range []struct {
		root, path, onto, want string
		ok                     bool
	}{
		{"/w/repo", "/w/repo/node/db", "/m/repo", "/m/repo/node/db", true},
		{"/w/repo", "/w/repo", "/m/repo", "/m/repo", true},
		{"/w/repo", "/w/other", "/m/repo", "", false},
		{"/w/repo", "/w/repo-two", "/m/repo", "", false},
		{"", "/w/repo", "/m/repo", "", false},
	} {
		got, ok := within(c.root, c.path, c.onto)
		if ok != c.ok || got != filepath.FromSlash(c.want) {
			t.Errorf("within(%q, %q, %q) = %q, %v; want %q, %v", c.root, c.path, c.onto, got, ok, c.want, c.ok)
		}
	}
}

func TestPullDirectoryMapsThroughTheHostsRepo(t *testing.T) {
	repo := t.TempDir()
	export := sessioncmd.MoveExport{Name: "x", Directory: "/home/u/repo", Cwd: "/home/u/repo/missing"}
	if got, err := pullDirectory("", config.Host{Repo: repo}, export); err != nil || got != repo {
		t.Fatalf("a directory missing here = %q, %v; want the repo", got, err)
	}
	if _, err := pullDirectory("", config.Host{}, export); err == nil {
		t.Fatal("a host with no repo guessed a directory")
	}
	if got, _ := pullDirectory("/asked", config.Host{}, export); got != "/asked" {
		t.Fatalf("an asked directory was replaced with %q", got)
	}
}

func TestRunRefusesAMoveBetweenTwoHosts(t *testing.T) {
	cfg := config.Config{Hosts: map[string]config.Host{"worker": {SSH: "worker.example"}}}
	sessions := sessioncmd.NewSessions(t.TempDir(), sessioncmd.CLIVocabulary())
	if _, err := Run(cfg, t.TempDir(), sessions, Request{Session: "moved", Host: "worker"}); err == nil || !strings.Contains(err.Error(), "never between two hosts") {
		t.Fatalf("Run = %v", err)
	}
	if _, err := Run(cfg, t.TempDir(), sessions, Request{Session: "moved", Host: "nowhere"}); err == nil || !strings.Contains(err.Error(), "no host") {
		t.Fatalf("Run = %v", err)
	}
	if _, err := Run(cfg, t.TempDir(), sessions, Request{Session: "moved"}); err == nil || !strings.Contains(err.Error(), "worker") {
		t.Fatalf("Run = %v", err)
	}
}
