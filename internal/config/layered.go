package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/usestring/gate-inbox/internal/logging"
)

// The config a board runs on is three layers, each read key by key: the
// built-in defaults (the text `gate-inbox config export` shows as comments),
// then the distribution's defaults, then the operator's overrides. Tables
// merge key by key and anything else, arrays included, is replaced whole, so
// an override of tools.claude.models replaces the list and an override of
// tools.claude.compact_window.high leaves the other tiers to the defaults.
// An override wins even when it is empty, which is how an operator turns a
// default off.

// builtinTable is the built-in defaults as a TOML document, read once.
var builtinTable = sync.OnceValues(func() (map[string]any, error) {
	var table map[string]any
	if _, err := toml.Decode(defaultConfig, &table); err != nil {
		return nil, fmt.Errorf("built-in config: %w", err)
	}
	return table, nil
})

// DefaultText is the built-in defaults, comments and all.
func DefaultText() string { return defaultConfig }

// baseTable is what an override is laid over: the distribution defaults
// over the built-in ones.
func baseTable() (map[string]any, error) {
	builtin, err := builtinTable()
	if err != nil {
		return nil, err
	}
	if distribution := currentDefaults(); distribution != nil {
		return underlay(distribution, builtin), nil
	}
	return builtin, nil
}

// BaseValue is the value key takes when no override sets it, and whether
// the defaults set it at all.
func BaseValue(key string) (any, bool, error) {
	parts, err := SplitKey(key)
	if err != nil {
		return nil, false, err
	}
	base, err := baseTable()
	if err != nil {
		return nil, false, err
	}
	value, ok := lookupPath(base, parts)
	return value, ok, nil
}

// ErrUnknownKey is what Check wraps for an override no setting reads.
var ErrUnknownKey = errors.New("no setting reads it")

// Resolve is the config overrides give over the defaults, checked the way a
// config.toml always was. An override no setting reads -- one an older or
// newer build wrote -- is left out with a warning rather than costing the
// operator their board; the keys left out are returned.
func Resolve(overrides Overrides) (Config, []string, error) {
	cfg, unknown, err := resolve(overrides)
	if err != nil || len(unknown) == 0 {
		return cfg, nil, err
	}
	kept := maps.Clone(overrides)
	for _, key := range unknown {
		delete(kept, key)
	}
	logging.Warn("config overrides no setting reads are ignored", "keys", strings.Join(unknown, ", "))
	cfg, _, err = resolve(kept)
	return cfg, unknown, err
}

// Check is Resolve for a change about to be stored: an override no setting
// reads is refused rather than ignored.
func Check(overrides Overrides) (Config, error) {
	cfg, unknown, err := resolve(overrides)
	if err != nil {
		return Config{}, err
	}
	if len(unknown) > 0 {
		return Config{}, fmt.Errorf("%s: %w", strings.Join(unknown, ", "), ErrUnknownKey)
	}
	return cfg, nil
}

func resolve(overrides Overrides) (Config, []string, error) {
	own, err := overrides.Table()
	if err != nil {
		return Config{}, nil, err
	}
	var retired []string
	for _, section := range retiredSections {
		if _, ok := own[section]; ok {
			delete(own, section)
			retired = append(retired, section)
		}
	}
	base, err := baseTable()
	if err != nil {
		return Config{}, nil, err
	}
	merged := underlay(own, base)
	var text bytes.Buffer
	if err := toml.NewEncoder(&text).Encode(merged); err != nil {
		return Config{}, nil, fmt.Errorf("merge config: %w", err)
	}
	var cfg Config
	meta, err := toml.Decode(text.String(), &cfg)
	if err != nil {
		return Config{}, nil, err
	}
	unknown := overridesUnder(overrides, meta.Undecoded())
	for _, section := range retired {
		unknown = append(unknown, overridesUnder(overrides, []toml.Key{{section}})...)
	}
	slices.Sort(unknown)
	unknown = slices.Compact(unknown)
	if err := cfg.backfillToolDefaults(); err != nil {
		return Config{}, nil, err
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return Config{}, unknown, err
	}
	return cfg, unknown, nil
}

// overridesUnder names the overrides at or under each of keys.
func overridesUnder(overrides Overrides, keys []toml.Key) []string {
	var out []string
	for _, key := range keys {
		for name := range overrides {
			parts, err := SplitKey(name)
			if err != nil {
				continue
			}
			if len(parts) >= len(key) && slices.Equal(parts[:len(key)], []string(key)) ||
				len(parts) < len(key) && slices.Equal(parts, []string(key[:len(parts)])) {
				out = append(out, name)
			}
		}
	}
	return out
}

// loadLegacy is how a config.toml was read before the operator's config
// moved into the store: the file over the distribution defaults, with the
// built-in blocks backfilled into the tools it names. The import measures
// itself against it, so an operator's board runs on the same config the day
// after the move as the day before.
func loadLegacy(path string, data []byte) (Config, error) {
	var cfg Config
	if err := decodeInto(path, data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := cfg.backfillToolDefaults(); err != nil {
		return Config{}, err
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// Settings lays cfg out one setting per key, as `gate-inbox config get`
// prints it and the import compares it: a key per scalar, a key per array
// (an array of tables under its own key with an index), and {} for an
// empty table.
func Settings(cfg Config) map[string]string {
	out := map[string]string{}
	settingsOf("", reflect.ValueOf(cfg), out)
	return out
}

func settingKey(prefix, part string) string {
	if prefix == "" {
		return JoinKey(part)
	}
	return prefix + "." + JoinKey(part)
}

func settingsOf(key string, v reflect.Value, out map[string]string) {
	if v.Type() == reflect.TypeFor[Duration]() {
		out[key] = strconv.Quote(time.Duration(v.Field(0).Int()).String())
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			out[key] = "<unset>"
			return
		}
		settingsOf(key, v.Elem(), out)
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
			if name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			settingsOf(settingKey(key, name), v.Field(i), out)
		}
	case reflect.Map:
		if v.Len() == 0 {
			out[key] = "{}"
			return
		}
		for _, k := range v.MapKeys() {
			settingsOf(settingKey(key, k.String()), v.MapIndex(k), out)
		}
	case reflect.Slice, reflect.Array:
		if v.Len() == 0 {
			out[key] = "[]"
			return
		}
		if scalarKind(v.Index(0)) {
			items := make([]string, v.Len())
			for i := range items {
				items[i] = scalarText(v.Index(i))
			}
			out[key] = "[" + strings.Join(items, ", ") + "]"
			return
		}
		for i := range v.Len() {
			settingsOf(fmt.Sprintf("%s[%d]", key, i), v.Index(i), out)
		}
	default:
		out[key] = scalarText(v)
	}
}

func scalarKind(v reflect.Value) bool {
	for v.Kind() == reflect.Interface && !v.IsNil() {
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
		return v.Type() == reflect.TypeFor[Duration]()
	}
	return true
}

func scalarText(v reflect.Value) string {
	for v.Kind() == reflect.Interface && !v.IsNil() {
		v = v.Elem()
	}
	if v.Type() == reflect.TypeFor[Duration]() {
		return strconv.Quote(time.Duration(v.Field(0).Int()).String())
	}
	switch v.Kind() {
	case reflect.String:
		return strconv.Quote(v.String())
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64)
	case reflect.Invalid:
		return "<unset>"
	}
	return fmt.Sprint(v.Interface())
}

// DiffSettings names every setting a and b disagree on, sorted.
func DiffSettings(a, b Config) []string {
	left, right := Settings(a), Settings(b)
	var diff []string
	for key, value := range left {
		if other, ok := right[key]; !ok || other != value {
			diff = append(diff, key)
		}
	}
	for key := range right {
		if _, ok := left[key]; !ok {
			diff = append(diff, key)
		}
	}
	slices.Sort(diff)
	return diff
}
