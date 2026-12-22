package adopt

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// treeDepth bounds the walk below a pane. An agent launched from a shell is one
// or two levels down; anything deeper is the agent's own subprocesses, which
// name themselves after whatever they are running rather than after the agent.
const treeDepth = 3

// ProcTable is one pass's view of who parented whom.
//
// It exists because the obvious way to ask -- gopsutil's Children, once per
// process -- reads /proc/<pid>/stat for every process on the box on every
// call. A scan of thirty panes spent 2.6 of its 2.75 seconds there. One
// snapshot and a map lookup answer the same questions for a fortieth of that.
type ProcTable struct {
	mu       sync.Mutex
	children map[int32][]int32
	// root is the proc mount a lazy table reads children from on first ask,
	// one pid at a time. It is empty for a table built from a whole snapshot,
	// which is what every platform without per-task child lists gets.
	root string
}

// NewProcTable snapshots the process table. Build one per scan and pass it
// around: a pane that forks after this is read as it was, which is what a scan
// wants anyway, since the panes it is comparing against were captured at the
// same moment.
//
// On a Linux kernel with per-task child lists the snapshot is lazy: nothing
// is read here, and kids reads each walked pid's children from
// /proc/<pid>/task/<tid>/children on first ask, memoised for this table's
// life. A walk touches a pane's few descendants, not every process on the
// box, so the table costs the walk it serves instead of a whole-machine
// stat per process. The one looseness is the fork between the table being
// built and a parent's first read: the eager snapshot cannot see it, the
// lazy one can. Both are gone by the time the scan compares panes.
func NewProcTable() *ProcTable {
	if root := childListRoot(); root != "" {
		return &ProcTable{children: map[int32][]int32{}, root: root}
	}
	// A process table this user cannot read at all leaves an empty table
	// rather than no table: a walk then sees the pane's own process and
	// nothing below it, which is a weaker answer but still an answer.
	table := &ProcTable{children: readParents()}
	for _, children := range table.children {
		sort.Slice(children, func(i, j int) bool { return children[i] < children[j] })
	}
	return table
}

// kids is pid's children, ascending: from the snapshot on an eager table,
// read once and memoised on a lazy one. A pid nobody asked about is never
// read on a lazy table, which is the point of it.
func (t *ProcTable) kids(pid int32) []int32 {
	if t.root == "" {
		return t.children[pid]
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if children, ok := t.children[pid]; ok {
		return children
	}
	children := readChildLists(t.root, pid)
	slices.Sort(children)
	t.children[pid] = children
	return children
}

// Cmdlines returns the command lines of pid and its descendants. A process that
// has gone since the snapshot, or that this user cannot read, simply
// contributes nothing.
//
// A nil table reads the process table for itself, so a one-off caller with no
// scan around it still gets a real answer rather than a quietly empty one.
func (t *ProcTable) Cmdlines(pid int32) []string {
	var lines []string
	t.walk(pid, func(p int32) {
		proc, err := process.NewProcess(p)
		if err != nil {
			return
		}
		if line, err := proc.Cmdline(); err == nil && line != "" {
			lines = append(lines, line)
		}
	})
	return lines
}

// PIDs is pid and its descendants, to the same depth Cmdlines walks. An agent
// that records its own pid can be recognised by finding that pid in here,
// which is an identity rather than a resemblance.
//
// There is no one-shot spelling of this on purpose. The convenience wrapper
// that used to exist read the whole process table per call, and the naming
// sweep called it once per pane -- thirty full /proc scans every thirty
// seconds, on the box the agents are running on. Naming the table is what
// makes sharing one across a pass the obvious thing to do.
func (t *ProcTable) PIDs(pid int32) []int {
	var pids []int
	t.walk(pid, func(p int32) { pids = append(pids, int(p)) })
	return pids
}

// ProgramPID is the process in pid's tree, to the depth Cmdlines walks, that
// runs command's program, judged the way Identify judges a pane. Of several,
// it is the one nearest pid: an agent CLI shipped as a script runs its real
// binary, under the same name, as its own child, and everything the agent
// starts is below the outer one. tool is the tool's block name, matched as
// well so an agent launched through a wrapper is found (see programNames).
func (t *ProcTable) ProgramPID(pid int32, command, tool string) (int, bool) {
	programs := programNames(command, tool)
	if len(programs) == 0 || pid <= 0 {
		return 0, false
	}
	if t == nil {
		t = NewProcTable()
	}
	level := []int32{pid}
	for depth := 0; depth <= treeDepth && len(level) > 0; depth++ {
		var next []int32
		for _, p := range level {
			if proc, err := process.NewProcess(p); err == nil {
				if line, err := proc.Cmdline(); err == nil && runsAny([]string{line}, programs) {
					return int(p), true
				}
			}
			next = append(next, t.kids(p)...)
		}
		level = next
	}
	return 0, false
}

// ForegroundCommand resolves the script or tool when tmux reports an
// interpreter or the Gate Inbox launcher. Other commands, and processes
// whose arguments cannot identify a tool, come back as tmux reported them.
func (t *ProcTable) ForegroundCommand(c Candidate) string {
	base := filepath.Base(c.Command)
	if !interpreters[base] && base != "gate-inbox" {
		return c.Command
	}
	_, argv, ok := t.foreground(c)
	if !ok {
		return c.Command
	}
	if base == "gate-inbox" {
		if program := opencodeAttachProgram(argv); program != "" {
			return program
		}
		return c.Command
	}
	return strings.Join(argv, " ")
}

// The private server launcher stays in the foreground as the TUI's parent.
// Read the payload from the argument vector because executable paths can
// contain spaces.
func opencodeAttachProgram(argv []string) string {
	if len(argv) < 3 || argv[1] != "opencode-attach" {
		return ""
	}
	args := argv[2:]
	separator := slices.Index(args, "--")
	if separator < 0 || separator+1 >= len(args) || args[separator+1] == "" {
		return ""
	}
	return filepath.Base(args[separator+1])
}

// ForegroundStart is when the process tmux names as the pane's foreground
// command started, the earliest moment a conversation it owns can date from.
func (t *ProcTable) ForegroundStart(c Candidate) (time.Time, bool) {
	proc, _, ok := t.foreground(c)
	if !ok {
		return time.Time{}, false
	}
	created, err := proc.CreateTime()
	if err != nil || created <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(created), true
}

// foreground is the first process below the pane's own that is in the
// terminal's foreground group and runs the command tmux reported -- the
// process tmux named.
func (t *ProcTable) foreground(c Candidate) (*process.Process, []string, bool) {
	var (
		found *process.Process
		argv  []string
	)
	t.walk(c.PID, func(p int32) {
		if found != nil {
			return
		}
		proc, err := process.NewProcess(p)
		if err != nil {
			return
		}
		if !inForeground(proc) {
			return
		}
		fields, err := proc.CmdlineSlice()
		if err != nil || len(fields) == 0 {
			return
		}
		// tmux names the executable, which argv[0] need not: macOS's /bin/sh
		// runs bash and keeps "/bin/sh" as argv[0] while tmux reports "bash".
		if filepath.Base(fields[0]) == c.Command {
			found, argv = proc, fields
		} else if name, err := proc.Name(); err == nil && name == c.Command {
			found, argv = proc, fields
		}
	})
	return found, argv, found != nil
}

func (t *ProcTable) walk(pid int32, visit func(int32)) {
	if pid <= 0 {
		return
	}
	if t == nil {
		t = NewProcTable()
	}
	var descend func(int32, int)
	descend = func(p int32, depth int) {
		visit(p)
		if depth >= treeDepth {
			return
		}
		for _, child := range t.kids(p) {
			descend(child, depth+1)
		}
	}
	descend(pid, 0)
}

// ancestorDepth bounds the walk up from a command: an agent's Bash tool puts
// a shell or two between it and the agent, and a walk that reached init
// would have long since passed anything worth finding.
const ancestorDepth = 8

// Ancestors is pid's parent, its parent and so on, nearest first, up to
// ancestorDepth of them. It reads only that chain, not the whole table.
func Ancestors(pid int32) []int {
	var pids []int
	for len(pids) < ancestorDepth {
		proc, err := process.NewProcess(pid)
		if err != nil {
			break
		}
		ppid, err := proc.Ppid()
		if err != nil || ppid <= 1 {
			break
		}
		pids = append(pids, int(ppid))
		pid = ppid
	}
	return pids
}
