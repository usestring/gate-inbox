package compat

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

const configLegend = `# Every setting the board resolves, one per line, marked with where its value came from:
#   file     written in config.toml and used as written
#   file*    written in config.toml, but the board uses a different value (the file's follows)
#   default  not in config.toml; filled from the built-in default
#   ignored  written in config.toml, but no setting reads it
`

// TestEffectiveConfig records the config the board runs on for each shape
// of config.toml it meets: none at all, an empty one, one an older release
// wrote, a minimal hand-written one and a full one.
//
// The board keeps its config in state.db and imports a config.toml it finds
// on its first start, so each golden is also the proof that the import
// changed nothing: it was recorded when the board read the file itself, and
// it must still match. The file/default column is relative to the file the
// operator had before the import; for "absent", the full default file an
// older release wrote on its first run.
func TestEffectiveConfig(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		input string // under testdata/input; "" writes no file at all
		empty bool
	}{
		{name: "absent"},
		{name: "empty", empty: true},
		{name: "old", input: "config-old.toml"},
		{name: "minimal", input: "config-minimal.toml"},
		{name: "full", input: "config-full.toml"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s := newScratch(t)
			written := config.DefaultText()
			switch {
			case scenario.empty:
				written = ""
				s.writeFile(t, "config.toml", written)
			case scenario.input != "":
				raw, err := os.ReadFile(filepath.Join("testdata", "input", scenario.input))
				if err != nil {
					t.Fatal(err)
				}
				written = string(raw)
				s.writeFile(t, "config.toml", written)
			}
			// Before the board's first start imports the file, every
			// process reads it as it is; after, from the store. Both must
			// be the config recorded when the board read the file itself.
			for _, phase := range []string{"before the import", "after the import"} {
				if phase == "after the import" {
					importAsBoardStartWould(t, s.home)
				}
				cfg, err := config.LoadDir(s.home)
				if err != nil {
					t.Fatalf("load %s: %v", phase, err)
				}
				got := s.redact(describeConfig(t, cfg, written))
				golden(t, "config/effective-"+scenario.name+".golden", got)
			}
			if _, err := os.Stat(filepath.Join(s.home, "config.toml")); !os.IsNotExist(err) {
				t.Errorf("config.toml is still there after the import (%v); the import moves it aside", err)
			}
			imported, _ := filepath.Glob(filepath.Join(s.home, "config.toml.imported-*"))
			if scenario.name == "absent" {
				if len(imported) != 0 {
					t.Errorf("a first run with no config.toml left %v", imported)
				}
				// The built-in defaults, which `gate-inbox config export`
				// shows as comments and an older first run wrote to disk.
				golden(t, "config/default-config.toml", config.DefaultText())
				return
			}
			if len(imported) != 1 {
				t.Fatalf("imported files = %v, want config.toml renamed once", imported)
			}
			if kept, err := os.ReadFile(imported[0]); err != nil || string(kept) != written {
				t.Errorf("the renamed file holds %q (%v), want the operator's file unchanged", kept, err)
			}
			if reports, _ := filepath.Glob(filepath.Join(s.home, "config-import-*.txt")); len(reports) != 1 {
				t.Errorf("import reports = %v, want one", reports)
			}
		})
	}
}

// importAsBoardStartWould runs the import a board's start runs.
func importAsBoardStartWould(t *testing.T, home string) {
	t.Helper()
	st, err := store.Open(filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, _, err := st.ImportConfigDir(home, time.Now()); err != nil {
		t.Fatalf("import: %v", err)
	}
}

func describeConfig(t *testing.T, cfg config.Config, written string) string {
	t.Helper()
	effective := map[string]string{}
	flatten("", reflect.ValueOf(cfg), effective)
	var raw map[string]any
	if _, err := toml.Decode(written, &raw); err != nil {
		t.Fatalf("decode the file as written: %v", err)
	}
	inFile := map[string]string{}
	if len(raw) > 0 {
		flatten("", reflect.ValueOf(raw), inFile)
	}

	var b strings.Builder
	b.WriteString(configLegend)
	for _, key := range sortedKeys(effective) {
		value := effective[key]
		fileValue, ok := inFile[key]
		switch {
		case !ok:
			fmt.Fprintf(&b, "default  %s = %s\n", key, value)
		case fileValue == value:
			fmt.Fprintf(&b, "file     %s = %s\n", key, value)
		default:
			fmt.Fprintf(&b, "file*    %s = %s\n         (file: %s)\n", key, value, fileValue)
		}
	}
	for _, key := range sortedKeys(inFile) {
		if _, ok := effective[key]; !ok && !coveredByEffective(key, effective) {
			fmt.Fprintf(&b, "ignored  %s = %s\n", key, inFile[key])
		}
	}
	return b.String()
}

// coveredByEffective reports whether a file key sits inside a table the
// config keeps whole, such as an extension's section, whose leaves the
// effective side flattens under the same path.
func coveredByEffective(key string, effective map[string]string) bool {
	for path := range effective {
		if strings.HasPrefix(path, key+".") || strings.HasPrefix(path, key+"[") {
			return true
		}
	}
	return false
}
