package tmux

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/logging"
)

// Exists is asked of sessions that have ended as a matter of course, and
// tmux's "can't find session" is its ordinary no. Logged as a failure it
// was most of the board's warnings, so these pin it as an answer while every
// other way has-session can fail stays a warning.

func warnLines(t *testing.T, path string) int {
	t.Helper()
	return strings.Count(readLog(t, path), `level=WARN msg="tmux command failed"`)
}

// Against the real server, over both ways a read reaches it: the direct
// client and a fork.
func TestAnEndedSessionIsAnAnswerNotAWarning(t *testing.T) {
	for _, transport := range []string{"direct", "fork"} {
		t.Run(transport, func(t *testing.T) {
			if transport == "fork" {
				t.Setenv(directKillSwitch, "0")
			}
			driver := requireTmux(t)
			// A live session keeps the server up, so the question is asked
			// of a server that can answer it.
			live := uniqueID("answerlive")
			if err := driver.Create(live, "/tmp", "", nil, 80, 24); err != nil {
				t.Fatalf("Create: %v", err)
			}
			t.Cleanup(func() { driver.Kill(live) })
			path := logToTemp(t)

			const asks = 200
			for range asks {
				if driver.Exists("answergone") {
					t.Fatal("Exists said yes for a session that was never made")
				}
			}
			if got := warnLines(t, path); got != 0 {
				t.Fatalf("%d asks about an ended session wrote %d warnings, want none", asks, got)
			}
		})
	}
}

// The answer is still on the record for anyone who turns the log up.
func TestAnEndedSessionIsRecordedAtDebugWithTmuxsAnswer(t *testing.T) {
	driver := requireTmux(t)
	live := uniqueID("answerdebug")
	if err := driver.Create(live, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(live) })
	path := logToTempAt(t, logging.LevelDebug)

	if driver.Exists("answergone") {
		t.Fatal("Exists said yes for a session that was never made")
	}
	body := readLog(t, path)
	if !strings.Contains(body, `answer="can't find session: gi_answergone"`) {
		t.Fatalf("the debug record does not carry tmux's answer:\n%s", body)
	}
	if strings.Contains(body, "level=WARN") {
		t.Fatalf("an ended session was still warned about:\n%s", body)
	}
}

// What has-session prints when it could not ask at all: no server on the
// socket, or a socket that refuses. Both read as "not there" to Exists, as
// they did before, and both are still failures in the log.
func TestAServerThatCannotBeAskedStillWarns(t *testing.T) {
	for _, complaint := range []string{
		"no server running on /tmp/tmux-501/scan-timeout-test",
		"error connecting to /tmp/tmux-501/scan-timeout-test (Connection refused)",
		"server exited unexpectedly",
	} {
		t.Run(complaint, func(t *testing.T) {
			driver := fakeTmux(t, fmt.Sprintf("echo %q >&2\nexit 1\n", complaint))
			path := logToTemp(t)

			if driver.Exists("anything") {
				t.Fatal("Exists said yes when has-session failed")
			}
			body := readLog(t, path)
			if !strings.Contains(body, `level=WARN msg="tmux command failed"`) {
				t.Fatalf("has-session failing with %q was not warned about:\n%s", complaint, body)
			}
		})
	}
}

// The span follows the log: the tail sampler keeps every errored span, and
// an answer is not one.
func TestAnEndedSessionIsNotAnErrorSpan(t *testing.T) {
	path, tracer := traceToFile(t)
	driver := fakeTmux(t, "echo \"can't find session: $5\" >&2\nexit 1\n")

	if driver.Exists("answerspan") {
		t.Fatal("Exists said yes for a session tmux could not find")
	}
	tracer.Close()

	span := onlySpan(t, path, "tmux.has-session")
	if code := statusCode(span); code != 1 {
		t.Errorf("status code %v, want 1 (OK): has-session's no is an answer", code)
	}
	if got := attr(span, "outcome"); got != "no-such-session" {
		t.Errorf("outcome attribute = %q, want %q", got, "no-such-session")
	}
}

func TestNoSuchSessionIsHasSessionsNoAndNothingElse(t *testing.T) {
	exit1 := &directExitError{code: 1}
	cases := []struct {
		name string
		full []string
		err  error
		out  string
		want bool
	}{
		{"has-session's no", []string{"-L", "s", "has-session", "-t", "gi_a"}, exit1, "can't find session: gi_a\n", true},
		{"without a socket flag", []string{"has-session", "-t", "gi_a"}, exit1, "can't find session: gi_a", true},
		{"a yes", []string{"-L", "s", "has-session", "-t", "gi_a"}, nil, "", false},
		{"no server", []string{"-L", "s", "has-session", "-t", "gi_a"}, exit1, "no server running on /tmp/s", false},
		{"no output", []string{"-L", "s", "has-session", "-t", "gi_a"}, exit1, "", false},
		{"a timeout", []string{"-L", "s", "has-session", "-t", "gi_a"},
			fmt.Errorf("%w after 2s", ErrTimeout), "", false},
		{"another exit code", []string{"-L", "s", "has-session", "-t", "gi_a"},
			&directExitError{code: 2}, "can't find session: gi_a", false},
		{"another command", []string{"-L", "s", "capture-pane", "-p", "-t", "gi_a"}, exit1, "can't find session: gi_a", false},
		{"a chain", []string{"-L", "s", "has-session", "-t", "gi_a", ";", "kill-session", "-t", "gi_a"},
			exit1, "can't find session: gi_a", false},
		{"not an exit", []string{"-L", "s", "has-session", "-t", "gi_a"},
			errors.New("exec: not started"), "can't find session: gi_a", false},
	}
	for _, c := range cases {
		if got := noSuchSession(c.full, c.err, []byte(c.out)); got != c.want {
			t.Errorf("%s: noSuchSession = %v, want %v", c.name, got, c.want)
		}
	}
}
