package agentsession

import "strings"

// claudeShellMark is in the argv of every shell Claude Code's Bash tool
// starts, sandboxed or not: the command runs after sourcing the snapshot of
// the user's shell. A finished turn has no foreground command left, so one
// still up under a resting agent was started in the background.
const claudeShellMark = "/shell-snapshots/snapshot-"

// ClaudeShellsUnder counts the Claude Bash tool shells anywhere under pid.
// A shell the sandbox wraps carries the mark on both its wrapper and the
// shell inside, so only the outermost of a marked chain counts.
func ClaudeShellsUnder(pid int, procs Procs) int {
	count := 0
	queue := []int{pid}
	seen := map[int]bool{pid: true}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, kid := range procs.Children(next) {
			if seen[kid] {
				continue
			}
			seen[kid] = true
			if strings.Contains(procs.Args(kid), claudeShellMark) {
				count++
				continue
			}
			queue = append(queue, kid)
		}
	}
	return count
}

// ChildrenOf counts the processes whose parent is pid. A terminal's shell
// sitting at its prompt has none; one running a command, a function that
// calls out (a fan-out loop's sleep), or a background job has at least one.
func ChildrenOf(pid int, procs Procs) int {
	return len(procs.Children(pid))
}
