package config

import (
	"fmt"
	"reflect"
	"sync"
	"time"
)

// loaded is the last config each directory resolved to, kept until its
// revision moves. The board answers every extension's per-session lookup
// with a fresh LoadDir, many times a second, and resolving the overrides
// over the defaults costs far more than the lookup it serves. Reading the
// revision is one prepared statement, and even that is read at most once per
// revisionEvery: a poll pass's burst of lookups reads it once. A change made
// in this process clears the cache (Forget), so only another process's
// change waits that long to be seen. The defaults underneath are part of the
// key, since UseDefaults can change them mid-process.
var loaded loadCache

// revisionEvery is how long a store-backed config is handed out before its
// revision is read again.
const revisionEvery = 250 * time.Millisecond

type loadKey struct {
	dir      string
	revision Revision
	defaults uintptr
}

type loadCache struct {
	mu      sync.Mutex
	entries map[string]loadEntry
}

type loadEntry struct {
	key     loadKey
	cfg     Config
	checked time.Time
}

// get hands back a copy, so a caller that edits its Config's maps or slices
// cannot reach the cached one or another caller's.
func (c *loadCache) get(key loadKey) (Config, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key.dir]
	if !ok || entry.key != key {
		return Config{}, false
	}
	entry.checked = time.Now()
	c.entries[key.dir] = entry
	return cloneConfig(entry.cfg), true
}

// fresh is the cached config for dir when its revision was read within
// revisionEvery and the store holds the config. Before the import the
// config is a file, read on every load as it always was.
func (c *loadCache) fresh(dir string, defaults uintptr, now time.Time) (Config, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[dir]
	if !ok || entry.key.defaults != defaults || !entry.key.revision.Stored || now.Sub(entry.checked) >= revisionEvery {
		return Config{}, false
	}
	return cloneConfig(entry.cfg), true
}

// Stamp identifies the config LoadDir would hand out for dir right now —
// its revision and defaults, the load key — without handing out a copy:
// the clone is most of a load's cost, and a caller caching work built
// from the config needs only to know whether it still stands. Within
// revisionEvery of a stored config's last check the cached key answers,
// exactly as fresh would hand that config out; otherwise the source's
// revision is read (one statement, or the file). Empty when neither
// can be read: no stamp, no vouched-for config.
func Stamp(dir string) string {
	if stamp, ok := loaded.stamp(dir, defaultsIdentity(), time.Now()); ok {
		return stamp
	}
	src, err := sourceFor(dir)
	if err != nil {
		return ""
	}
	revision, err := src.Revision()
	if err != nil {
		return ""
	}
	return revisionStamp(loadKey{dir: dir, revision: revision, defaults: defaultsIdentity()})
}

func (c *loadCache) stamp(dir string, defaults uintptr, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[dir]
	if !ok || entry.key.defaults != defaults || !entry.key.revision.Stored || now.Sub(entry.checked) >= revisionEvery {
		return "", false
	}
	return revisionStamp(entry.key), true
}

func revisionStamp(key loadKey) string {
	return fmt.Sprintf("%v|%x", key.revision, key.defaults)
}

func (c *loadCache) put(key loadKey, cfg Config) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]loadEntry{}
	}
	c.entries[key.dir] = loadEntry{key: key, cfg: cloneConfig(cfg), checked: time.Now()}
}

// Forget drops every config this process resolved, so the next load reads
// the revision again. The store calls it whenever this process changes a
// config.
func Forget() {
	loaded.mu.Lock()
	defer loaded.mu.Unlock()
	loaded.entries = nil
}

func defaultsIdentity() uintptr {
	table := currentDefaults()
	if table == nil {
		return 0
	}
	return uintptr(reflect.ValueOf(table).UnsafePointer())
}

func cloneConfig(cfg Config) Config {
	return deepCopy(reflect.ValueOf(cfg)).Interface().(Config)
}

// deepCopy walks by reflection rather than by hand so a field added to Config
// later is copied without anyone remembering to.
func deepCopy(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), deepCopy(iter.Value()))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(deepCopy(v.Index(i)))
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(deepCopy(v.Elem()))
		return out
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(deepCopy(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if out.Field(i).CanSet() {
				out.Field(i).Set(deepCopy(v.Field(i)))
			}
		}
		return out
	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			out.Index(i).Set(deepCopy(v.Index(i)))
		}
		return out
	}
	return v
}
