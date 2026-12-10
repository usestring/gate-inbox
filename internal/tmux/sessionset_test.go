package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// loggedFakeTmux is fakeTmux that also appends each command line it is run
// with to a log, so a test can count the forks.
func loggedFakeTmux(t *testing.T, body string) (*Driver, func() []string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls")
	driver := fakeTmux(t, `echo "$*" >> `+ShellQuote(log)+"\n"+body)
	return driver, func() []string {
		raw, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
}

// The set says what Exists says about every id the manager makes, for
// sessions that are up, sessions that were never there and sessions that
// have gone, on a real server, with one fork where Exists took one each.
//
// The one place they part is a name that only begins another session's:
// has-session takes a unique prefix as that session, so it calls a session
// that is not there alive. No id the manager makes is a prefix of another,
// and the set reads names exactly.
func TestSessionSetAgreesWithExists(t *testing.T) {
	driver, err := NewWithSocket(tmuxtest.Socket(t, "sessionset"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.CloseCaptureClients)
	up := []string{"aaaa1111", "bbbb2222", "cccc3333"}
	for _, id := range up {
		// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
		if err := driver.Create(id, t.TempDir(), "sleep 600", nil, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, id := range up {
			_ = driver.Kill(id)
		}
	})
	if err := driver.Kill("bbbb2222"); err != nil {
		t.Fatal(err)
	}
	ids := []string{"aaaa1111", "bbbb2222", "cccc3333", "dddd4444"}
	want := make([]bool, len(ids))
	for i, id := range ids {
		want[i] = driver.Exists(id)
	}
	if !want[0] || want[1] || !want[2] || want[3] {
		t.Fatalf("Exists read the fixture as %v", want)
	}
	if !driver.Exists("aaaa") {
		t.Fatal("has-session no longer takes a unique prefix; the note on SessionSet.Exists is out of date")
	}
	// A read goes over the in-process client when one is up and forks when
	// not, so both tallies count: the listing is one call either way.
	set := driver.SessionSet()
	forks, direct := counted(func() {
		for i, id := range ids {
			if got := set.Exists(id); got != want[i] {
				t.Errorf("SessionSet.Exists(%q) = %v, Exists = %v", id, got, want[i])
			}
		}
		if set.Exists("aaaa") {
			t.Error("the set took a prefix of a live session's name as a session")
		}
	})
	var total int64
	for _, n := range forks {
		total += n
	}
	for _, n := range direct {
		total += n
	}
	if total != 1 || forks["list-sessions"]+direct["list-sessions"] != 1 {
		t.Errorf("%d questions ran forks %v and direct %v, want one listing", len(ids)+1, forks, direct)
	}
}

// One listing answers every managed session, and only once something asks.
func TestSessionSetListsOnceAndOnlyWhenAsked(t *testing.T) {
	driver, calls := loggedFakeTmux(t, `case "$*" in
  *list-sessions*) printf 'gi_aaaa1111\ngi_cccc3333\ngi_poll-anchor\nmine\n' ;;
  *) exit 1 ;;
esac
`)
	set := driver.SessionSet()
	if got := calls(); len(got) != 0 {
		t.Fatalf("a set nobody asked ran %v", got)
	}
	for id, want := range map[string]bool{"aaaa1111": true, "cccc3333": true, "bbbb2222": false, "poll-anchor": false} {
		if got := set.Exists(id); got != want {
			t.Errorf("Exists(%q) = %v, want %v", id, got, want)
		}
	}
	if got := calls(); len(got) != 1 || !strings.Contains(got[0], "list-sessions") {
		t.Fatalf("four questions ran %v, want one listing", got)
	}
}

// A server that is down, or up and empty, holds none of the manager's
// sessions: the set says so without asking each one.
func TestSessionSetReadsAnAbsentServerAsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"down":  "echo \"no server running on /tmp/tmux-1000/x\" >&2\nexit 1\n",
		"empty": emptyServer,
	} {
		t.Run(name, func(t *testing.T) {
			driver, calls := loggedFakeTmux(t, body)
			set := driver.SessionSet()
			if set.Exists("aaaa1111") || set.Exists("bbbb2222") {
				t.Fatal("a server with no sessions has one")
			}
			if got := calls(); len(got) != 1 {
				t.Fatalf("ran %v, want one listing", got)
			}
		})
	}
}

// A listing that fails some other way proves nothing, so each session is
// asked on its own, as before.
func TestSessionSetFallsBackToAskingWhenTheListingFails(t *testing.T) {
	driver, calls := loggedFakeTmux(t, `case "$*" in
  *list-sessions*) echo "server exited unexpectedly" >&2; exit 1 ;;
  *has-session*gi_aaaa1111*) exit 0 ;;
  *) exit 1 ;;
esac
`)
	set := driver.SessionSet()
	if !set.Exists("aaaa1111") || set.Exists("bbbb2222") {
		t.Fatal("the fallback did not answer as has-session does")
	}
	got := calls()
	if len(got) != 3 || !strings.Contains(got[0], "list-sessions") ||
		!strings.Contains(got[1], "has-session") || !strings.Contains(got[2], "has-session") {
		t.Fatalf("ran %v, want one listing and then has-session for each", got)
	}
}

// An adopted pane lives on a server of its own, which the listing does not
// cover, so it is asked about directly.
func TestSessionSetAsksAboutAnAdoptedPaneDirectly(t *testing.T) {
	driver, calls := loggedFakeTmux(t, `case "$*" in
  *list-sessions*) printf 'gi_aaaa1111\n' ;;
  *display-message*) echo "%7" ;;
  *) exit 1 ;;
esac
`)
	driver.adopted = map[string]Target{"adopted1": {Socket: "other", Name: "%7"}}
	set := driver.SessionSet()
	if !set.Exists("adopted1") {
		t.Fatal("an adopted pane that answers read as gone")
	}
	got := calls()
	if len(got) != 1 || !strings.Contains(got[0], "display-message") || !strings.Contains(got[0], "-L other") {
		t.Fatalf("ran %v, want one display-message on the pane's own server", got)
	}
}
