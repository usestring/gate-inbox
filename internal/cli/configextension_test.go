package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

// picky takes a mode of "a" or "b" and nothing else, and leaves a marker in
// its data directory each time it is configured.
type picky struct{ mode string }

func (*picky) Descriptor() extension.Descriptor { return extension.Descriptor{ID: "picky"} }

func (p *picky) Configure(c extension.Config) error {
	var s struct {
		Mode string `toml:"mode"`
	}
	if err := c.Decode(&s); err != nil {
		return err
	}
	if s.Mode != "" && s.Mode != "a" && s.Mode != "b" {
		return fmt.Errorf("mode %q is not a or b", s.Mode)
	}
	dir, err := c.DataDir()
	if err != nil {
		return err
	}
	p.mode = s.Mode
	return os.WriteFile(filepath.Join(dir, "configured"), nil, 0o644)
}

// withPicky registers picky as the build's one extension for the config
// commands' check.
func withPicky(t *testing.T) {
	t.Helper()
	reg, err := extension.NewRegistry([]extension.Extension{&picky{}})
	if err != nil {
		t.Fatal(err)
	}
	UseExtensionCheck(reg.CheckSection)
	t.Cleanup(func() { UseExtensionCheck(nil) })
}

// storeUnchecked writes overrides past every check, as a build without the
// extension, or one from before this check, could have.
func storeUnchecked(t *testing.T, dir string, set config.Overrides) {
	t.Helper()
	st, err := openConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.ChangeConfig(store.ConfigSourceSet, func(o config.Overrides) (config.Overrides, error) {
		for k, v := range set {
			o[k] = v
		}
		return o, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestConfigSetRefusesWhatTheExtensionWouldRefuse(t *testing.T) {
	withPicky(t)
	dir := configDir(t)
	var out bytes.Buffer
	err := runConfigSet(&out, []string{"extensions.picky.mode", "sometimes"}, "", dir)
	if err == nil || !strings.Contains(err.Error(), `extensions.picky: mode "sometimes" is not a or b`) {
		t.Fatalf("a mode the extension refuses was stored: %v\n%s", err, out.String())
	}
	if got := runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigList(out, nil, "", dir) }); strings.Contains(got, "picky") {
		t.Fatalf("the refused value is listed:\n%s", got)
	}
	runConfig(t, dir, func(out *bytes.Buffer) error {
		return runConfigSet(out, []string{"extensions.picky.mode", "b"}, "", dir)
	})
	// Configure ran against a scratch directory, never the extension's own.
	if _, err := os.Stat(extension.DataDir(dir, "picky")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checking the section touched the extension's data directory: %v", err)
	}
	// A typo in the key is the extension's to refuse too.
	if err := runConfigSet(&out, []string{"extensions.picky.mood", "a"}, "", dir); err == nil {
		t.Fatal("a key the extension does not read was stored")
	}
}

// A bad value already stored, by an older build or one without the
// extension, can always be taken out again, and does not hold up changes
// elsewhere.
func TestABadExtensionValueCanAlwaysBeUnset(t *testing.T) {
	withPicky(t)
	dir := configDir(t)
	storeUnchecked(t, dir, config.Overrides{"extensions.picky.mode": "sometimes", "extensions.picky.extra": true})

	runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigSet(out, []string{"editor", "vi"}, "", dir) })
	runConfig(t, dir, func(out *bytes.Buffer) error {
		return runConfigUnset(out, []string{"extensions.picky.mode"}, "", dir)
	})
	runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigUnset(out, []string{"extensions.picky"}, "", dir) })
	if got := runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigList(out, nil, "", dir) }); strings.Contains(got, "picky") {
		t.Fatalf("unset left the section:\n%s", got)
	}
}

// A section no extension in this build owns is another build's to judge.
func TestConfigSetLeavesOtherBuildsSectionsAlone(t *testing.T) {
	withPicky(t)
	dir := configDir(t)
	runConfig(t, dir, func(out *bytes.Buffer) error {
		return runConfigSet(out, []string{"extensions.elsewhere.mode", "anything"}, "", dir)
	})
}

func TestTouchedExtensions(t *testing.T) {
	before := config.Overrides{"extensions.same.a": int64(1), "extensions.gone.a": "x", "extensions.changed.a": "x", "editor": "vi"}
	after := config.Overrides{"extensions.same.a": int64(1), "extensions.changed.a": "y", "extensions.new.b": true, "editor": "emacs"}
	got := touchedExtensions(before, after)
	if strings.Join(got, ",") != "changed,new" {
		t.Fatalf("touched = %v, want changed,new", got)
	}
}
