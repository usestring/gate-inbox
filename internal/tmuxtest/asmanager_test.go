package tmuxtest

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// managerProbeEnv marks the child of TestATestBinaryRunAsTheManagerRunsNoTests,
// so a binary that does run its tests cannot go on to run this one again.
const managerProbeEnv = "GATE_INBOX_TMUXTEST_MANAGER_PROBE"

// A pane told to run $GATE_INBOX_BIN, or a stop that re-runs the executable,
// runs the test binary with the manager's verb. It used to answer by running
// the package's whole suite until whatever started it was killed, and the
// servers that run had started were left behind with it.
func TestATestBinaryRunAsTheManagerRunsNoTests(t *testing.T) {
	if os.Getenv(managerProbeEnv) != "" {
		t.Fatal("the binary ran its tests when it was run with a verb")
	}
	env := append(withoutThisRunsDirectory(), managerProbeEnv+"=1")
	for _, verb := range [][]string{
		{"rename", "a-name"},
		{"_finish-stop", "--archive", "2026-12-06T00:00:00Z", "%1", "1:sh"},
		{"mcp"},
		{"--version"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		cmd := exec.CommandContext(ctx, os.Args[0], verb...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || len(out) != 0 {
			t.Errorf("%v run as the manager: err %v, output %q; want it to do nothing and succeed", verb, err, out)
		}
	}
}

func TestTheFlagsGoTestGivesAreNotTheManager(t *testing.T) {
	was := os.Args
	t.Cleanup(func() { os.Args = was })
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"x.test"}, false},
		{[]string{"x.test", "-test.paniconexit0", "-test.timeout=10m0s"}, false},
		{[]string{"x.test", "--test.run=^TestA$"}, false},
		{[]string{"x.test", "-test.list=^Test"}, false},
		{[]string{"x.test", "-h"}, false},
		{[]string{"x.test", "rename", "a-name"}, true},
		{[]string{"x.test", "_finish-stop"}, true},
		{[]string{"x.test", "--version"}, true},
	} {
		os.Args = tc.args
		if got := startedAsTheManager(); got != tc.want {
			t.Errorf("startedAsTheManager with %v = %v, want %v", tc.args, got, tc.want)
		}
	}
}
