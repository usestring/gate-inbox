package tmux

import (
	"os"
	"runtime"
	"strings"
	"sync"
)

// Temporary measurement aid, not for merge.
var (
	stackOn  = os.Getenv("GATE_INBOX_EXEC_STACKS") != ""
	stackMu  sync.Mutex
	stackMap = map[string]int64{}
)

func noteStack(verb string) {
	if !stackOn {
		return
	}
	pcs := make([]uintptr, 24)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var parts []string
	for {
		f, more := frames.Next()
		name := f.Function
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if !strings.HasPrefix(name, "tmux.") && !strings.HasPrefix(name, "exec.") {
			parts = append(parts, name)
			if len(parts) == 4 {
				break
			}
		}
		if !more {
			break
		}
	}
	stackMu.Lock()
	stackMap[verb+" <- "+strings.Join(parts, " <- ")]++
	stackMu.Unlock()
}

func ExecStacks() map[string]int64 {
	stackMu.Lock()
	defer stackMu.Unlock()
	out := make(map[string]int64, len(stackMap))
	for k, v := range stackMap {
		out[k] = v
	}
	return out
}
