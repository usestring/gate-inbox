package sessioncmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// groupHarness is the session harness with a second group to refile into.
func groupHarness(t *testing.T) *sessionHarness {
	t.Helper()
	h := newSessionHarness(t)
	if err := h.store.CreateGroup("frontend", t.TempDir()); err != nil {
		t.Fatalf("create group: %v", err)
	}
	return h
}

func stored(t *testing.T, h *sessionHarness, id string) store.Session {
	t.Helper()
	sess, err := h.store.Get(id)
	if err != nil {
		t.Fatalf("Get %s: %v", id, err)
	}
	return sess
}

// The move is the filing and nothing else: the row, its children and its
// linked migration rows change group, and parent, owner and directory stay.
func TestGroupSessionsRefilesOnlyTheGroup(t *testing.T) {
	h := groupHarness(t)
	other := row(t, h, store.Session{ID: "other001", Name: "another-agent", SpawnedBy: h.caller.ID, Cwd: "/work/other"})
	kid := row(t, h, store.Session{ID: "kid00001", Name: "its-child", ParentID: other.ID})
	linked := row(t, h, store.Session{ID: "linked01", Name: "migrated-copy", MigrationID: other.ID})
	result, err := h.sessions.GroupSessions(h.caller.ID, []string{other.ID}, "frontend")
	if err != nil {
		t.Fatalf("GroupSessions: %v", err)
	}
	if result.Failed != 0 || len(result.Sessions) != 1 {
		t.Fatalf("result = %+v", result)
	}
	entry := result.Sessions[0]
	if !entry.Moved || entry.From != "backend" || entry.ID != other.ID || entry.Requested != other.ID {
		t.Fatalf("entry = %+v", entry)
	}
	moved := stored(t, h, other.ID)
	if moved.Group != "frontend" || moved.ParentID != "" || moved.SpawnedBy != h.caller.ID || moved.Cwd != "/work/other" {
		t.Fatalf("stored = group %q parent %q spawned_by %q cwd %q", moved.Group, moved.ParentID, moved.SpawnedBy, moved.Cwd)
	}
	if child := stored(t, h, kid.ID); child.Group != "frontend" || child.ParentID != other.ID {
		t.Fatalf("child = group %q parent %q, want it carried along under its parent", child.Group, child.ParentID)
	}
	if copy := stored(t, h, linked.ID); copy.Group != "frontend" {
		t.Fatalf("linked row group = %q, want it carried along", copy.Group)
	}
	if text := FormatGroupResult(result); !strings.Contains(text, "moved another-agent (other001) from backend to frontend") {
		t.Fatalf("text = %q", text)
	}
}

// The group says nothing about who answers a session, so a session may
// refile itself; its tmux label follows, as when a person moves it.
func TestGroupSessionsMovesTheCallerAndRelabelsItsPane(t *testing.T) {
	h := groupHarness(t)
	result, err := h.sessions.GroupSessions(h.caller.ID, []string{h.caller.ID}, "frontend")
	if err != nil || result.Failed != 0 {
		t.Fatalf("GroupSessions on itself = %+v, %v", result, err)
	}
	if got := stored(t, h, h.caller.ID).Group; got != "frontend" {
		t.Fatalf("caller group = %q", got)
	}
	label, err := h.driver.PaneState(h.caller.ID, "#{window_name}")
	if err != nil {
		t.Fatalf("PaneState: %v", err)
	}
	if want := "frontend · calling-agent"; strings.TrimSpace(label) != want {
		t.Fatalf("window name = %q, want %q", label, want)
	}
}

func TestGroupSessionsResolvesAConversationIDAndTheRoot(t *testing.T) {
	h := groupHarness(t)
	other := row(t, h, store.Session{ID: "other002", Name: "by-conversation"})
	if err := h.store.SetAgentSessionID(other.ID, "conv-other"); err != nil {
		t.Fatal(err)
	}
	result, err := h.sessions.GroupSessions(h.caller.ID, []string{"conv-other"}, "")
	if err != nil || result.Failed != 0 {
		t.Fatalf("GroupSessions by conversation id = %+v, %v", result, err)
	}
	if got := stored(t, h, other.ID).Group; got != "" {
		t.Fatalf("group = %q, want the root", got)
	}
	if text := FormatGroupResult(result); !strings.Contains(text, "from backend to root") {
		t.Fatalf("text = %q", text)
	}
}

// A child is drawn in its parent's group, so it is refused with the way out,
// and the refusal does not stop or undo the ids beside it.
func TestGroupSessionsRefusesANestedChildAndMovesTheRest(t *testing.T) {
	h := groupHarness(t)
	parent := row(t, h, store.Session{ID: "parent01", Name: "a-parent"})
	kid := row(t, h, store.Session{ID: "kid00002", Name: "a-child", ParentID: parent.ID})
	loose := row(t, h, store.Session{ID: "loose001", Name: "loose-agent"})
	result, err := h.sessions.GroupSessions(h.caller.ID, []string{kid.ID, "missing1", loose.ID}, "frontend")
	if err != nil {
		t.Fatalf("GroupSessions: %v", err)
	}
	if result.Failed != 2 || len(result.Sessions) != 3 {
		t.Fatalf("result = %+v, want two refusals of three", result)
	}
	refused := result.Sessions[0].Error
	for _, want := range []string{"nested under session parent01", "move parent01", "place_session release true"} {
		if !strings.Contains(refused, want) {
			t.Errorf("child refusal %q does not say %q", refused, want)
		}
	}
	if missing := result.Sessions[1].Error; !strings.Contains(missing, "does not exist") || !strings.Contains(missing, "list_sessions") {
		t.Errorf("missing refusal = %q", missing)
	}
	if !result.Sessions[2].Moved {
		t.Fatalf("loose entry = %+v, want it moved despite the refusals", result.Sessions[2])
	}
	if got := stored(t, h, kid.ID); got.Group != "backend" || got.ParentID != parent.ID {
		t.Fatalf("child = group %q parent %q, want it untouched", got.Group, got.ParentID)
	}
	if got := stored(t, h, loose.ID).Group; got != "frontend" {
		t.Fatalf("loose group = %q", got)
	}
	text := FormatGroupResult(result)
	if !strings.Contains(text, "not moved kid00002:") || !strings.Contains(text, "not moved missing1:") {
		t.Fatalf("text = %q, want every refusal listed", text)
	}
}

// A group is never made on the way: a typo would add a heading.
func TestGroupSessionsRefusesAnUnknownOrArchivedGroup(t *testing.T) {
	h := groupHarness(t)
	other := row(t, h, store.Session{ID: "other003", Name: "another-agent"})
	_, err := h.sessions.GroupSessions(h.caller.ID, []string{other.ID}, "fronted")
	if err == nil || !strings.Contains(err.Error(), "list_groups") || !strings.Contains(err.Error(), "create_group") {
		t.Fatalf("unknown group err = %v, want one naming list_groups and create_group", err)
	}
	groups, err := h.store.Groups()
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(groups, func(g store.Group) bool { return g.Name == "fronted" }) {
		t.Fatal("an unknown group was created")
	}
	if err := h.store.SetGroupArchived("frontend", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sessions.GroupSessions(h.caller.ID, []string{other.ID}, "frontend"); err == nil || !strings.Contains(err.Error(), "archived") {
		t.Fatalf("archived group err = %v", err)
	}
	if got := stored(t, h, other.ID).Group; got != "backend" {
		t.Fatalf("group = %q, want it left where it was", got)
	}
	if _, err := h.sessions.GroupSessions(h.caller.ID, nil, "backend"); err == nil {
		t.Fatal("no ids succeeded")
	}
}

// Asking for the group a row is already in changes nothing, its place in
// the group's order included.
func TestGroupSessionsLeavesARowAlreadyThereInPlace(t *testing.T) {
	h := groupHarness(t)
	first := row(t, h, store.Session{ID: "first001", Name: "first-agent"})
	row(t, h, store.Session{ID: "second01", Name: "second-agent"})
	order := func() []string {
		sessions, err := h.store.ListSessions(true)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, sess := range sessions {
			if sess.Group == "backend" {
				ids = append(ids, sess.ID)
			}
		}
		return ids
	}
	before := order()
	result, err := h.sessions.GroupSessions(h.caller.ID, []string{first.ID}, "/backend/")
	if err != nil || result.Failed != 0 {
		t.Fatalf("GroupSessions = %+v, %v", result, err)
	}
	if result.Sessions[0].Moved {
		t.Fatalf("entry = %+v, want a no-op", result.Sessions[0])
	}
	if after := order(); !slices.Equal(before, after) {
		t.Fatalf("order %v became %v", before, after)
	}
	if text := FormatGroupResult(result); !strings.Contains(text, "already in backend") {
		t.Fatalf("text = %q", text)
	}
}
