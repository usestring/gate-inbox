package tmux

import (
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Every tmux command the manager runs is a forked process, and what the board
// costs is the rate of those rather than the price of any one of them. A
// capture is about three milliseconds, which is affordable at the poll's
// cadence and is not affordable eighty times a second; the difference between
// those two is a cadence decision made in the UI, several packages away from
// the fork it turns into.
//
// Nothing here bounds that rate. This counts it, so a budget test can assert
// the rate a scenario actually produces instead of asserting the guards that
// were supposed to produce it -- every one of those guards was tested on its
// own while the sum of them went unmeasured, which is how a cadence cut from
// 83 captures a second to 25 was found back at 54 on the operator's board.
//
// The counters are global rather than per-Driver because the thing worth
// bounding is what the process does to the machine, and a board that grew a
// second Driver would otherwise report half its own cost.
var (
	execTotal  atomic.Int64
	execByVerb sync.Map // string -> *atomic.Int64

	// The poll client carries most of the board's tmux traffic without a
	// fork, so a fork count alone reads a busy board as a quiet one. These
	// count what rides the control pipes, keyed the same way.
	controlTotal  atomic.Int64
	controlByVerb sync.Map // string -> *atomic.Int64

	// Reads the in-process client carried (directroute.go): neither a fork
	// nor a control-pipe write, and without a count of their own the fork
	// count falling would read as the board doing less.
	directTotal  atomic.Int64
	directByVerb sync.Map // string -> *atomic.Int64
)

// countControl records one command written to a control client.
func countControl(command string) {
	controlTotal.Add(1)
	verb := command
	if i := strings.IndexByte(verb, ' '); i >= 0 {
		verb = verb[:i]
	}
	bump(&controlByVerb, verb)
}

func bump(m *sync.Map, verb string) {
	if counter, ok := m.Load(verb); ok {
		counter.(*atomic.Int64).Add(1)
		return
	}
	counter, _ := m.LoadOrStore(verb, new(atomic.Int64))
	counter.(*atomic.Int64).Add(1)
}

// ControlTotal is every command this manager has written to a control client.
func ControlTotal() int64 { return controlTotal.Load() }

// ControlCounts is the control-pipe command count per subcommand.
func ControlCounts() map[string]int64 { return countsOf(&controlByVerb) }

func countsOf(m *sync.Map) map[string]int64 {
	counts := map[string]int64{}
	m.Range(func(key, value any) bool {
		counts[key.(string)] = value.(*atomic.Int64).Load()
		return true
	})
	return counts
}

// countDirect records one command list the direct client carried, keyed as
// countExec keys a fork.
func countDirect(full []string) {
	directTotal.Add(1)
	bump(&directByVerb, execVerb(full))
}

// DirectTotal is every command list this manager has sent over the direct
// client.
func DirectTotal() int64 { return directTotal.Load() }

// DirectCounts is the direct-client count per subcommand.
func DirectCounts() map[string]int64 { return countsOf(&directByVerb) }

// countExec records one forked tmux invocation, keyed by its subcommand.
//
// It runs on every tmux fork, so it stays two atomic increments and no
// allocation in the steady state: the map is written once per distinct verb
// and read only by whoever asks for the counts.
func countExec(full []string) {
	execTotal.Add(1)
	bump(&execByVerb, execVerb(full))
}

// execVerb is the tmux subcommand in an argument list that begins with the
// server flags the driver always supplies (-L <socket>, and -f for a config
// where one is passed). A list of chained commands is keyed by its first:
// what the count is for is telling capture-pane apart from send-keys, not
// itemising a command list that costs one fork however long it is.
func execVerb(full []string) string {
	for i := 0; i < len(full); i++ {
		arg := full[i]
		if len(arg) > 0 && arg[0] == '-' {
			// -L, -S and -f carry a value; the rest are bare switches. -S is
			// the socket path, and skipping it matters: without that, a call
			// that addresses a server by path is keyed by the path itself
			// rather than by what it asked the server to do.
			if arg == "-L" || arg == "-S" || arg == "-f" {
				i++
			}
			continue
		}
		return arg
	}
	return "(none)"
}

// ExecTotal is every tmux process this manager has forked.
func ExecTotal() int64 { return execTotal.Load() }

// ExecCounts is the fork count per subcommand, for a caller reporting where
// the board's process budget went.
func ExecCounts() map[string]int64 { return countsOf(&execByVerb) }

// ExecVerbs is ExecCounts' keys, busiest first, for a report that shows the
// few verbs that matter rather than every one ever run.
func ExecVerbs() []string {
	counts := ExecCounts()
	verbs := make([]string, 0, len(counts))
	for verb := range counts {
		verbs = append(verbs, verb)
	}
	sort.Slice(verbs, func(i, j int) bool {
		if counts[verbs[i]] != counts[verbs[j]] {
			return counts[verbs[i]] > counts[verbs[j]]
		}
		return verbs[i] < verbs[j]
	})
	return verbs
}

// ResetExecCounts zeroes the fork and direct counters. It is for a budget
// test measuring one scenario, which needs the count of that scenario rather
// than of everything the process has done since it started; the direct count
// goes with the fork count because a read moved from one to the other is the
// same read.
func ResetExecCounts() {
	for _, total := range []*atomic.Int64{&execTotal, &directTotal} {
		total.Store(0)
	}
	for _, m := range []*sync.Map{&execByVerb, &directByVerb} {
		m.Range(func(_, value any) bool {
			value.(*atomic.Int64).Store(0)
			return true
		})
	}
}
