package keymap

import (
	"slices"
	"testing"
)

// The list answers a few bare letters beside its chords: the list takes no
// typing, so none of them reaches an agent. The chords still answer.
func TestListLettersAnswerBesideTheChords(t *testing.T) {
	m := resolve(t, nil)
	for key, want := range map[string]Action{
		"a": SwitchAccount, "y": ArchivedView, "p": ToggleRail,
		";": JumpWaiting, ":": QuickActions, "i": Triage,
		"alt+a": SwitchAccount, "ctrl+k": QuickActions, "ctrl+i": Triage,
	} {
		if got, ok := m.Action(ContextList, key); !ok || got != want {
			t.Errorf("%s on the list answers %q, want %s", key, got, want)
		}
	}
	if m.Key(ContextList, QuickActions) != "ctrl+k" {
		t.Errorf("quick actions leads with %q, want its chord", m.Key(ContextList, QuickActions))
	}
}

// A letter an operator bound before it had a default keeps what they bound it
// to, with nothing reported: the default gives it up. Here fold_all comes
// after switch_account in the catalog, so without the yield switch_account's
// new default would take a back.
func TestAnOverrideKeepsALetterThatLaterGotADefault(t *testing.T) {
	m := resolve(t, Overrides{ContextList: {FoldAll: {"a"}, Search: {"y", "ctrl+f"}}})
	if got, _ := m.Action(ContextList, "a"); got != FoldAll {
		t.Errorf("a answers %q, want fold_all", got)
	}
	if got, _ := m.Action(ContextList, "y"); got != Search {
		t.Errorf("y answers %q, want search", got)
	}
	if keys := m.Keys(ContextList, SwitchAccount); !slices.Equal(keys, []string{"alt+a"}) {
		t.Errorf("switch_account kept %v, want only its chord", keys)
	}
	if m.Bound(ContextList, ArchivedView) {
		t.Errorf("archived_view kept %v after y was bound elsewhere", m.Keys(ContextList, ArchivedView))
	}
}
