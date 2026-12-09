package config

import (
	"container/list"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sync"

	"github.com/BurntSushi/toml"
)

// Revision names one state of a config directory's overrides: while it
// stays the same, so do they, and a process may keep the config it resolved
// from them.
type Revision struct {
	// Change is the newest change's number, Stamp when it was made: a store
	// rolled back to a snapshot and changed again reaches the same number
	// with other overrides, never the same stamp.
	Change int64
	Stamp  int64
	// File is set while the config is still a file the board has not
	// imported: the config is that file, read exactly as releases before
	// the store read it, so every process reads the same config before the
	// import as after.
	File string
	// Stored is set once the store holds the config. Before that a
	// config.toml may turn up at any moment and become the config, so the
	// revision is read on every load.
	Stored bool
}

// Source is where one config directory's overrides are kept.
type Source interface {
	// Name is what an error in the config names: the store's path.
	Name() string
	// Revision moves whenever an override is set, changed or removed.
	// Reading it is the whole cost of a load whose config is cached.
	Revision() (Revision, error)
	// Overrides are every override, and the revision they were read at.
	Overrides() (Overrides, Revision, error)
	Close() error
}

var (
	sourceMu   sync.Mutex
	openSource func(dir string) (Source, error)
	sources    = sourceCache{max: 8}
)

// UseSource sets how LoadDir reaches a directory's overrides. The store
// package calls it as it loads, so every program that links the store reads
// its config from there. It returns a func restoring the previous opener,
// for tests.
func UseSource(open func(dir string) (Source, error)) (restore func()) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	previous := openSource
	openSource = open
	sources.closeAll()
	return func() {
		sourceMu.Lock()
		defer sourceMu.Unlock()
		openSource = previous
		sources.closeAll()
	}
}

// sourceFor is dir's source, opened once and kept. A process that links no
// store -- this package's own tests -- reads config.toml in dir as its
// overrides instead.
func sourceFor(dir string) (Source, error) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	if src, ok := sources.get(dir); ok {
		return src, nil
	}
	var (
		src Source
		err error
	)
	if openSource != nil {
		src, err = openSource(dir)
	} else {
		src = fileSource{path: filepath.Join(dir, "config.toml")}
	}
	if err != nil {
		return nil, err
	}
	sources.put(dir, src)
	return src, nil
}

// ForgetSource closes dir's source if one is open, for a caller about to
// move or replace the store under it.
func ForgetSource(dir string) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	sources.remove(dir)
}

// sourceCache keeps the most recently used sources open: a board loads one
// directory's config many times a second, and a test process opens a fresh
// directory per test, whose handles would otherwise pile up.
type sourceCache struct {
	max     int
	order   list.List // of *sourceEntry, most recent first
	entries map[string]*list.Element
}

type sourceEntry struct {
	dir string
	src Source
}

func (c *sourceCache) get(dir string) (Source, bool) {
	element, ok := c.entries[dir]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*sourceEntry).src, true
}

func (c *sourceCache) put(dir string, src Source) {
	if c.entries == nil {
		c.entries = map[string]*list.Element{}
	}
	c.entries[dir] = c.order.PushFront(&sourceEntry{dir: dir, src: src})
	for c.order.Len() > c.max {
		c.remove(c.order.Back().Value.(*sourceEntry).dir)
	}
}

func (c *sourceCache) remove(dir string) {
	element, ok := c.entries[dir]
	if !ok {
		return
	}
	c.order.Remove(element)
	delete(c.entries, dir)
	_ = element.Value.(*sourceEntry).src.Close()
}

func (c *sourceCache) closeAll() {
	for dir := range c.entries {
		c.remove(dir)
	}
}

// fileSource reads a config.toml as overrides: every key the file writes is
// one. It is what a process without the store reads, so the config
// package's tests and any program embedding it resolve a file the way the
// board resolves its store, and what the store hands out for a config.toml
// the board has not imported yet.
type fileSource struct{ path string }

// FileSource reads the config file at path as overrides.
func FileSource(path string) Source { return fileSource{path: path} }

func (f fileSource) Name() string { return f.path }

func (f fileSource) Revision() (Revision, error) {
	_, revision, err := f.read()
	return revision, err
}

func (f fileSource) read() ([]byte, Revision, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, Revision{}, nil
	}
	if err != nil {
		return nil, Revision{}, err
	}
	return data, fileRevision(f.path, data), nil
}

func fileRevision(path string, data []byte) Revision {
	sum := fnv.New64a()
	sum.Write(data)
	return Revision{Change: int64(len(data)) + 1, Stamp: int64(sum.Sum64()), File: path}
}

func (f fileSource) Overrides() (Overrides, Revision, error) {
	data, revision, err := f.read()
	if err != nil {
		return nil, Revision{}, err
	}
	var table map[string]any
	if _, err := toml.Decode(string(data), &table); err != nil {
		return nil, Revision{}, fmt.Errorf("parse config %s: %w", f.path, err)
	}
	return Flatten(table), revision, nil
}

func (fileSource) Close() error { return nil }
