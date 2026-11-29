package sessioncmd

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// A child follows the operator's setting for its parent's children, may turn
// its own prompts back on, and may not turn them off where the operator has
// not allowed it.
func TestChildSkipPermissionsFollowsTheParentsChildrenSetting(t *testing.T) {
	yes, no := true, false
	allowed := store.Session{ChildrenSkipPermissions: true}
	bypassing := store.Session{SkipPermissions: true}
	withheld := store.Session{}
	for _, c := range []struct {
		name      string
		caller    store.Session
		asked     *bool
		supported bool
		want      bool
		refused   bool
	}{
		{"unset follows an allowing parent", allowed, nil, true, true, false},
		{"unset inherits the parent's bypass", bypassing, nil, true, true, false},
		{"true inherits the parent's bypass", bypassing, &yes, true, true, false},
		{"false narrows the inherited bypass", bypassing, &no, true, false, false},
		{"unset follows a withholding parent", withheld, nil, true, false, false},
		{"unset keeps prompts on a CLI with no flag", allowed, nil, false, false, false},
		{"false narrows an allowing parent", allowed, &no, true, false, false},
		{"true under an allowing parent", allowed, &yes, true, true, false},
		{"true under a withholding parent", withheld, &yes, true, false, true},
	} {
		got, err := childSkipPermissions(c.caller, c.asked, c.supported)
		if c.refused {
			if err == nil || !strings.Contains(err.Error(), "skip_permissions") {
				t.Errorf("%s: err = %v, want a refusal", c.name, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func TestBypassReachesDescendantsThroughCreate(t *testing.T) {
	h := newSessionHarness(t)
	on, off := true, false
	root, err := h.sessions.Create("", CreateSessionOptions{
		Name: "parent", Tool: "claude", Directory: h.caller.Cwd, Nest: &off, SkipPermissions: &on,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := h.sessions.Create(root.ID, CreateSessionOptions{Name: "child", Tool: "claude"})
	if err != nil || !child.SkipPermissions || !child.ChildrenSkipPermissions {
		t.Fatalf("inherited child policy = %+v (%v)", child, err)
	}
	scoped, err := h.sessions.Create(root.ID, CreateSessionOptions{Name: "child-with-prompts", Tool: "claude", SkipPermissions: &off})
	if err != nil || scoped.SkipPermissions || !scoped.ChildrenSkipPermissions {
		t.Fatalf("scoped opt-out = %+v (%v)", scoped, err)
	}
	grandchild, err := h.sessions.Create(scoped.ID, CreateSessionOptions{Name: "grandchild", Tool: "claude"})
	if err != nil || !grandchild.SkipPermissions {
		t.Fatalf("inherited grandchild policy = %+v (%v)", grandchild, err)
	}
}

// An agent's move may keep or turn off either setting, and turn one on only
// for a child it spawned while the operator lets its children skip.
func TestMigrateRaisesSkipPermissionsOnlyWhereAllowed(t *testing.T) {
	on, off := true, false
	parent := store.Session{ID: "parent01", ChildrenSkipPermissions: true}
	bypassing := store.Session{ID: "parent01", SkipPermissions: true}
	stranger := store.Session{ID: "strange1"}
	child := store.Session{ID: "child001", SpawnedBy: "parent01"}
	skipping := store.Session{ID: "skipper1", SkipPermissions: true, ChildrenSkipPermissions: true}
	for _, c := range []struct {
		name    string
		caller  store.Session
		source  store.Session
		opts    MigrateOptions
		refused bool
	}{
		{"left alone", stranger, child, MigrateOptions{}, false},
		{"turned off", stranger, skipping, MigrateOptions{SkipPermissions: &off, ChildrenSkipPermissions: &off}, false},
		{"kept on", stranger, skipping, MigrateOptions{SkipPermissions: &on, ChildrenSkipPermissions: &on}, false},
		{"raised by the allowing spawner", parent, child, MigrateOptions{SkipPermissions: &on, ChildrenSkipPermissions: &on}, false},
		{"raised by the bypassing spawner", bypassing, child, MigrateOptions{SkipPermissions: &on}, false},
		{"raised by anyone else", stranger, child, MigrateOptions{SkipPermissions: &on}, true},
		{"children raised by anyone else", stranger, child, MigrateOptions{ChildrenSkipPermissions: &on}, true},
	} {
		err := mayRaiseSkipPermissions(c.caller, c.source, c.opts)
		if (err != nil) != c.refused {
			t.Errorf("%s: err = %v, refused want %v", c.name, err, c.refused)
		}
	}
}
