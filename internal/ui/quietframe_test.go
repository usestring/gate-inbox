package ui

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/search"
)

// quietModel is the fleet with a conversation loaded for the selected row
// and the board on screen, which is where the board's background traffic
// lands most of the time.
func quietModel(tb testing.TB, n, width, height int) *Model {
	tb.Helper()
	m := fleetModel(tb, n, width, height)
	m.visible = true
	// fleetModel parks the cursor mid-list, which on a larger fleet can be
	// a group or artifact row; walk on to the next session row.
	sess, ok := m.selected()
	for i := m.cursor + 1; !ok && i < len(m.rows); i++ {
		m.placeCursor(i)
		sess, ok = m.selected()
	}
	if !ok {
		tb.Fatal("the fixture has no selected session")
	}
	m.conversation = &conversationView{}
	m.conversation.key = m.conversationIdentity(sess)
	return m
}

// quietMessages are the background messages that arrive every second or two
// and almost always change nothing drawn.
var quietMessages = []struct {
	name string
	msg  tea.Msg
}{
	{"an arrival tick nothing announced itself to", arrivalTickMsg{}},
	{"a conversation tick over a loaded conversation", conversationTickMsg{}},
	{"a token read of an unchanged transcript", tokenUsageMsg{unchanged: true}},
	{"a hibernate sweep settling", hibernateSettledMsg{swept: true}},
	{"a child sweep that found nothing", childSweptMsg{}},
	{"a visibility answer already on hand", visibleMsg{state: "1,1,1"}},
}

// Each quiet message serves the frame on screen. The reuse flag has to be set, so
// the frame painted in its place is compared with the one it would have
// replaced.
func TestQuietBackgroundMessagesServeTheLastFrame(t *testing.T) {
	for _, tc := range quietMessages {
		t.Run(tc.name, func(t *testing.T) {
			m := quietModel(t, 12, 120, 34)
			before := m.frame()
			_, _ = m.Update(tc.msg)
			if !m.frameReuse {
				t.Fatal("the message painted a frame of its own")
			}
			m.frameReuse = false
			if m.frame() != before {
				t.Fatal("the message changed the screen it flagged as unchanged")
			}
		})
	}
}

// The same messages paint when they carry something the frame shows, or a
// flag the frame reads.
func TestBackgroundMessagesWithNewsPaint(t *testing.T) {
	loading := func(m *Model) { m.conversation.key = "" }
	moved := []struct {
		name  string
		msg   tea.Msg
		setup func(*Model)
	}{
		{"a conversation tick while the row's conversation loads", conversationTickMsg{}, loading},
		{"a token read that found new usage", tokenUsageMsg{key: "k", stamp: "s", usage: search.TokenUsage{}}, nil},
		{"a child sweep that failed", childSweptMsg{err: errors.New("store is busy")}, nil},
		{"a child sweep that filed a row", childSweptMsg{filed: []string{"nobody"}}, nil},
		{"the board going out of sight", visibleMsg{state: "1,1,0"}, nil},
		{"a visibility answer that failed to name the device", visibleMsg{state: "1,1,1", deviceErr: errors.New("no client")}, nil},
	}
	for _, tc := range moved {
		t.Run(tc.name, func(t *testing.T) {
			m := quietModel(t, 12, 120, 34)
			if tc.setup != nil {
				tc.setup(m)
			}
			_ = m.frame()
			_, _ = m.Update(tc.msg)
			if m.frameReuse {
				t.Fatal("the message served the last frame")
			}
		})
	}
}

// BenchmarkQuietBackgroundMessages is one round of the board's quiet
// background traffic, each message followed by the View Bubble Tea asks for
// after it.
func BenchmarkQuietBackgroundMessages(b *testing.B) {
	m := quietModel(b, 50, 200, 50)
	_ = m.View()
	b.ReportAllocs()
	for b.Loop() {
		for _, q := range quietMessages {
			_, _ = m.Update(q.msg)
			_ = m.View()
		}
	}
}
