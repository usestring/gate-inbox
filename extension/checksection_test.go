package extension_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
)

// dirNoter notes the data directory it is configured with.
type dirNoter struct {
	stub
	dir string
}

func (d *dirNoter) Configure(cfg extension.Config) error {
	dir, err := cfg.DataDir()
	d.dir = dir
	if err != nil {
		return err
	}
	return d.stub.Configure(cfg)
}

// CheckSection asks the extension's own Configure, against a data directory
// that is gone afterwards, and leaves the registry to be configured afresh.
func TestCheckSection(t *testing.T) {
	one := &dirNoter{stub: stub{id: "one"}}
	registry, err := extension.NewRegistry([]extension.Extension{one, &panickyConfig{stub{id: "boom"}}})
	if err != nil {
		t.Fatal(err)
	}
	registry.Configure("", nil)

	if err := registry.CheckSection("one", map[string]any{"greeting": "hi"}); err != nil {
		t.Fatalf("a section it takes was refused: %v", err)
	}
	if one.dir == "" {
		t.Fatal("the check gave the extension no data directory")
	}
	if _, err := os.Stat(one.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the scratch data directory %s was left behind", one.dir)
	}
	if registry.Configured() {
		t.Fatal("a check left the registry marked as configured with the checked section")
	}
	if err := registry.CheckSection("one", map[string]any{"nope": 1}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("a key it does not read passed: %v", err)
	}
	if err := registry.CheckSection("boom", nil); err == nil || !strings.Contains(err.Error(), "bad section") {
		t.Fatalf("a panic passed: %v", err)
	}
	if err := registry.CheckSection("other", map[string]any{"anything": true}); err != nil {
		t.Fatalf("a section no extension here owns was judged: %v", err)
	}
}
