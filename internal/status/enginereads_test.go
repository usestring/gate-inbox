package status

import (
	"flag"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

var updateEngineReads = flag.Bool("update-engine-reads", false, "rewrite testdata/engine_reads.golden from the current engine")

// engineReadsGolden records what every pane-reading Engine method said about
// every captured pane in the repository. It is a characterization: a change
// meant to make the engine cheaper must leave every line of it alone, and a
// change meant to move a status shows up here as the lines it moved.
// Rewrite it with -update-engine-reads once that diff is the one intended.
const engineReadsGolden = "testdata/engine_reads.golden"

// A paneFixture is one captured pane: where it lives, which harness drew it,
// and the forms the board reads it in. The poller reads a pane stripped of
// escapes; the stepper readers read it raw. A fixture with no escapes has one
// form only.
type paneFixture struct {
	path     string
	tool     string
	variants map[string]string
}

func capturedPanes(t testing.TB) []paneFixture {
	t.Helper()
	var out []paneFixture
	for _, root := range []string{"../dialog/testdata", "testdata", "../ui/testdata"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			// fleet_frames holds many frames of a rendered board, not a pane.
			if ext := filepath.Ext(path); ext != ".ansi" && ext != ".txt" || strings.HasPrefix(d.Name(), "fleet_frames") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			variants := map[string]string{"strip": ansi.Strip(string(raw))}
			if variants["strip"] != string(raw) {
				variants["raw"] = string(raw)
			}
			out = append(out, paneFixture{path: filepath.ToSlash(path), tool: fixtureTool(path), variants: variants})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(out) == 0 {
		t.Fatal("no captured panes found")
	}
	return out
}

// fixtureTool names the harness a fixture was captured from, the way the ui
// package's send-hold golden does: its directory when fixtures are grouped by
// harness, else its file name's prefix.
func fixtureTool(path string) string {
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

func digest(s string) string {
	if s == "" {
		return "-"
	}
	h := fnv.New32a()
	h.Write([]byte(s))
	return fmt.Sprintf("%08x", h.Sum32())
}

// quietReading is a reading at the value most panes give it. Leaving those
// out keeps each line to what is particular about its pane.
var quietReading = map[string]bool{
	"displaced=false": true, "limit=-": true, "capacity=-": true,
	"typing=-": true, "delivery=-": true, "rest=-/false": true,
	"settle=-/false": true, "settleOld=-/false": true, "arrows=false": true,
	"stash=false": true, "stepFirst=false/false": true, "stepLast=false/false": true,
	"limitSignal=-": true, "endedOnError=false": true, "codexFailed=false": true,
	"busy=-/false": true, "turn=-/false": true, "rule=-/false": true, "region=false/-": true,
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// engineReads is every reading the board takes of one pane as one tool: the
// exported methods the poller and the send paths call, and the internal steps
// Match is built from, so a change to one of those steps cannot hide behind a
// verdict that happens to come out the same.
func engineReads(e *Engine, tool, pane string) string {
	tr := e.tools[tool]
	var b strings.Builder
	state, ok := e.Match(tool, pane)
	fmt.Fprintf(&b, "match=%s/%t", state, ok)
	state, ok = e.RuleMatch(tool, pane)
	fmt.Fprintf(&b, " rule=%s/%t", dash(state), ok)
	region, ok := e.ActivityRegion(tool, pane)
	fmt.Fprintf(&b, " region=%t/%s", ok, digest(region))
	fmt.Fprintf(&b, " displaced=%t", e.ViewportDisplaced(tool, pane))
	fmt.Fprintf(&b, " limit=%s", digest(e.LimitBanner(tool, pane)))
	fmt.Fprintf(&b, " capacity=%s", digest(e.CapacityBanner(tool, pane)))
	fmt.Fprintf(&b, " typing=%s", dash(e.TypingHold(tool, pane)))
	fmt.Fprintf(&b, " delivery=%s", dash(e.DeliveryHold(tool, pane)))
	state, ok = e.BackgroundRest(tool, pane)
	fmt.Fprintf(&b, " rest=%s/%t", dash(state), ok)
	state, ok = SettleBackground(e, tool, pane, func() (time.Duration, bool) { return 0, true })
	fmt.Fprintf(&b, " settle=%s/%t", dash(state), ok)
	state, ok = SettleBackground(e, tool, pane, func() (time.Duration, bool) { return BackgroundTailTrust + time.Hour, true })
	fmt.Fprintf(&b, " settleOld=%s/%t", dash(state), ok)
	fmt.Fprintf(&b, " arrows=%t", e.DialogOwnsArrows(tool, pane))
	fmt.Fprintf(&b, " stash=%t", e.StashHeld(tool, pane))
	first, ok := e.DialogStepIsFirst(tool, pane)
	fmt.Fprintf(&b, " stepFirst=%t/%t", first, ok)
	last, ok := e.DialogStepIsLast(tool, pane)
	fmt.Fprintf(&b, " stepLast=%t/%t", last, ok)
	fmt.Fprintf(&b, " scope=%s", digest(tr.matchScope(pane)))
	fmt.Fprintf(&b, " limitSignal=%s", digest(strings.Join(tr.limitSignal(pane), "\n")))
	fmt.Fprintf(&b, " endedOnError=%t", tr.endedOnError(pane))
	fmt.Fprintf(&b, " codexFailed=%t", codexFailed(tr, pane))
	busy, ok := tr.busyText(pane)
	fmt.Fprintf(&b, " busy=%s/%t", digest(busy), ok)
	state, ok = tr.turnState(pane)
	fmt.Fprintf(&b, " turn=%s/%t", dash(state), ok)
	var kept []string
	for _, reading := range strings.Fields(b.String()) {
		if !quietReading[reading] {
			kept = append(kept, reading)
		}
	}
	return strings.Join(kept, " ")
}

// engineReadLines is one line per captured pane and form: the full readings
// as the harness that drew it, and a digest of the readings as every other
// tool, so a reading moving for any tool on any pane changes the file.
func engineReadLines(t testing.TB, e *Engine) []string {
	t.Helper()
	tools := make([]string, 0, len(e.tools))
	for name := range e.tools {
		tools = append(tools, name)
	}
	slices.Sort(tools)
	var lines []string
	for _, fx := range capturedPanes(t) {
		for _, variant := range []string{"raw", "strip"} {
			pane, ok := fx.variants[variant]
			if !ok {
				continue
			}
			var others strings.Builder
			for _, tool := range tools {
				if tool != fx.tool {
					fmt.Fprintf(&others, "%s\t%s\n", tool, engineReads(e, tool, pane))
				}
			}
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s\t%s\tothers=%s",
				fx.path, variant, fx.tool, engineReads(e, fx.tool, pane), digest(others.String())))
		}
	}
	return lines
}

func lineKey(line string) string {
	fields := strings.SplitN(line, "\t", 3)
	return fields[0] + "\t" + fields[1]
}

func TestEveryCapturedPaneReadsAsRecorded(t *testing.T) {
	engine := defaultEngine(t)
	got := engineReadLines(t, engine)
	if *updateEngineReads {
		if err := os.WriteFile(engineReadsGolden, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(engineReadsGolden)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		want[lineKey(line)] = line
	}
	for _, line := range got {
		key := lineKey(line)
		recorded, ok := want[key]
		delete(want, key)
		switch {
		case !ok:
			t.Errorf("not in %s:\n  %s", engineReadsGolden, line)
		case recorded != line:
			t.Errorf("reads differently:\n  was %s\n  now %s", recorded, line)
		}
	}
	for _, line := range want {
		t.Errorf("recorded in %s but no longer captured:\n  %s", engineReadsGolden, line)
	}
}
