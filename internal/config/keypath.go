package config

import (
	"fmt"
	"strconv"
	"strings"
)

// A key is a setting's dotted TOML path, such as tools.claude.compact_window
// or extensions."my.ext".enabled: the same name the setting has in a
// config.toml, so the name an operator reads in the docs is the one they
// pass to `gate-inbox config set`. A part that is not a bare TOML key is
// written quoted.

// SplitKey reads a dotted key into its parts, following TOML's rules for
// bare and quoted keys.
func SplitKey(key string) ([]string, error) {
	var parts []string
	rest := strings.TrimSpace(key)
	if rest == "" {
		return nil, fmt.Errorf("empty key")
	}
	for {
		rest = strings.TrimLeft(rest, " \t")
		var part string
		switch {
		case strings.HasPrefix(rest, `"`):
			end := closingQuote(rest)
			if end < 0 {
				return nil, fmt.Errorf("key %q: unterminated quoted part", key)
			}
			unquoted, err := strconv.Unquote(rest[:end+1])
			if err != nil {
				return nil, fmt.Errorf("key %q: %w", key, err)
			}
			part, rest = unquoted, rest[end+1:]
		case strings.HasPrefix(rest, `'`):
			end := strings.IndexByte(rest[1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("key %q: unterminated quoted part", key)
			}
			part, rest = rest[1:end+1], rest[end+2:]
		default:
			end := strings.IndexFunc(rest, func(r rune) bool { return !bareKeyRune(r) })
			if end < 0 {
				end = len(rest)
			}
			if end == 0 {
				return nil, fmt.Errorf("key %q: %q cannot start a key part", key, firstRune(rest))
			}
			part, rest = rest[:end], rest[end:]
		}
		parts = append(parts, part)
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			return parts, nil
		}
		if rest[0] != '.' {
			return nil, fmt.Errorf("key %q: want a dot between parts, found %q", key, firstRune(rest))
		}
		rest = rest[1:]
	}
}

// JoinKey writes parts as one dotted key, quoting any part that is not a
// bare TOML key.
func JoinKey(parts ...string) string {
	var b strings.Builder
	for i, part := range parts {
		if i > 0 {
			b.WriteByte('.')
		}
		if part != "" && strings.IndexFunc(part, func(r rune) bool { return !bareKeyRune(r) }) < 0 {
			b.WriteString(part)
			continue
		}
		b.WriteString(quoteKeyPart(part))
	}
	return b.String()
}

// quoteKeyPart writes part as a TOML basic string, which has no \x or octal
// escapes, so anything that is not printable goes in as \uXXXX.
func quoteKeyPart(part string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range part {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// CanonicalKey is key as JoinKey would write it, so `tools."claude".models`
// and tools.claude.models name one override.
func CanonicalKey(key string) (string, error) {
	parts, err := SplitKey(key)
	if err != nil {
		return "", err
	}
	return JoinKey(parts...), nil
}

func bareKeyRune(r rune) bool {
	return r == '_' || r == '-' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9')
}

func closingQuote(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}
