package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// relayChildRest runs the rest part of a transition for tests that don't
// need to derive it from a pane.
func (p *poller) relayChildRest(sess store.Session, newStatus string) error {
	rest := p.childRest(sess, newStatus)
	if rest == nil {
		return nil
	}
	now := time.Now()
	if err := p.store.ApplyDerivedStates(now, []store.DerivedState{{
		ID: sess.ID, Status: newStatus, ChildRest: rest,
	}}); err != nil {
		return err
	}
	return p.store.RelayChildRests(now, p.coalesce)
}

func TestChildRestMessageNamesTheChildAndWhereTheWorkIs(t *testing.T) {
	body := childRestMessage(store.Session{ID: "child001", Name: "sampleapp-reach-census"}, restRelay[status.Finished])
	for _, want := range []string{
		"sampleapp-reach-census",
		"child001",
		"has finished its turn",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("relayed message does not mention %q:\n%s", want, body)
		}
	}
}

// A dead child has no turn that ended and no prompt to send to, so the tail
// that suits a finished one is false for it twice over. Found by driving the
// real board: the message told a parent to send_session a row whose pane had
// exited.
func TestChildRestMessageDoesNotOfferADeadChildAPrompt(t *testing.T) {
	body := childRestMessage(store.Session{ID: "child001", Name: "sampleapp-reach-census"}, restRelay[status.Dead])
	for _, want := range []string{"is gone", "revive_session"} {
		if !strings.Contains(body, want) {
			t.Errorf("relayed message does not mention %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "turn ended") {
		t.Errorf("a killed child is told to have ended a turn:\n%s", body)
	}
	if !strings.Contains(body, "send_session cannot reach it") {
		t.Errorf("the message offers a dead row a prompt it does not have:\n%s", body)
	}
}

// Every ending has to name the child it is about: the shared prefix carries
// its name and id, which is what the parent acts on.
func TestEveryRestEndingNamesTheSession(t *testing.T) {
	for state := range restRelay {
		body := childRestMessage(store.Session{ID: "child001", Name: "census"}, restRelay[state])
		if !strings.Contains(body, "child001") {
			t.Errorf("%s ending does not name the session to act on:\n%s", state, body)
		}
		if strings.Contains(body, "%!") {
			t.Errorf("%s ending has a broken verb:\n%s", state, body)
		}
	}
}

func TestRelayChildRestQueuesForTheParent(t *testing.T) {
	cases := []struct {
		status string
		says   string
	}{
		{status.Finished, "has finished its turn"},
		{status.Background, "has ended its turn with background work still running"},
		{status.Errored, "has stopped with an error"},
		{status.Dead, "is gone"},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			p, st := pollerWithStore(t)
			parent := seedSession(t, st, store.Session{ID: "parent01", Name: "site-graph-endpoint", Status: status.Working})
			child := seedSession(t, st, store.Session{ID: "child001", Name: "sampleapp-reach-census", ParentID: parent.ID, Status: status.Working})

			if err := p.relayChildRest(child, tc.status); err != nil {
				t.Fatalf("relayChildRest: %v", err)
			}
			head, found, err := st.HeadMessage(parent.ID)
			if err != nil {
				t.Fatalf("HeadMessage: %v", err)
			}
			if !found {
				t.Fatal("the parent was told nothing about its child coming to rest")
			}
			if head.SenderID != child.ID {
				t.Errorf("message came from %q, want the child %q", head.SenderID, child.ID)
			}
			if !strings.Contains(head.Body, tc.says) {
				t.Errorf("message does not say how the child came to rest:\n%s", head.Body)
			}
		})
	}
}

// A finished child whose shell starts printing again reads background with
// no turn in between, and that is not news to its parent.
func TestRelayChildRestIgnoresBackgroundFromRest(t *testing.T) {
	for _, from := range []string{status.Finished, status.Idle} {
		t.Run(from, func(t *testing.T) {
			p, st := pollerWithStore(t)
			parent := seedSession(t, st, store.Session{ID: "parent01", Name: "site-graph-endpoint", Status: status.Working})
			child := seedSession(t, st, store.Session{ID: "child001", Name: "sampleapp-reach-census", ParentID: parent.ID, Status: from})

			if err := p.relayChildRest(child, status.Background); err != nil {
				t.Fatalf("relayChildRest: %v", err)
			}
			if _, found, err := st.HeadMessage(parent.ID); err != nil {
				t.Fatalf("HeadMessage: %v", err)
			} else if found {
				t.Fatalf("a child moving from %s to background woke its parent", from)
			}
		})
	}
}

func TestRelayChildRestIgnoresWhatIsNotItsToRelay(t *testing.T) {
	parentID := "parent01"
	cases := []struct {
		name   string
		sess   store.Session
		status string
	}{
		{
			name:   "a session with no parent",
			sess:   store.Session{ID: "orphan01", Name: "unparented", Status: status.Working},
			status: status.Finished,
		},
		{
			name:   "a child that is still working",
			sess:   store.Session{ID: "child002", ParentID: parentID, Status: status.Working},
			status: status.Working,
		},
		{
			// The question relay's, not this one's: a child holding a dialog
			// has not come to rest, and telling the parent twice about one
			// stop is worse than telling it once.
			name:   "a child that has stopped on a question",
			sess:   store.Session{ID: "child003", ParentID: parentID, Status: status.Working},
			status: status.Waiting,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, st := pollerWithStore(t)
			seedSession(t, st, store.Session{ID: parentID, Name: "site-graph-endpoint", Status: status.Working})
			child := seedSession(t, st, tc.sess)
			if err := p.relayChildRest(child, tc.status); err != nil {
				t.Fatalf("relayChildRest: %v", err)
			}
			if _, found, err := st.HeadMessage(parentID); err != nil {
				t.Fatalf("HeadMessage: %v", err)
			} else if found {
				t.Error("something was relayed that should not have been")
			}
		})
	}
}

// A child can outlive its parent's row: the store lets a parent be deleted
// and the child keeps the id. Following that dangling link is a read of a row
// that is not there, and before ignoreDeletedSession knew about one it ended
// the whole poll pass -- the board drew nothing at all.
func TestRelayChildRestSurvivesADeletedParent(t *testing.T) {
	p, st := pollerWithStore(t)
	parent := seedSession(t, st, store.Session{ID: "parent01", Name: "site-graph-endpoint", Status: status.Working})
	child := seedSession(t, st, store.Session{ID: "child001", Name: "sampleapp-reach-census", ParentID: parent.ID, Status: status.Working})
	if err := st.Delete(parent.ID); err != nil {
		t.Fatalf("delete parent: %v", err)
	}

	if err := p.relayChildRest(child, status.Finished); err != nil {
		t.Fatalf("relayChildRest on an orphan: %v", err)
	}
}

// A shell opened under a session with T or create_terminal is a child row
// like any other, and its closing is not news: whoever opened it closed it.
func TestRelayChildRestSkipsASessionsOwnShell(t *testing.T) {
	p, st := pollerWithStore(t)
	p.shellTools = map[string]bool{"terminal": true}
	parent := seedSession(t, st, store.Session{ID: "parent01", Name: "site-graph-endpoint", Status: status.Working})
	shell := seedSession(t, st, store.Session{ID: "shell001", Name: "site-graph-endpoint sh", Tool: "terminal", ParentID: parent.ID, Status: status.Idle})

	if err := p.relayChildRest(shell, status.Dead); err != nil {
		t.Fatalf("relayChildRest: %v", err)
	}
	if _, found, err := st.HeadMessage(parent.ID); err != nil {
		t.Fatalf("HeadMessage: %v", err)
	} else if found {
		t.Error("a closed shell was relayed to the session that opened it")
	}
}

func TestFullParentInboxDefersChildRestsAcrossRestart(t *testing.T) {
	m, dbPath := buildModelWithStorePath(t)
	m.cfg.Tools["finished-fixture"] = config.Tool{
		DefaultStatus: status.Idle,
		Rules:         []config.Rule{{State: status.Finished, Pattern: "turn complete"}},
	}
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.poller.engine = engine
	parent := seedSession(t, m.store, store.Session{
		ID: "parent01", Name: "parent", Tool: "ready-tool", Cwd: t.TempDir(), Status: status.Idle,
	})
	if err := m.tmux.Create(parent.ID, parent.Cwd, m.cfg.Tools[parent.Tool].Command, nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(parent.ID) })
	restingCapture(t, m, parent.ID)
	holdDelivery := func(store.Session, extension.TurnSource, int64) extension.TurnVerdict {
		return extension.TurnVerdict{Hold: true}
	}
	m.poller.gateTurn = holdDelivery
	var filler []int64
	for i := range store.DefaultInboxLimits.QueueCap {
		filler = append(filler, enqueueFrom(t, m.store, store.InboxMessage{
			SessionID: parent.ID,
			SenderID:  fmt.Sprintf("filler%03d", i),
			Body:      fmt.Sprintf("message %d already in the queue", i),
		}))
	}
	children := []string{"child001", "child002"}
	for _, id := range children {
		child := seedSession(t, m.store, store.Session{
			ID: id, Name: id, Tool: "finished-fixture", Cwd: t.TempDir(), ParentID: parent.ID, Status: status.Working,
		})
		if err := m.tmux.Create(id, child.Cwd, "printf 'turn complete\n'; cat", nil, 80, 24); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.tmux.Kill(id) })
		settledPane(t, m, id, "turn complete")
	}
	unrelated := seedSession(t, m.store, store.Session{ID: "other001", Status: status.Working})

	refresh := func() {
		t.Helper()
		if msg, failed := m.poller.refreshOnce().(errMsg); failed {
			t.Fatalf("refresh: %v", msg.err)
		}
	}
	requireStatus := func(id, want string) {
		t.Helper()
		row, err := m.store.Get(id)
		if err != nil || row.Status != want {
			t.Fatalf("%s status = %q, want %q (%v)", id, row.Status, want, err)
		}
	}

	refresh()
	for _, id := range children {
		requireStatus(id, status.Finished)
	}
	requireStatus(unrelated.ID, status.Dead)
	if msgs := queued(t, m.store, parent.ID); len(msgs) != len(filler) {
		t.Fatalf("full inbox has %d messages, want %d", len(msgs), len(filler))
	}

	restart := func() {
		t.Helper()
		if err := m.store.Close(); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		m.store = st
		m.poller = newPoller(st, m.tmux, engine, m.hooks, nil, nil, nil, nil, nil, time.Second)
		m.poller.coalesce = true
		m.poller.gateTurn = holdDelivery
	}
	restart()
	if err := m.store.MarkDelivered(filler[0], time.Now()); err != nil {
		t.Fatal(err)
	}
	refresh()
	msgs := queued(t, m.store, parent.ID)
	if len(msgs) != len(filler) || msgs[len(msgs)-1].SenderID != children[0] {
		t.Fatalf("opening one slot did not make room for exactly one child: %+v", msgs)
	}
	for _, id := range filler[1:] {
		if err := m.store.MarkDelivered(id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	requireNotices := func(delivered bool) {
		t.Helper()
		for _, id := range children {
			msgs, err := m.store.Inbox(parent.ID, store.InboxFilter{SenderID: id, Limit: 10})
			if err != nil || len(msgs) != 1 {
				t.Fatalf("notices for %s = %+v, want one (%v)", id, msgs, err)
			}
			msg := msgs[0]
			if msg.DeliveredAt.IsZero() == delivered || msg.Subject != store.ChildRestSubject(id) ||
				!strings.Contains(msg.Body, "has finished its turn") {
				t.Fatalf("notice for %s = %+v, want the finished notice (delivered: %v)", id, msg, delivered)
			}
		}
	}
	requireNotices(false)
	m.poller.gateTurn = nil
	deliveredAll(t, m, parent)
	requireNotices(true)
	if msgs := queued(t, m.store, parent.ID); len(msgs) != 0 {
		t.Fatalf("drained inbox still has %d messages", len(msgs))
	}
	restart()
	refresh()
	requireNotices(true)
}

// A child that stops, is sent on and stops again leaves its parent the
// current notice rather than a queue of stale ones.
func TestARepeatedChildRestReplacesTheNoticeAlreadyQueued(t *testing.T) {
	p, st := pollerWithStore(t)
	parent := seedSession(t, st, store.Session{ID: "parent01", Name: "site-graph-endpoint", Status: status.Working})
	child := seedSession(t, st, store.Session{ID: "child001", Name: "retry-path-fix", ParentID: parent.ID, Status: status.Working})

	if err := p.relayChildRest(child, status.Finished); err != nil {
		t.Fatalf("relayChildRest: %v", err)
	}
	if err := p.relayChildRest(child, status.Errored); err != nil {
		t.Fatalf("relayChildRest: %v", err)
	}
	queued, err := st.QueuedCount(parent.ID)
	if err != nil {
		t.Fatalf("QueuedCount: %v", err)
	}
	if queued != 1 {
		t.Fatalf("the parent holds %d notices about one child, want the current one", queued)
	}
	head, found, err := st.HeadMessage(parent.ID)
	if err != nil || !found {
		t.Fatalf("HeadMessage: %v, found=%v", err, found)
	}
	if !strings.Contains(head.Body, "stopped with an error") {
		t.Fatalf("the parent reads the stale notice: %q", head.Body)
	}
}

// Live 2026-10-12: the cache warden pinned a child at finished while its
// row read idle, the pin read as an idle->finished transition, and the
// parent was woken for a keep-warm turn -- 32 of 38 keep-warms to children.
func TestRelayChildRestSkipsAPinnedChild(t *testing.T) {
	p, st := pollerWithStore(t)
	parent := seedSession(t, st, store.Session{ID: "parent01", Name: "google-flights-hotels", Status: status.Working})
	child := seedSession(t, st, store.Session{ID: "child001", Name: "flights-signed-rpc-switch", ParentID: parent.ID, Status: status.Idle})
	p.pins = fixedPins{child.ID: status.Finished}

	if err := p.relayChildRest(child, status.Finished); err != nil {
		t.Fatalf("relayChildRest: %v", err)
	}
	if _, found, err := st.HeadMessage(parent.ID); err != nil || found {
		t.Fatalf("parent was woken for a pinned keep-warm turn (found=%v err=%v)", found, err)
	}

	if err := p.relayChildRest(child, status.Dead); err != nil {
		t.Fatalf("relayChildRest: %v", err)
	}
	if _, found, _ := st.HeadMessage(parent.ID); !found {
		t.Fatal("a pinned child that died was not reported")
	}
}

// Live 2026-10-19: a child's sandbox stayed stale, so it ended its turn for
// the board to restart it. Its parent was told it had finished, then read it
// working on the restart's prompt four seconds later.
func TestRelayChildRestSkipsAChildAwaitingAStaleSandboxRestart(t *testing.T) {
	p, st := pollerWithStore(t)
	p.hooks = hooks.NewManager(tmuxtest.ScratchDir(t))
	if err := os.MkdirAll(p.hooks.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	failure := []byte(`{"hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"ls"},` +
		`"error":"Exit code 1\nbwrap: Can't get type of source /r/.git/worktrees/gone/commondir: No such file or directory"}`)
	staleFailures := func(child store.Session, n int) {
		flag := p.hooks.StatusFile(child.ID) + hooks.SandboxStaleSuffix
		for range n {
			sessioncmd.SandboxStaleHook(p.hooks.ConfigDir(), child.ID, flag, failure, time.Now())
		}
	}
	cases := []struct {
		name     string
		failures int
		relayed  bool
	}{
		{"one failure is retried in place", 1, true},
		{"a failure that persisted waits for the restart", 2, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := seedSession(t, st, store.Session{ID: fmt.Sprintf("parent%02d", i), Name: "site-graph-endpoint", Status: status.Working})
			child := seedSession(t, st, store.Session{ID: fmt.Sprintf("child%03d", i), Name: "native-signing-solver", ParentID: parent.ID, SpawnedBy: parent.ID, Status: status.Working})
			staleFailures(child, tc.failures)

			if err := p.relayChildRest(child, status.Finished); err != nil {
				t.Fatalf("relayChildRest: %v", err)
			}
			if _, found, err := st.HeadMessage(parent.ID); err != nil || found != tc.relayed {
				t.Fatalf("finished relayed=%v, want %v (err=%v)", found, tc.relayed, err)
			}
			if err := p.relayChildRest(child, status.Dead); err != nil {
				t.Fatalf("relayChildRest: %v", err)
			}
			if _, found, _ := st.HeadMessage(parent.ID); !found {
				t.Fatal("a child that died was not reported")
			}
		})
	}
}

// A turn's end carries the links the child's last message gave, as the child
// wrote them, so a parent learns a PR exists even when it cannot read the
// child. A death carries none: the last turn is no news about it.
func TestARestNoticeCarriesTheLinksInTheChildsLastTurn(t *testing.T) {
	claudeHome := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	transcript := filepath.Join(claudeHome, "projects", "-work", "conv-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	turn := "Opened [the PR](https://github.com/example/app/pull/12), replacing https://github.com/example/app/pull/11. " +
		"Again: https://github.com/example/app/pull/12. Also https://a.example/1 https://a.example/2 https://a.example/3 https://a.example/4."
	lines := `{"type":"user","message":{"role":"user","content":"open the PR"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + turn + `"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status string
		links  bool
	}{{status.Finished, true}, {status.Background, true}, {status.Dead, false}} {
		t.Run(tc.status, func(t *testing.T) {
			p, st := pollerWithStore(t)
			parent := seedSession(t, st, store.Session{ID: "parent01", Name: "site-graph-endpoint", Status: status.Working})
			child := seedSession(t, st, store.Session{ID: "child001", Name: "sampleapp-reach-census", ParentID: parent.ID,
				Status: status.Working, Tool: "claude", AgentSessionID: "conv-1", Cwd: t.TempDir()})
			rest := p.childRest(child, tc.status)
			if rest == nil {
				t.Fatal("no notice")
			}
			want := " Links in its last message: https://github.com/example/app/pull/12 https://github.com/example/app/pull/11 " +
				"https://a.example/1 https://a.example/2 https://a.example/3"
			if got := strings.HasSuffix(rest.Body, want); got != tc.links {
				t.Fatalf("notice = %q; want links %v", rest.Body, tc.links)
			}
		})
	}
}
