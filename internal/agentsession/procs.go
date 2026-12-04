package agentsession

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/usestring/gate-inbox/internal/sysstat"
)

// Procs answers the process-tree questions a hold check asks: who a pid's
// children are, and what a pid is running. Build one per pass and share it
// across every candidate the pass looks at.
//
// It exists because the board used to answer them with `ps -A` per question.
// The child sweep runs on every poll tick and asked once per finished child
// it held, so a board with two children waiting on background shells forked
// ps twice a second -- each one reading /proc/<pid>/cmdline for all ~1,000
// processes on the host, then parsed in full here, to learn about the dozen
// below one pane.
type Procs interface {
	Children(pid int) []int
	Args(pid int) string
}

// NewProcs is the cheapest view this host offers. On Linux that is /proc read
// for only the pids a question reaches: a pane's tree is a few files, not a
// machine. Elsewhere, or on a kernel built without per-task children files,
// it is one ps of the whole machine, taken the first time a question needs it
// and reused for the rest of the view's life.
func NewProcs() Procs {
	if procChildrenSupported() {
		return &procfsTree{}
	}
	return &lazyTable{read: ProcessTable}
}

// ProcessTable lists every process as "pid ppid args" rows. It is the
// fallback where /proc cannot answer; see NewProcs.
func ProcessTable() ([]byte, error) {
	return exec.Command("ps", "-A", "-o", "pid=,ppid=,args=").Output()
}

// ParseTable reads ps rows in ProcessTable's shape into a view.
func ParseTable(out []byte) Procs {
	table := &psTable{children: map[int][]int{}, args: map[int]string{}}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		child, err1 := strconv.Atoi(fields[0])
		parent, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || child == parent {
			continue
		}
		table.children[parent] = append(table.children[parent], child)
		table.args[child] = strings.Join(fields[2:], " ")
	}
	return table
}

type psTable struct {
	children map[int][]int
	args     map[int]string
}

func (t *psTable) Children(pid int) []int { return t.children[pid] }
func (t *psTable) Args(pid int) string    { return t.args[pid] }

// lazyTable takes its ps only when first asked, so a pass that holds nothing
// forks nothing.
type lazyTable struct {
	read  func() ([]byte, error)
	once  sync.Once
	table Procs
}

func (t *lazyTable) load() Procs {
	t.once.Do(func() {
		out, err := t.read()
		if err != nil {
			// An unreadable table answers "nothing below", as the per-call
			// ps did: a hold check that cannot see does not invent work.
			out = nil
		}
		t.table = ParseTable(out)
	})
	return t.table
}

func (t *lazyTable) Children(pid int) []int { return t.load().Children(pid) }
func (t *lazyTable) Args(pid int) string    { return t.load().Args(pid) }

// procfsTree reads /proc/<pid>/task/<tid>/children and /proc/<pid>/cmdline
// for the pids it is asked about. A process's children are split across its
// threads' files (each lists what that thread forked), so all of them are
// read. Answers are not cached: a view lives one pass, and a pass asks each
// pid once.
type procfsTree struct{}

func (procfsTree) Children(pid int) []int {
	if pid <= 0 {
		return nil
	}
	base := "/proc/" + strconv.Itoa(pid) + "/task/"
	var kids []int
	sysstat.ListProcDir(base, func(tid string) {
		if tid == "." || tid == ".." {
			return
		}
		sysstat.ReadProcFile(base+tid+"/children", func(body []byte) {
			for _, field := range bytes.Fields(body) {
				if kid, err := strconv.Atoi(string(field)); err == nil && kid != pid {
					kids = append(kids, kid)
				}
			}
		})
	})
	return kids
}

func (procfsTree) Args(pid int) string {
	var args string
	sysstat.ReadProcFile("/proc/"+strconv.Itoa(pid)+"/cmdline", func(body []byte) {
		args = strings.TrimSpace(string(bytes.ReplaceAll(body, []byte{0}, []byte{' '})))
	})
	return args
}

// procChildrenSupported says whether this kernel publishes per-task children
// lists (CONFIG_PROC_CHILDREN). Checked once on our own main thread, which
// always exists: absent there, it is absent everywhere.
var procChildrenSupported = sync.OnceValue(func() bool {
	return sysstat.ReadProcFile("/proc/self/task/"+strconv.Itoa(os.Getpid())+"/children", func([]byte) {})
})
