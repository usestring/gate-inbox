package sessioncmd

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func turnSnoozeOn(t *testing.T, h *sessionHarness) {
	t.Helper()
	if err := h.store.SetSetting(store.SnoozeSetting, "on"); err != nil {
		t.Fatal(err)
	}
}

func selfSnoozed(t *testing.T, h *sessionHarness) bool {
	t.Helper()
	self, err := h.store.SelfSnoozed(h.caller.ID)
	if err != nil {
		t.Fatalf("SelfSnoozed: %v", err)
	}
	return self
}

// With the experiment on, a session snoozes itself by naming no target or
// its own id, has to give the snooze an end no more than a day off, and may
// lift it again.
func TestASessionSnoozesItselfForAWhileOnly(t *testing.T) {
	h := newSessionHarness(t)
	turnSnoozeOn(t, h)

	until := time.Now().Add(time.Hour)
	got, err := h.sessions.Snooze(h.caller.ID, "", until)
	if err != nil {
		t.Fatalf("self-snooze with no target: %v", err)
	}
	if got.ID != h.caller.ID || !got.Muted || got.MutedUntil != until.Format(time.RFC3339) || !selfSnoozed(t, h) {
		t.Fatalf("self-snooze = %+v self %v, want the caller snoozed until %v by itself", got, selfSnoozed(t, h), until)
	}
	later := time.Now().Add(23 * time.Hour)
	if _, err := h.sessions.Snooze(h.caller.ID, h.caller.ID, later); err != nil {
		t.Fatalf("extending its own snooze by its own id: %v", err)
	}
	if stored, _ := h.store.Get(h.caller.ID); !stored.MutedUntil.Equal(later) || !selfSnoozed(t, h) {
		t.Fatalf("after extending: until %v self %v, want %v by itself", stored.MutedUntil, selfSnoozed(t, h), later)
	}

	if _, err := h.sessions.Snooze(h.caller.ID, "", time.Now().Add(25*time.Hour)); !errors.Is(err, ErrSelfSnoozeTooLong) {
		t.Fatalf("a 25h self-snooze = %v, want ErrSelfSnoozeTooLong", err)
	}
	if _, err := h.sessions.Mute(h.caller.ID, "", true); !errors.Is(err, ErrSelfMuteOpenEnded) {
		t.Fatalf("an open-ended self-mute = %v, want ErrSelfMuteOpenEnded", err)
	}
	if !strings.Contains(ErrSelfMuteOpenEnded.Error(), "pass for") {
		t.Fatalf("the open-ended refusal does not say how to fix it: %q", ErrSelfMuteOpenEnded)
	}
	if stored, _ := h.store.Get(h.caller.ID); !stored.MutedUntil.Equal(later) {
		t.Fatalf("a refused self-mute changed the snooze to %v", stored.MutedUntil)
	}

	got, err = h.sessions.Mute(h.caller.ID, "", false)
	if err != nil || got.Muted {
		t.Fatalf("lifting its own snooze = muted %v (err %v)", got.Muted, err)
	}
	if stored, _ := h.store.Get(h.caller.ID); stored.Muted {
		t.Fatal("the lift never reached the store")
	}
}

// A mute the user, or another session, set on a session is theirs: the
// session can neither replace nor lift it, and it stays as it was.
func TestASessionCannotUndoAMuteSomebodyElseSet(t *testing.T) {
	h := newSessionHarness(t)
	turnSnoozeOn(t, h)
	other := store.Session{ID: "beefcafe", Name: "other", Tool: "echoer", Cwd: t.TempDir(), Status: status.Working}
	if err := h.store.CreateSession(other); err != nil {
		t.Fatal(err)
	}
	userUntil := time.Now().Add(3 * time.Hour)
	cases := map[string]func() error{
		"the user's mute":       func() error { return h.store.SetMuted(h.caller.ID, true) },
		"the user's snooze":     func() error { return h.store.SetSnoozed(h.caller.ID, userUntil) },
		"another session's one": func() error { _, err := h.sessions.Snooze(other.ID, h.caller.ID, userUntil); return err },
	}
	for name, mute := range cases {
		t.Run(name, func(t *testing.T) {
			if err := h.store.SetMuted(h.caller.ID, false); err != nil {
				t.Fatal(err)
			}
			if _, err := h.sessions.Snooze(h.caller.ID, "", time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("self-snooze before: %v", err)
			}
			if err := mute(); err != nil {
				t.Fatalf("mute: %v", err)
			}
			before, _ := h.store.Get(h.caller.ID)
			if _, err := h.sessions.Snooze(h.caller.ID, "", time.Now().Add(time.Minute)); !errors.Is(err, store.ErrMutedByOther) {
				t.Fatalf("self-snooze over it = %v, want ErrMutedByOther", err)
			}
			if _, err := h.sessions.Mute(h.caller.ID, h.caller.ID, false); !errors.Is(err, store.ErrMutedByOther) {
				t.Fatalf("self-unmute of it = %v, want ErrMutedByOther", err)
			}
			after, _ := h.store.Get(h.caller.ID)
			if !after.Muted || !after.MutedUntil.Equal(before.MutedUntil) || selfSnoozed(t, h) {
				t.Fatalf("the mute moved: before until %v, after muted %v until %v self %v",
					before.MutedUntil, after.Muted, after.MutedUntil, selfSnoozed(t, h))
			}
			// The user's own unmute always works.
			if err := h.store.SetMuted(h.caller.ID, false); err != nil {
				t.Fatalf("user unmute: %v", err)
			}
		})
	}
}

// Muting another session keeps its old rules: no cap on a snooze's length,
// and a mute with no end.
func TestMutingAnotherSessionIsUnchanged(t *testing.T) {
	h := newSessionHarness(t)
	turnSnoozeOn(t, h)
	target := store.Session{ID: "beefd00d", Name: "target", Tool: "echoer", Cwd: t.TempDir(), Status: status.Working}
	if err := h.store.CreateSession(target); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(72 * time.Hour)
	if _, err := h.sessions.Snooze(h.caller.ID, target.ID, until); err != nil {
		t.Fatalf("a three-day snooze of another session: %v", err)
	}
	if got, err := h.sessions.Mute(h.caller.ID, target.ID, true); err != nil || !got.Muted || got.MutedUntil != "" {
		t.Fatalf("an open-ended mute of another session = %+v (err %v)", got, err)
	}
	if self, _ := h.store.SelfSnoozed(target.ID); self {
		t.Fatal("another session's mute reads as the target's own")
	}
}

// With the experiment off a session's own id is a target like any other, as
// before, and an empty one is still refused.
func TestWithTheExperimentOffASessionsOwnIDIsAnyTarget(t *testing.T) {
	h := newSessionHarness(t)
	if _, err := h.sessions.Mute(h.caller.ID, "", true); err == nil || !strings.Contains(err.Error(), "session_id is empty") {
		t.Fatalf("an empty target while off = %v, want the empty-id refusal", err)
	}
	got, err := h.sessions.Mute(h.caller.ID, h.caller.ID, true)
	if err != nil || !got.Muted || got.MutedUntil != "" {
		t.Fatalf("muting itself while off = %+v (err %v), want the open-ended mute it always was", got, err)
	}
	if got, err = h.sessions.Mute(h.caller.ID, h.caller.ID, false); err != nil || got.Muted {
		t.Fatalf("unmuting itself while off = %+v (err %v)", got, err)
	}
	if _, err := h.sessions.Snooze(h.caller.ID, "", time.Now().Add(time.Hour)); !errors.Is(err, store.ErrSnoozeOff) {
		t.Fatalf("a self-snooze while off = %v, want ErrSnoozeOff", err)
	}
}
