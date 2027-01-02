package ui

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func noticeStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

const classifierNoticeWords = "sends session text to"

// finishCheckTurn is a board with one finished Claude session whose
// transcript the finish check can read, a classifier key, and a classifier
// that counts the calls it gets.
func finishCheckTurn(t *testing.T, st *store.Store) (*Model, *int) {
	t.Helper()
	t.Setenv("TYPESAFE_API_KEY", "test-key")
	home := t.TempDir()
	sess := store.Session{ID: "finished", Tool: "claude", Status: status.Finished, AgentSessionID: "conversation"}
	path := filepath.Join(home, "projects", "project", sess.AgentSessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"Fix the build"}}
{"type":"assistant","message":{"role":"assistant","content":"Fixed"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	previous := jevHTTPClient
	t.Cleanup(func() { jevHTTPClient = previous })
	jevHTTPClient = &http.Client{Transport: jevFinishTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m := &Model{cfg: config.Config{Tools: map[string]config.Tool{"claude": {Command: "claude"}}, FinishCheck: noCloseout},
		store: st, sessions: []store.Session{sess}, jevFinishCheck: true,
		conversation: &conversationView{locator: search.NewLocator(home, "")},
		rows:         []treeRow{{sess: sess}}, clock: func() time.Time { return now }}
	return m, &calls
}

// runFinishCheck runs one pass of the finish check and reports whether it
// started a classifier call.
func runFinishCheck(m *Model) bool {
	cmd := m.checkFinishedWithJev()
	if cmd == nil {
		return false
	}
	cmd()
	return true
}

// readNotice stands in for a key press on the board: Update acknowledges the
// classifier notice before the key acts.
func readNotice(m *Model) { m.ackClassifierNotice() }

// A finish check on only because it ships on sends nothing until a key has
// been pressed with its notice on screen, however long nobody is there.
func TestAnUnsetFinishCheckWaitsForItsNoticeToBeRead(t *testing.T) {
	m, calls := finishCheckTurn(t, noticeStore(t))
	if runFinishCheck(m) || *calls != 0 {
		t.Fatalf("the first pass asked the classifier before the notice (calls %d)", *calls)
	}
	if !strings.Contains(m.errBar.text, classifierNoticeWords) || !strings.Contains(strings.ToLower(m.errBar.text), "the finish check") {
		t.Fatalf("status = %q, want the classifier notice", m.errBar.text)
	}
	start := m.now()
	m.clock = func() time.Time { return start.Add(6 * time.Hour) }
	if runFinishCheck(m) || *calls != 0 {
		t.Fatal("the check ran with nobody there to read its notice")
	}
	readNotice(m)
	if !runFinishCheck(m) || *calls != 1 {
		t.Fatalf("the check did not run once its notice was read (calls %d)", *calls)
	}
}

// A toast that covers the notice doesn't count as the notice being read: a
// key pressed over it releases nothing, and the notice comes back once the
// status bar is clear.
func TestACoveredClassifierNoticeIsNotRead(t *testing.T) {
	m, calls := finishCheckTurn(t, noticeStore(t))
	runFinishCheck(m)
	m.reportDone("another toast")
	readNotice(m)
	if runFinishCheck(m) || *calls != 0 {
		t.Fatalf("a key over another toast released the check (calls %d)", *calls)
	}
	if m.errBar.text != "another toast" {
		t.Fatalf("the finish check hid another toast: status %q", m.errBar.text)
	}
	m.errBar.text = ""
	if runFinishCheck(m) || !strings.Contains(m.errBar.text, classifierNoticeWords) {
		t.Fatalf("the notice did not come back over a clear status bar: %q", m.errBar.text)
	}
	readNotice(m)
	if !runFinishCheck(m) || *calls != 1 {
		t.Fatalf("the check did not run once its notice was read (calls %d)", *calls)
	}
}

// If the read can't be saved, the notice stays unread and the text stays put.
func TestAClassifierNoticeThatCannotBeSavedStaysUnread(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	m, calls := finishCheckTurn(t, st)
	runFinishCheck(m)
	st.Close()
	readNotice(m)
	if m.noticeSeen(noticeClassifier) || m.classifierNotice == "" {
		t.Fatal("a notice whose read failed to save counts as read")
	}
	if !strings.Contains(m.errBar.text, "saving a notice as shown") {
		t.Fatalf("status = %q, want the save error", m.errBar.text)
	}
	if runFinishCheck(m) || *calls != 0 {
		t.Fatalf("the check ran after the read failed to save (calls %d)", *calls)
	}
}

// An unread notice comes back after a restart; a read one does not.
func TestAnUnreadClassifierNoticeSurvivesARestart(t *testing.T) {
	st := noticeStore(t)
	m, _ := finishCheckTurn(t, st)
	runFinishCheck(m)
	restarted, _ := finishCheckTurn(t, st)
	if runFinishCheck(restarted) || !strings.Contains(restarted.errBar.text, classifierNoticeWords) {
		t.Fatalf("an unread notice did not come back after a restart: %q", restarted.errBar.text)
	}
	readNotice(restarted)
	st.FlushWrites()
	again, againCalls := finishCheckTurn(t, st)
	if !runFinishCheck(again) || *againCalls != 1 {
		t.Fatalf("a read notice held the check after a restart (calls %d)", *againCalls)
	}
	if strings.Contains(again.errBar.text, classifierNoticeWords) {
		t.Fatal("a read notice was shown again after a restart")
	}
}

// While the check holds its sends, a finished row is not held back from the
// inbox for a verdict that isn't coming.
func TestAHeldFinishCheckDoesNotDelayTheInbox(t *testing.T) {
	m, _ := finishCheckTurn(t, noticeStore(t))
	m.triage = true
	m.cfg.FinishCheck.Closeout = new(true)
	m.refreshFinishCheckWaits()
	sess := m.sessions[0]
	if !m.finishHoldUntil(sess, m.now(), true).IsZero() {
		t.Fatal("a finished row was held for a check waiting on its notice")
	}
	runFinishCheck(m)
	readNotice(m)
	if !m.finishHoldActive() {
		t.Fatal("the hold stayed off after the notice was read")
	}
}

// One the operator turned on needs no notice.
func TestAFinishCheckTurnedOnRunsWithoutANotice(t *testing.T) {
	st := noticeStore(t)
	if err := st.SetSetting(store.FinishCheckSetting, "on"); err != nil {
		t.Fatal(err)
	}
	m, calls := finishCheckTurn(t, st)
	if !runFinishCheck(m) || *calls != 1 {
		t.Fatalf("an explicit on did not ask at once (calls %d)", *calls)
	}
	if strings.Contains(m.errBar.text, classifierNoticeWords) {
		t.Fatalf("status = %q, want no notice", m.errBar.text)
	}
}

// Smart copy on by default shows the notice on the first press and sends
// nothing; the next press, which reads the notice, copies. One turned on copies on the first press.
func TestAnUnsetSmartCopyShowsItsNoticeBeforeItSends(t *testing.T) {
	for _, tt := range []struct {
		name   string
		stored string
		first  int
	}{
		{name: "unset", first: 0},
		{name: "turned on", stored: "on", first: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, sess, calls := copyTurn(t, "Run `make test`.", 0.9)
			m.store = noticeStore(t)
			if tt.stored != "" {
				if err := m.store.SetSetting(jevCopySetting, tt.stored); err != nil {
					t.Fatal(err)
				}
			}
			stubClipboard(t, nil)
			pressCopy(t, m, sess)
			if *calls != tt.first {
				t.Fatalf("first press: %d classifier calls, want %d", *calls, tt.first)
			}
			if noticed := strings.Contains(m.errBar.text, classifierNoticeWords); noticed != (tt.stored == "") {
				t.Fatalf("first press status = %q", m.errBar.text)
			}
			readNotice(m)
			pressCopy(t, m, sess)
			if *calls != 1 {
				t.Fatalf("second press: %d classifier calls, want 1", *calls)
			}
		})
	}
}

// A notice is shown once per board, across restarts, and never for a setting
// the operator set.
func TestADefaultNoticeShowsOnceAndNotForASetSetting(t *testing.T) {
	st := noticeStore(t)
	m := &Model{store: st}
	m.noteDefault(noticeHibernate, m.settingSet(hibernateSensitivitySetting), "hibernated")
	if m.errBar.text != "hibernated" {
		t.Fatalf("status = %q, want the notice", m.errBar.text)
	}
	m.errBar.text = ""
	m.noteDefault(noticeHibernate, false, "hibernated")
	if m.errBar.text != "" {
		t.Fatal("the notice was shown twice")
	}
	restarted := &Model{store: st}
	restarted.noteDefault(noticeHibernate, false, "hibernated")
	if restarted.errBar.text != "" {
		t.Fatal("the notice came back after a restart")
	}
	if err := st.SetSetting(newSessionAgentSetting, "ask"); err != nil {
		t.Fatal(err)
	}
	restarted.noteDefault(noticeAgentAuto, restarted.settingSet(newSessionAgentSetting), "picked")
	if restarted.errBar.text != "" {
		t.Fatal("a notice was shown for a setting the operator set")
	}
}
