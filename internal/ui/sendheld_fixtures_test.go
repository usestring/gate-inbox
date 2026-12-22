package ui

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/dialog"
)

var updateSendHeld = flag.Bool("update-sendheld", false, "rewrite testdata/sendheld.golden from the current readers")

// Every pane captured in this repository, read each way a send's hold reads
// one. testdata/sendheld.golden records what every reading said when it was
// written, so a change to a dialog reader, a legend or a shipped waiting rule
// that moves a real pane shows up as a line of that file changing: the review
// of what the change does to dialogs that exist. Rewrite it with
// -update-sendheld once that diff is the one intended.
func TestEveryCapturedPaneHoldsASendAsRecorded(t *testing.T) {
	p := &poller{engine: liveEngine(t)}
	var got []string
	for _, root := range []string{"../dialog/testdata", "../status/testdata", "testdata"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			// fleet_frames holds many frames of a scripted agent, not a pane.
			if ext := filepath.Ext(path); ext != ".ansi" && ext != ".txt" || strings.HasPrefix(d.Name(), "fleet_frames") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			pane, tool := ansi.Strip(string(raw)), capturedPaneTool(path)
			rule := "-"
			if state, matched := p.engine.RuleMatch(tool, pane); matched {
				rule = state
			}
			_, questions := dialog.ReadQuestions(tool, pane, nil)
			_, screen := dialog.ReadScreenFor(tool, pane)
			got = append(got, fmt.Sprintf("%s\t%s\trule=%s questions=%t screen=%t standing=%t held=%t",
				filepath.ToSlash(path), tool, rule, questions, screen, dialog.Standing(pane), p.sendHeld(tool, pane)))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	golden := filepath.Join("testdata", "sendheld.golden")
	if *updateSendHeld {
		if err := os.WriteFile(golden, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		path, _, _ := strings.Cut(line, "\t")
		want[path] = line
	}
	for _, line := range got {
		path, _, _ := strings.Cut(line, "\t")
		recorded, ok := want[path]
		delete(want, path)
		switch {
		case !ok:
			t.Errorf("not in %s:\n  %s", golden, line)
		case recorded != line:
			t.Errorf("reads differently:\n  was %s\n  now %s", recorded, line)
		}
	}
	for _, line := range want {
		t.Errorf("recorded in %s but no longer captured:\n  %s", golden, line)
	}
}

// capturedPaneTool names the harness a fixture was captured from: its directory
// when the fixtures are grouped by harness, else its file name's prefix.
func capturedPaneTool(path string) string {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case "codex", "opencode", "antigravity":
			return part
		}
	}
	name := filepath.Base(path)
	for _, tool := range []string{"claude", "codex", "opencode", "antigravity", "pi"} {
		if strings.HasPrefix(name, tool+"-") || strings.HasPrefix(name, tool+"_") {
			return tool
		}
	}
	return "claude"
}
