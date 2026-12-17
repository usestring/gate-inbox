package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/usestring/gate-inbox/internal/config"
)

// procRoot is the process table unregisteredProcesses reads.
var procRoot = "/proc"

// unregisteredProcesses finds the gate-inbox processes whose state directory
// is the one holding dbPath, running a binary other than this one's, from
// /proc. Builds from before registration (every one up to schema version 9)
// do not register, and a session's MCP server reopens the database on each
// call rather than holding it, so neither the registry nor open file
// descriptors would find them. A process counts as gate-inbox when its
// executable is named gate-inbox* or the same as this one's.
//
// Relays are left out: they never open the database, and they start each
// worker on whatever binary is installed, so the worker is the one that
// counts. That is every `mcp-relay`, and every `mcp` without the worker
// variable that a gate-inbox process names as its parent; an `mcp` with no
// child may be a server from before relays, so it is kept.
//
// Only a database named state.db has a state directory to match.
func unregisteredProcesses(dbPath string) []LiveProcess {
	if filepath.Base(dbPath) != "state.db" {
		return nil
	}
	stateDir := canonicalDir(filepath.Dir(dbPath))
	selfExe, err := os.Stat(filepath.Join(procRoot, "self", "exe"))
	if err != nil {
		return nil
	}
	selfName := executableName(filepath.Join(procRoot, "self", "exe"))
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	type candidate struct {
		LiveProcess
		sameBuild, worker bool
		verb              string
	}
	var candidates []candidate
	parents := map[int]bool{}
	self := os.Getpid()
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		dir := filepath.Join(procRoot, entry.Name())
		name := executableName(filepath.Join(dir, "exe"))
		if name == "" || (name != selfName && !strings.HasPrefix(name, "gate-inbox")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil {
			continue
		}
		env := parseEnviron(raw)
		if home := configDirOf(env); home == "" || canonicalDir(home) != stateDir {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, "exe"))
		c := candidate{LiveProcess: LiveProcess{PID: pid}, sameBuild: err == nil && os.SameFile(info, selfExe)}
		_, c.worker = env[RelayWorkerEnv]
		cmdline, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		c.Command = strings.Join(args, " ")
		if len(args) > 1 {
			c.verb = args[1]
		}
		if ppid := parentOf(dir); ppid > 0 {
			parents[ppid] = true
		}
		candidates = append(candidates, c)
	}
	var found []LiveProcess
	for _, c := range candidates {
		relay := c.verb == "mcp-relay" || (c.verb == "mcp" && !c.worker && parents[c.PID])
		if !c.sameBuild && !relay {
			found = append(found, c.LiveProcess)
		}
	}
	return found
}

// parentOf reads a process's parent pid from its /proc stat line, whose
// second field, the command name in parentheses, may itself hold spaces and
// parentheses.
func parentOf(dir string) int {
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return 0
	}
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0
	}
	fields := strings.Fields(string(stat[i+1:]))
	if len(fields) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fields[1])
	return ppid
}

// executableName is the file name of the binary a /proc exe link points
// at, without the " (deleted)" the kernel adds once it has been replaced.
func executableName(link string) string {
	target, err := os.Readlink(link)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(target), " (deleted)")
}

func parseEnviron(raw []byte) map[string]string {
	env := map[string]string{}
	for _, pair := range bytes.Split(raw, []byte{0}) {
		if key, value, ok := strings.Cut(string(pair), "="); ok {
			env[key] = value
		}
	}
	return env
}

// configDirOf resolves a process's state directory from its environment the
// way config.Dir does: GATE_INBOX_HOME, else the user config directory's
// gate-inbox.
func configDirOf(env map[string]string) string {
	if dir := strings.TrimSpace(env[config.HomeEnv]); dir != "" {
		return dir
	}
	if dir := env["XDG_CONFIG_HOME"]; filepath.IsAbs(dir) {
		return filepath.Join(dir, config.DirName)
	}
	if home := env["HOME"]; home != "" {
		return filepath.Join(home, ".config", config.DirName)
	}
	return ""
}

func canonicalDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Clean(dir)
}
