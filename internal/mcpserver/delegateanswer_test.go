package mcpserver

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/managerbuild"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// installScriptManager puts script at the path launch.Installed reads.
func installScriptManager(t *testing.T, home, script string) {
	t.Helper()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatalf("make bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gate-inbox"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("write fake manager: %v", err)
	}
}

// installAnsweringManager records its caller and argv to argvFile and prints
// one answer as JSON, the way `gate-inbox answer --json` does.
func installAnsweringManager(t *testing.T, home, argvFile string) {
	t.Helper()
	installScriptManager(t, home,
		"{ echo \"$GATE_INBOX_SESSION_ID\"; for a in \"$@\"; do echo \"$a\"; done; } > "+argvFile+"\n"+
			"echo '{\"session_id\":\"child001\",\"name\":\"child\",\"answer\":\"Yes, reset Farnell\",\"selected\":\"Yes, reset Farnell\",\"verified\":true}'\n")
}

func notInProcess(t *testing.T) func() (sessioncmd.AnsweredQuestion, error) {
	return func() (sessioncmd.AnsweredQuestion, error) {
		t.Error("a stale server answered in process instead of on the installed manager")
		return sessioncmd.AnsweredQuestion{SessionID: "inproc"}, nil
	}
}

// The 2026-12-16 case: a parent's server from 2026-12-05 could not read its
// child's Claude Code 2.1.348 Approval question and refused the answer. A
// stale server's answer_session runs on the installed manager, as its caller,
// so the relay guard reads the caller's own transcript.
func TestAnswerSessionToolDelegatesWhenTheServerIsStale(t *testing.T) {
	home := staleHome(t)
	argvFile := filepath.Join(t.TempDir(), "argv")
	installAnsweringManager(t, home, argvFile)
	t.Setenv(config.HomeEnv, home)
	fake := &fakeSessionCommands{}
	client := connectServer(t, newServer(home, "parent01", "test", &fakeTerminalCommands{}, fake))

	text, isError := callText(t, client, "answer_session", map[string]any{
		"session_id": "child001", "relay": true,
		"answers": []map[string]any{{"question": "1", "answer": "Yes, reset Farnell"}},
	})
	if isError {
		t.Fatalf("answer_session failed: %s", text)
	}
	if fake.answeredID != "" {
		t.Error("a stale server answered the dialog in process")
	}
	got := strings.Join(delegateArgv(t, argvFile), " ")
	want := `parent01 answer --json --relay --answers-json [{"question":"1","answer":"Yes, reset Farnell"}] -- child001`
	if got != want {
		t.Errorf("delegate caller and argv =\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(text, "Yes, reset Farnell") {
		t.Errorf("the delegate's answer did not reach the caller: %s", text)
	}
}

func TestAnswerArgsCarryEveryShape(t *testing.T) {
	for name, tc := range map[string]struct {
		args answerSessionArgs
		want string
	}{
		"answer":       {answerSessionArgs{SessionID: "kid1", Answer: "--relay"}, "answer --json -- kid1 --relay"},
		"relay answer": {answerSessionArgs{SessionID: "kid1", Answer: "Yes", Relay: true}, "answer --json --relay -- kid1 Yes"},
		"answers": {answerSessionArgs{SessionID: "kid1", Submit: ptr(false), Answers: []sessioncmd.QuestionAnswer{{Question: "1", Answer: "A"}, {Question: "2", Answer: "B"}}},
			`answer --json --answers-json [{"question":"1","answer":"A"},{"question":"2","answer":"B"}] --submit=false -- kid1`},
		"submit true is the default": {answerSessionArgs{SessionID: "kid1", Submit: ptr(true), Answers: []sessioncmd.QuestionAnswer{{Answer: "A"}}},
			`answer --json --answers-json [{"question":"","answer":"A"}] -- kid1`},
		"ticks": {answerSessionArgs{SessionID: "kid1", Ticks: []string{"a, b", "c"}},
			`answer --json --answers-json [{"question":"","ticks":["a, b","c"]}] -- kid1`},
		"keys": {answerSessionArgs{SessionID: "kid1", Relay: true, Keys: []string{"Down", "Enter"}},
			`answer --json --relay --keys-json ["Down","Enter"] -- kid1`},
	} {
		if joined := strings.Join(answerArgs(tc.args), " "); joined != tc.want {
			t.Errorf("%s: args =\n%s\nwant\n%s", name, joined, tc.want)
		}
	}
}

func TestAnswerSessionRunsInProcessWhenTheServerIsCurrent(t *testing.T) {
	dir := t.TempDir()
	if err := managerbuild.Record(dir); err != nil {
		t.Fatalf("record build: %v", err)
	}
	ran := false
	answered, err := answerSession(dir, "parent01", answerSessionArgs{SessionID: "child001", Answer: "Yes"},
		func() (sessioncmd.AnsweredQuestion, error) {
			ran = true
			return sessioncmd.AnsweredQuestion{SessionID: "child001"}, nil
		})
	if err != nil || !ran || answered.SessionID != "child001" {
		t.Errorf("answerSession = %+v, %v, in process %v; want the in-process answer", answered, err, ran)
	}
}

// The installed manager's engine ruled on the dialog: its words, every line
// of them, are the call's error, and the stale server does not answer again.
func TestAnswerSessionReturnsTheDelegatedRefusalUnchanged(t *testing.T) {
	home := staleHome(t)
	const refusal = "session child001 is on a question headed Approval; ask your user\n{\"questions\":[]}"
	installScriptManager(t, home, "printf 'gate-inbox: %s\\n' '"+refusal+"' >&2\nexit "+
		strconv.Itoa(sessioncmd.AnswerRefusedExitCode)+"\n")
	t.Setenv(config.HomeEnv, home)

	_, err := answerSession(home, "parent01", answerSessionArgs{SessionID: "child001", Answer: "Yes"}, notInProcess(t))
	if err == nil || err.Error() != refusal {
		t.Fatalf("answer error = %q, want the manager's refusal unchanged: %q", err, refusal)
	}
}

// A delegate that exits on anything but a refusal -- here a manager that does
// not know the flag -- never reached the dialog, so it is answered here.
func TestAnswerSessionFallsBackWhenTheDelegateDidNotReachTheDialog(t *testing.T) {
	home := staleHome(t)
	installScriptManager(t, home, "echo 'gate-inbox: flag provided but not defined: -keys-json' >&2\nexit 1\n")
	t.Setenv(config.HomeEnv, home)

	ran := false
	answered, err := answerSession(home, "parent01", answerSessionArgs{SessionID: "child001", Keys: []string{"Enter"}, Relay: true},
		func() (sessioncmd.AnsweredQuestion, error) {
			ran = true
			return sessioncmd.AnsweredQuestion{SessionID: "child001", Changed: true}, nil
		})
	if err != nil || !ran || !answered.Changed {
		t.Errorf("answerSession = %+v, %v, in process %v; want the in-process answer", answered, err, ran)
	}
}

func TestAnswerSessionFallsBackWhenNoManagerIsInstalled(t *testing.T) {
	home := staleHome(t)
	t.Setenv(config.HomeEnv, home)
	t.Setenv("PATH", t.TempDir())

	ran := false
	_, err := answerSession(home, "parent01", answerSessionArgs{SessionID: "child001", Answer: "Yes"},
		func() (sessioncmd.AnsweredQuestion, error) {
			ran = true
			return sessioncmd.AnsweredQuestion{SessionID: "child001"}, nil
		})
	if err != nil || !ran {
		t.Errorf("answerSession error %v, in process %v; want the in-process answer", err, ran)
	}
}

// A manager that exited cleanly answered the dialog; losing its report is not
// a reason to key the dialog a second time.
func TestAnswerSessionDoesNotAnswerTwiceWhenTheReportIsUnreadable(t *testing.T) {
	home := staleHome(t)
	installScriptManager(t, home, "echo 'answered'\n")
	t.Setenv(config.HomeEnv, home)

	_, err := answerSession(home, "parent01", answerSessionArgs{SessionID: "child001", Answer: "Yes"}, notInProcess(t))
	if err == nil || !strings.Contains(err.Error(), "read_session") {
		t.Fatalf("answer error = %v, want one pointing at read_session", err)
	}
}
