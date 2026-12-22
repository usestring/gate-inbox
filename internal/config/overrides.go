package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Overrides are the settings an operator chose, each under its dotted key:
// only those, never a copy of a default. A key names a value a config.toml
// would hold under it -- a string, number, bool, array, or a table kept
// whole, such as one element of an array of tables -- never a table the
// config merges key by key; that is spelled as one key per leaf.
//
// Keeping only what the operator chose is the point. A default the operator
// never touched is read from the build every time, so a new default reaches
// them on upgrade, and a value they did choose is theirs until they change
// it.
type Overrides map[string]any

// Flatten turns a decoded TOML document into overrides: one key per leaf,
// descending into every table. Arrays, and arrays of tables, are leaves:
// they replace whole, as they do when the distribution defaults merge.
func Flatten(table map[string]any) Overrides {
	out := Overrides{}
	flattenInto(out, nil, table)
	return out
}

func flattenInto(out Overrides, prefix []string, table map[string]any) {
	for key, value := range table {
		path := append(slices.Clip(prefix), key)
		if sub, ok := value.(map[string]any); ok {
			flattenInto(out, path, sub)
			continue
		}
		out[JoinKey(path...)] = value
	}
}

// Table is the TOML document the overrides spell: each key's value under
// its path, with tables made along the way.
func (o Overrides) Table() (map[string]any, error) {
	table := map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(o)) {
		parts, err := SplitKey(key)
		if err != nil {
			return nil, err
		}
		if err := setPath(table, parts, o[key]); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
	}
	return table, nil
}

func setPath(table map[string]any, parts []string, value any) error {
	for i, part := range parts[:len(parts)-1] {
		next, exists := table[part]
		if !exists {
			sub := map[string]any{}
			table[part] = sub
			table = sub
			continue
		}
		sub, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("%s is already set to a value, not a table", JoinKey(parts[:i+1]...))
		}
		table = sub
	}
	last := parts[len(parts)-1]
	if existing, ok := table[last].(map[string]any); ok {
		if incoming, ok := value.(map[string]any); ok {
			for key, v := range incoming {
				existing[key] = v
			}
			return nil
		}
		return fmt.Errorf("%s is already a table", JoinKey(parts...))
	}
	table[last] = value
	return nil
}

// lookupPath is the value at parts in table, and whether there is one.
func lookupPath(table map[string]any, parts []string) (any, bool) {
	var current any = table
	for _, part := range parts {
		sub, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = sub[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

// EncodeValue is a value as the store keeps it: JSON, with a float always
// written with a fraction or exponent so it reads back as a float, which
// keeps a setting such as load_per_cpu = 1.0 a TOML float.
func EncodeValue(value any) (string, error) {
	normalized, err := jsonable(value)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(normalized); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// DecodeValue reads a value EncodeValue wrote. A number with a fraction or
// exponent is a float and any other an integer, as they were in the TOML.
func DecodeValue(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data after the value")
	}
	return fromJSON(value)
}

func jsonable(value any) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, errors.New("a setting cannot be null")
	case string, bool:
		return v, nil
	case int64:
		return json.Number(strconv.FormatInt(v, 10)), nil
	case int:
		return json.Number(strconv.Itoa(v)), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("%v cannot be stored", v)
		}
		text := strconv.FormatFloat(v, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return json.Number(text), nil
	case time.Time:
		return v.Format(time.RFC3339Nano), nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			converted, err := jsonable(item)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			out[key] = converted
		}
		return out, nil
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			converted, err := jsonable(item)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			converted, err := jsonable(item)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Slice {
		out := make([]any, rv.Len())
		for i := range rv.Len() {
			converted, err := jsonable(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	}
	return nil, fmt.Errorf("a %T cannot be a setting", value)
}

func fromJSON(value any) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, errors.New("a setting cannot be null")
	case json.Number:
		text := string(v)
		if strings.ContainsAny(text, ".eE") {
			return strconv.ParseFloat(text, 64)
		}
		return strconv.ParseInt(text, 10, 64)
	case map[string]any:
		for key, item := range v {
			converted, err := fromJSON(item)
			if err != nil {
				return nil, err
			}
			v[key] = converted
		}
		return v, nil
	case []any:
		tables := len(v) > 0
		for i, item := range v {
			converted, err := fromJSON(item)
			if err != nil {
				return nil, err
			}
			v[i] = converted
			if _, ok := converted.(map[string]any); !ok {
				tables = false
			}
		}
		if tables {
			// An array whose every element is a table is an array of
			// tables, the shape TOML decodes [[...]] and rules = [{...}]
			// into, so it compares equal to the same array read from a
			// file.
			out := make([]map[string]any, len(v))
			for i, item := range v {
				out[i] = item.(map[string]any)
			}
			return out, nil
		}
		return v, nil
	}
	return value, nil
}

// SameValue reports whether two values are the same setting, comparing them
// as the store keeps them, so an int and the float of the same number differ
// and a []any and a []map[string]any holding the same tables do not.
func SameValue(a, b any) bool {
	left, errA := EncodeValue(a)
	right, errB := EncodeValue(b)
	return errA == nil && errB == nil && left == right
}
