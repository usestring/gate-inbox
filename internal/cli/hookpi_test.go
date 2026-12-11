package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// The pi extension asks for the board's standing instructions and gets the
// server's whole block, not just its first line, with the launch steering
// after it.
func TestHookPiSteeringAnswersTheWholeBlock(t *testing.T) {
	var out bytes.Buffer
	if err := RunHook(strings.NewReader(`{}`), &out, []string{"pi", "steering"}, "abcd1234", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Steering string `json:"steering"`
	}
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
		t.Fatalf("hook printed %q: %v", out.String(), err)
	}
	if strings.Contains(answer.Steering, "# Session naming") {
		t.Fatalf("default steering includes naming instructions:\n%s", answer.Steering)
	}
	for _, want := range []string{"<gi-…> tags", "# Delegating work"} {
		if !strings.Contains(answer.Steering, want) {
			t.Fatalf("steering lacks %q:\n%s", want, answer.Steering)
		}
	}
	// A board with no finish check reads no report, so pi is not asked for
	// one (mcpreg.PiSteering).
	if strings.Contains(answer.Steering, "report_status") {
		t.Fatalf("steering asks for report_status on a board without the finish check:\n%s", answer.Steering)
	}
}

// With the finish check on, pi is asked for the report the check reads.
func TestHookPiSteeringAsksForTheReportTheFinishCheckReads(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(store.FinishCheckSetting, "on"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	var out bytes.Buffer
	if err := RunHook(strings.NewReader(`{}`), &out, []string{"pi", "steering"}, "abcd1234", dir); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Steering string `json:"steering"`
	}
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
		t.Fatalf("hook printed %q: %v", out.String(), err)
	}
	if !strings.Contains(answer.Steering, "report_status") {
		t.Fatalf("steering lacks report_status with the finish check on:\n%s", answer.Steering)
	}
}

// With agent naming enabled, the hook puts Pi's /name result in the board's
// mailbox and prints nothing.
func TestHookPiSessionInfoChangedRenamesTheRow(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte("[naming]\nask = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := RunHook(strings.NewReader(`{"name":"pi-board-tools"}`), &out, []string{"pi", "session_info_changed"}, "abcd1234", configDir); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("hook printed %q", out.String())
	}
	nameFile := hooks.NewManager(configDir).NameFile("abcd1234")
	got, err := os.ReadFile(nameFile)
	if err != nil || string(got) != "pi-board-tools" {
		t.Fatalf("name file = %q, %v", got, err)
	}
	if err := os.Remove(nameFile); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{`{}`, `{"name":""}`, `not json`} {
		if err := RunHook(strings.NewReader(payload), &out, []string{"pi", "session_info_changed"}, "abcd1234", configDir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(nameFile); !os.IsNotExist(err) {
			t.Fatalf("payload %q renamed the row", payload)
		}
	}
}

// A pi config's own gate-inbox server is logged to the board's log, which
// only the board otherwise opens.
func TestHookPiMCPOverrideLogsToTheBoard(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(logging.FileEnv, "")
	var out bytes.Buffer
	if err := RunHook(strings.NewReader(`{"sources":["/home/u/.pi/agent/mcp.json"]}`), &out, []string{"pi", "mcp_override"}, "abcd1234", configDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(configDir, logging.DirName, logging.FileName))
	if err != nil || !strings.Contains(string(data), "overrides the board's") || !strings.Contains(string(data), "abcd1234") {
		t.Fatalf("board log = %q, %v", data, err)
	}
}
