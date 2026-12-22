// Package testbin builds the executables tests run as subprocesses, at most
// once per test process and at most once per source state across runs.
//
// `go build -o` never caches a linked executable, so a test that builds the
// board relinks it on every run even when the compile cache is warm, and the
// link is the slow, CPU-heavy part. Install keys each build by the build IDs
// of every package the binary links, which `go list -export -deps` reports
// from the compile cache without linking, and keeps the result in a shared
// cache directory.
package testbin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Spec is one `go build`: Target (a package path, pattern or .go file) built
// from Dir with Flags, in Env (nil inherits the test's environment).
type Spec struct {
	Dir    string
	Target string
	Flags  []string
	Env    []string
}

// staleAfter is how long an unused cached binary is kept. Every source change
// leaves one behind, so without pruning the cache grows by a binary per edit.
const staleAfter = 72 * time.Hour

var (
	mu       sync.Mutex
	inProc   = map[string]string{}
	cacheDir string
)

// Install puts the executable spec builds at dst, building it only when no
// build of the same sources and flags is cached. dst is a read-only hard link
// (or, across volumes, a copy), so callers keep naming and placing the binary
// as before but must replace it, not write into it.
func Install(dst string, spec Spec) error {
	mu.Lock()
	defer mu.Unlock()
	memo := strings.Join(append([]string{spec.Dir, spec.Target, strings.Join(spec.Flags, "\x00")}, spec.Env...), "\x01")
	cached, ok := inProc[memo]
	if !ok {
		var err error
		if cached, err = build(spec); err != nil {
			return err
		}
		inProc[memo] = cached
	}
	return place(cached, dst)
}

func build(spec Spec) (string, error) {
	key, err := buildKey(spec)
	if err != nil {
		return "", err
	}
	dir, err := cache()
	if err != nil {
		return "", err
	}
	cached := filepath.Join(dir, key)
	if _, err := os.Stat(cached); err == nil {
		now := time.Now()
		_ = os.Chtimes(cached, now, now)
		return cached, nil
	}
	tmp, err := os.CreateTemp(dir, key+".tmp-*")
	if err != nil {
		return "", err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	args := append(append([]string{"build"}, spec.Flags...), "-o", tmp.Name(), spec.Target)
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = spec.Dir, spec.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %v\n%s", spec.Target, err, out)
	}
	// Every caller's binary is a hard link to this file, so a write through one
	// would change it for every later run; read-only makes that write fail.
	if err := os.Chmod(tmp.Name(), 0o555); err != nil {
		return "", err
	}
	// A concurrent test process building the same key renames an identical
	// binary over this one, which is harmless.
	if err := os.Rename(tmp.Name(), cached); err != nil {
		return "", err
	}
	prune(dir)
	return cached, nil
}

// buildKey hashes the flags and the build ID of every package the binary
// links. A package's build ID ends in the hash of its compiled object, so any
// source change that reaches the binary changes the key, and computing it
// compiles (from cache) but never links.
func buildKey(spec Spec) (string, error) {
	args := append(append([]string{"list", "-export", "-deps", "-f", "{{.ImportPath}} {{.BuildID}}"}, spec.Flags...), spec.Target)
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = spec.Dir, spec.Env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go list %s: %v\n%s", spec.Target, err, stderr.Bytes())
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q\n%s", spec.Flags, out)
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}

// cache is the shared binary cache: the user cache directory, or the temp
// directory where that is not writable (a sandboxed agent session).
func cache() (string, error) {
	if cacheDir != "" {
		return cacheDir, nil
	}
	var candidates []string
	if dir, err := os.UserCacheDir(); err == nil {
		candidates = append(candidates, filepath.Join(dir, "gate-inbox-testbin"))
	}
	candidates = append(candidates, filepath.Join(os.TempDir(), "gate-inbox-testbin"))
	var errs []error
	for _, dir := range candidates {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		probe, err := os.CreateTemp(dir, "probe-*")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		probe.Close()
		os.Remove(probe.Name())
		cacheDir = dir
		return dir, nil
	}
	return "", fmt.Errorf("no writable test binary cache: %v", errs)
}

func prune(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) > staleAfter {
			os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func place(cached, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_ = os.Remove(dst)
	if err := os.Link(cached, dst); err == nil {
		return nil
	}
	src, err := os.Open(cached)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
