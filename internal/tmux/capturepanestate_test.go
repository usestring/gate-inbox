package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// paneStateProbe is a format of the shape the focused view asks for: the
// caret, a mouse flag, the history depth and the activity stamp.
const paneStateProbe = "#{cursor_x},#{cursor_y},#{mouse_any_flag},#{history_size},#{window_activity}"

// CapturePaneState answers what CapturePane and PaneState answer apart, byte
// for byte, whichever way the list travels, and over the direct client it is
// one command list with nothing down a control client.
func TestCapturePaneStateIsCaptureAndStateInOneList(t *testing.T) {
	d, _, _ := captureServer(t, "dcapstate", 1)
	t.Cleanup(d.CloseCaptureClients)
	id := "dcapstate00"

	wantPane, err := d.CapturePane(id)
	if err != nil {
		t.Fatal(err)
	}
	wantState, err := d.PaneState(id, paneStateProbe)
	if err != nil {
		t.Fatal(err)
	}

	for _, direct := range []string{"0", "1"} {
		t.Setenv(directKillSwitch, direct)
		ResetExecCounts()
		control := ControlTotal()
		pane, state, err := d.CapturePaneState(id, paneStateProbe)
		if err != nil {
			t.Fatalf("%s=%s: %v", directKillSwitch, direct, err)
		}
		if pane != wantPane {
			t.Errorf("%s=%s: pane differs from CapturePane:\n got %q\nwant %q", directKillSwitch, direct, pane, wantPane)
		}
		if state != strings.TrimSpace(wantState) {
			t.Errorf("%s=%s: state %q, PaneState said %q", directKillSwitch, direct, state, wantState)
		}
		if n := ControlTotal() - control; n != 0 {
			t.Errorf("%s=%s: %d commands went down a control client", directKillSwitch, direct, n)
		}
		forks, lists := ExecCounts(), DirectCounts()
		want := map[string]int64{"capture-pane": 1}
		if direct == "0" {
			if !sameCounts(forks, want) || !sameCounts(lists, nil) {
				t.Errorf("with the direct client off: forks %v, direct %v; want one forked list", forks, lists)
			}
			continue
		}
		if !sameCounts(forks, nil) || !sameCounts(lists, want) {
			t.Errorf("forks %v, direct %v; want one direct command list", forks, lists)
		}
	}
}

// sameCounts compares per-verb counts, where a reset leaves verbs it has seen
// at zero rather than gone.
func sameCounts(got, want map[string]int64) bool {
	for verb, n := range got {
		if n != want[verb] {
			return false
		}
	}
	for verb, n := range want {
		if got[verb] != n {
			return false
		}
	}
	return true
}

// A pane that is gone is an error, as it is to CapturePane, and never a
// capture of nothing with a state beside it.
func TestCapturePaneStateOfAGonePaneIsAnError(t *testing.T) {
	d, _, _ := captureServer(t, "dcapgone", 2)
	t.Cleanup(d.CloseCaptureClients)
	id := "dcapgone00"
	if err := d.Kill(id); err != nil {
		t.Fatal(err)
	}
	pane, state, err := d.CapturePaneState(id, paneStateProbe)
	if err == nil {
		t.Fatalf("no error for a killed session: pane %q state %q", pane, state)
	}
	if pane != "" || state != "" {
		t.Errorf("a failed list still answered pane %q state %q", pane, state)
	}
}

func TestSplitPaneState(t *testing.T) {
	for _, tc := range []struct{ out, pane, state string }{
		{"a\nb\n3,4,0\n", "a\nb\n", "3,4,0"},
		// Blank rows at the bottom of a screen are the capture's own.
		{"a\n\n\n3,4,0\n", "a\n\n\n", "3,4,0"},
		{"\x1b[1mbold\x1b[0m\n1,0\n", "\x1b[1mbold\x1b[0m\n", "1,0"},
		{"3,4,0\n", "", "3,4,0"},
		{"3,4,0", "", "3,4,0"},
	} {
		pane, state := splitPaneState(tc.out)
		if pane != tc.pane || state != tc.state {
			t.Errorf("splitPaneState(%q) = %q, %q; want %q, %q", tc.out, pane, state, tc.pane, tc.state)
		}
	}
}

// BenchmarkFocusFrame is one frame of the focused view: its text and the
// facts that go with it. apart is how it was read, a capture over the direct
// client and then the facts down the pooled control client; chained is the
// same frame as one command list.
func BenchmarkFocusFrame(b *testing.B) {
	d, id := benchFocusPane(b)
	b.Run("apart", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := d.CapturePane(id); err != nil {
				b.Fatal(err)
			}
			if _, err := d.PaneState(id, paneStateProbe); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("chained", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, err := d.CapturePaneState(id, paneStateProbe); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// benchFocusPane starts a 200x50 pane on the test server with a full screen
// of captureScript's text, sitting still.
func benchFocusPane(b *testing.B) (*Driver, string) {
	b.Helper()
	d, err := NewWithSocket(testSocket)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(d.CloseCaptureClients)
	id := "benchfocus" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	script := filepath.Join(b.TempDir(), "fill.sh")
	if err := os.WriteFile(script, []byte(captureScript), 0o600); err != nil {
		b.Fatal(err)
	}
	if err := d.Create(id, b.TempDir(), "sh "+script, nil, 200, 50); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Kill(id) })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if pane, _ := d.CapturePane(id); strings.Contains(pane, "here\n") {
			break
		}
		if time.Now().After(deadline) {
			b.Fatal("the pane never drew the script's text")
		}
	}
	return d, id
}
