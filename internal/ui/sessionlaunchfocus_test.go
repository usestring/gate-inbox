package ui

import (
	"github.com/usestring/gate-inbox/internal/providers"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
)

// The operator's ask: "we need to make it so when you open new sesison u are
// focused into that alr". Every test here renders a real frame after a create
// and asks what is on the screen, rather than reading m.mode: the mode is the
// implementation, the frame is the promise.

// focusedFrameMarker is what the footer says only while the keyboard belongs
// to the agent. The list, the form and the hotkey menu all paint a different
// tier, so its presence is the frame's own answer to "am I inside the pane".
const focusedFrameMarker = "Focused"

// frameNow renders the screen the way the runtime does, defeating the reuse
// cache so a test cannot read a frame painted before the create it is about.
func frameNow(t testing.TB, m *Model) string {
	t.Helper()
	m.frameReuse = false
	return ansi.Strip(m.frame())
}

// assertLandedIn is the whole promise in one place: the frame on screen is the
// focused pane view, and the cursor sits on the row that was just made -- so
// leaving focus returns to the new session rather than to wherever the cursor
// happened to be before.
func assertLandedIn(t *testing.T, m *Model, name string) {
	t.Helper()
	frame := frameNow(t, m)
	if !strings.Contains(frame, focusedFrameMarker) {
		t.Errorf("after creating %q the frame is not the focused pane view (err bar: %q); footer was:\n%s",
			name, m.errBar.text, lastLines(frame, 3))
	}
	if m.mode != modeFocus {
		t.Errorf("after creating %q, mode = %v, err = %q", name, m.mode, m.errBar.text)
	}
	if got := focusedName(t, m); got != name {
		t.Errorf("cursor landed on %q, want the session just created (%q)", got, name)
	}
}

func lastLines(frame string, n int) string {
	lines := strings.Split(strings.TrimRight(frame, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// TestTheNewSessionFormLandsInsideTheSessionItMade covers the form path (ctrl+alt+n).
func TestTheNewSessionFormLandsInsideTheSessionItMade(t *testing.T) {
	m := buildModel(t)
	// Driven through submitForm rather than the createSession fixture, which
	// leaves focus on purpose so its own callers get a list.
	m.openForm()
	m.form.name.SetValue("from-the-form")
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = 0
	pickGroup(t, m, "")
	updated, _ := m.submitForm()
	*m = *updated.(*Model)
	if m.errBar.text != "" {
		t.Fatalf("spawn refused: %s", m.errBar.text)
	}
	assertLandedIn(t, m, "from-the-form")
}

// TestTheInstantSpawnLandsInsideTheSessionItMade covers the one-key path (n),
// which already put the cursor on the new row and stopped there.
func TestTheInstantSpawnLandsInsideTheSessionItMade(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("work", dir); err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectGroupRow(t, "work")

	updated, spawn := m.spawnInstant(m.defaultTool())
	*m = *updated.(*Model)
	m.applyCmd(t, spawn)
	if m.errBar.text != "" {
		t.Fatalf("instant spawn refused: %s", m.errBar.text)
	}
	assertLandedIn(t, m, filepath.Base(dir))
}

// TestAFailedLaunchLeavesTheOperatorInTheList is the case focusing must not
// swallow. A launch that cannot be built writes no pane, so focusing anyway
// would strand the operator staring at a box with nothing behind it and no
// word about why -- the error has to reach the screen instead.
func TestAFailedLaunchLeavesTheOperatorInTheList(t *testing.T) {
	m := buildModel(t)
	// A hooks directory it cannot write is what makes buildLaunch fail, which
	// is the last thing to run before the pane would have been created.
	hooksDir := m.hooks.Dir()
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hooksDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hooksDir, 0o755) })

	m.openForm()
	m.form.name.SetValue("doomed")
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = 0
	pickGroup(t, m, "")
	updated, _ := m.submitForm()
	*m = *updated.(*Model)

	if m.mode == modeFocus {
		t.Fatal("a failed launch focused a pane that was never created")
	}
	if m.errBar.text == "" && m.mode != modeLaunchHint {
		t.Fatal("a failed launch reported nothing: the operator is told neither that it failed nor why")
	}
	frame := frameNow(t, m)
	if strings.Contains(frame, focusedFrameMarker) {
		t.Errorf("a failed launch painted the focused pane view:\n%s", lastLines(frame, 3))
	}
	sessions, err := m.store.ListSessions(true)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("a failed launch left %d rows behind", len(sessions))
	}
}

// TestASlowStartingAgentIsStillFocusedAtOnce is the timing question the
// operator's ask leaves open: a pane whose agent has not drawn a byte yet.
//
// slow-take-tool holds its prompt back for half a second, so this create
// finishes while the pane is still blank. Focusing is deliberately not
// deferred until that first paint: until then the list would still own the
// keyboard, and its keys are single letters that archive, delete and quit, so
// a keystroke aimed at the new agent would act on the board instead. The
// assertion is that the blank pane is focused anyway and the frame is whole --
// a live pane still filling, never a bail back to the list.
func TestASlowStartingAgentIsStillFocusedAtOnce(t *testing.T) {
	m := buildModel(t)
	m.openForm()
	m.form.name.SetValue("slow-boot")
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = toolIndexOf(t, m, "slow-take-tool")
	pickGroup(t, m, "")
	updated, cmd := m.submitForm()
	*m = *updated.(*Model)
	if m.errBar.text != "" {
		t.Fatalf("spawn refused: %s", m.errBar.text)
	}

	// Asserted before anything is allowed to poll or capture, which is the
	// only window in which the pane is provably still blank.
	assertLandedIn(t, m, "slow-boot")

	// And it survives the pane actually arriving: the capture that lands a
	// moment later must not knock the operator back out to the list.
	m.applyCmd(t, cmd)
	assertLandedIn(t, m, "slow-boot")
}

func toolIndexOf(t *testing.T, m *Model, name string) int {
	t.Helper()
	for i, tool := range m.form.toolNames {
		if tool == name {
			return i
		}
	}
	t.Fatalf("tool %q not in the form's list %v", name, m.form.toolNames)
	return 0
}

// TestCreatingFromTheAttentionFilterStillLandsInside is the case the rebuild in
// landInNewSession exists for.
//
// A new session is "starting", which the attention filter excludes -- so the
// tree built during the launch does not carry the new row, and every create
// path widens the filter afterwards to put it back. The cursor can only find
// the row on a tree rebuilt against the widened filter, so a create made while
// the board was filtered would otherwise focus whatever the cursor was already
// on, or nothing at all.
func TestCreatingFromTheAttentionFilterStillLandsInside(t *testing.T) {
	m := buildModel(t)
	m.statusFilter = statusFilterAttention
	m.rebuildRows()

	m.openForm()
	m.form.name.SetValue("born-filtered")
	m.form.dir.SetValue(t.TempDir())
	m.form.toolIndex = 0
	pickGroup(t, m, "")
	updated, _ := m.submitForm()
	*m = *updated.(*Model)
	if m.errBar.text != "" {
		t.Fatalf("spawn refused: %s", m.errBar.text)
	}
	assertLandedIn(t, m, "born-filtered")
}

// A launch whose default provider does not list its model is refused on
// the card, which stays up naming the model, so nothing starts on the own
// login behind the operator's back; choosing provider none launches it there
// on purpose.
func TestTheFormRefusesAModelItsDefaultProviderDoesNotServe(t *testing.T) {
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"my-proxy": {Wire: "anthropic", BaseURL: "https://models.example.com", Models: []string{"claude-opus-5-5"}},
	}
	m.cfg.Tools["opencode"] = config.Tool{Command: "cat", DefaultStatus: status.Idle, Provider: "my-proxy"}
	m.openForm()
	m.selectTool("opencode")
	m.form.name.SetValue("unserved")
	m.form.model.SetValue("my-own-model")
	m.form.dir.SetValue(t.TempDir())
	pickGroup(t, m, "")
	updated, _ := m.submitForm()
	*m = *updated.(*Model)
	if m.mode != modeForm || !strings.Contains(m.errBar.text, "does not serve model my-own-model") {
		t.Fatalf("an unserved model was not refused on the card: mode %v, bar %q", m.mode, m.errBar.text)
	}
	// The card shows all of it, wrapped: the model and the way out at its end.
	if frame := frameNow(t, m); !strings.Contains(frame, "my-own-model") || !strings.Contains(frame, `"none"`) || !strings.Contains(frame, "own login") {
		t.Fatalf("the card cut the refusal short:\n%s", frame)
	}
	for _, sess := range m.sessions {
		if sess.Name == "unserved" {
			t.Fatalf("the refused launch started %s on provider %q", sess.ID, sess.Provider)
		}
	}
	m.form.provider = providers.None
	updated, _ = m.submitForm()
	*m = *updated.(*Model)
	assertLandedIn(t, m, "unserved")
}

// A status line wider than the card wraps on its words, every line within
// the width and none of the text lost: the plain text is wrapped before it
// is styled, so no break falls inside a style's escape sequence.
func TestTheCardsStatusLineWrapsItsPlainText(t *testing.T) {
	m := buildModel(t)
	m.errBar.text = `default provider my-proxy does not serve model gpt-5.5: pick one of its models ["claude-opus-5-5"], or provider "none" to run on the CLI's own login`
	lines := m.statusLines("▲", "●", 30)
	if len(lines) < 3 {
		t.Fatalf("a long status line was not wrapped: %q", lines)
	}
	var words []string
	for _, line := range lines {
		plain := ansi.Strip(line)
		if w := ansi.StringWidth(plain); w > 30 {
			t.Errorf("line %q is %d wide, over 30", plain, w)
		}
		words = append(words, strings.Fields(plain)...)
	}
	if got, want := strings.Join(words, " "), "▲ "+m.errBar.text; got != want {
		t.Fatalf("wrapped text = %q, want %q", got, want)
	}
}
