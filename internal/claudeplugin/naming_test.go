package claudeplugin

import (
	"io/fs"
	"strings"
	"testing"
)

// The plugin ships the same commands, skills and hooks whatever [naming] ask
// says, so none of them may ask a session to name itself. With ask on, the
// launch and the server carry that request; with it off, nothing does.
func TestThePluginNeverAsksASessionForAName(t *testing.T) {
	checked := 0
	err := fs.WalkDir(shipped, "plugindir", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.Contains(path, ".test.") {
			return err
		}
		raw, err := shipped.ReadFile(path)
		if err != nil {
			return err
		}
		checked++
		text := strings.ToLower(string(raw))
		asks := []string{"name yourself", "name this session", "name it once", "__rename", `" rename`}
		if strings.HasSuffix(path, ".md") {
			asks = append(asks, "rename")
		}
		for _, ask := range asks {
			if strings.Contains(text, ask) {
				t.Errorf("%s carries naming text %q, which no [naming] ask setting can turn off", path, ask)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("found no plugin files to check")
	}
}
