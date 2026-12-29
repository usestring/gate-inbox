package store

import (
	"errors"
	"testing"
	"time"
)

func newSelfSnoozeStore(t *testing.T) *Store {
	t.Helper()
	st := newTestStore(t)
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatalf("create: %v", err)
	}
	enableSnooze(t, st)
	return st
}

func requireMute(t *testing.T, st *Store, wantMuted bool, wantUntil time.Time, wantSelf bool) {
	t.Helper()
	got, err := st.Get("a")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	self, err := st.SelfSnoozed("a")
	if err != nil {
		t.Fatalf("SelfSnoozed: %v", err)
	}
	if got.Muted != wantMuted || !got.MutedUntil.Equal(wantUntil) || self != wantSelf {
		t.Fatalf("row = muted %v until %v self %v, want muted %v until %v self %v",
			got.Muted, got.MutedUntil, self, wantMuted, wantUntil, wantSelf)
	}
}

// A session may set, extend, shorten and lift a snooze of its own, and only
// that one reads as self-set.
func TestASessionSetsExtendsAndLiftsItsOwnSnooze(t *testing.T) {
	st := newSelfSnoozeStore(t)
	requireMute(t, st, false, time.Time{}, false)

	first := time.Now().Add(time.Hour)
	if err := st.SetSelfSnoozed("a", first); err != nil {
		t.Fatalf("self-snooze: %v", err)
	}
	requireMute(t, st, true, first, true)

	longer := first.Add(2 * time.Hour)
	if err := st.SetSelfSnoozed("a", longer); err != nil {
		t.Fatalf("extend: %v", err)
	}
	requireMute(t, st, true, longer, true)

	shorter := time.Now().Add(10 * time.Minute)
	if err := st.SetSelfSnoozed("a", shorter); err != nil {
		t.Fatalf("shorten: %v", err)
	}
	requireMute(t, st, true, shorter, true)

	if err := st.LiftSelfSnooze("a"); err != nil {
		t.Fatalf("lift: %v", err)
	}
	requireMute(t, st, false, time.Time{}, false)
	if err := st.LiftSelfSnooze("a"); err != nil {
		t.Fatalf("lifting an unmuted row = %v, want a no-op", err)
	}
	if err := st.SetSelfSnoozed("ghost", first); err == nil {
		t.Fatal("self-snoozing a row that does not exist succeeded")
	}
}

// A mute or snooze somebody else set is never touched by the session's own
// writes, and a mute written over a self-snooze is the writer's from then on,
// including one from an older build that never names self_snooze_until.
func TestASessionCannotOverrideAMuteItDidNotSet(t *testing.T) {
	userUntil := time.Now().Add(3 * time.Hour)
	cases := map[string]func(t *testing.T, st *Store) (time.Time, error){
		"mute key": func(t *testing.T, st *Store) (time.Time, error) {
			return time.Time{}, st.SetMuted("a", true)
		},
		"snooze": func(t *testing.T, st *Store) (time.Time, error) {
			return userUntil, st.SetSnoozed("a", userUntil)
		},
		"snooze to the same end": func(t *testing.T, st *Store) (time.Time, error) {
			// The session's own end, set again by the user: it is theirs now.
			got, _ := st.Get("a")
			return got.MutedUntil, st.SetSnoozed("a", got.MutedUntil)
		},
		"older build's snooze": func(t *testing.T, st *Store) (time.Time, error) {
			_, err := st.db.Exec(`UPDATE sessions SET muted = 1, muted_until = ? WHERE id = 'a'`, encodeTime(userUntil))
			return userUntil, err
		},
		"older build's mute": func(t *testing.T, st *Store) (time.Time, error) {
			_, err := st.db.Exec(`UPDATE sessions SET muted = 1, muted_until = 0 WHERE id = 'a'`)
			return time.Time{}, err
		},
	}
	for name, mute := range cases {
		t.Run(name, func(t *testing.T) {
			st := newSelfSnoozeStore(t)
			if err := st.SetSelfSnoozed("a", time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("self-snooze: %v", err)
			}
			until, err := mute(t, st)
			if err != nil {
				t.Fatalf("user mute: %v", err)
			}
			requireMute(t, st, true, until, false)
			if err := st.SetSelfSnoozed("a", time.Now().Add(time.Minute)); !errors.Is(err, ErrMutedByOther) {
				t.Fatalf("self-snooze over it = %v, want ErrMutedByOther", err)
			}
			requireMute(t, st, true, until, false)
			if err := st.LiftSelfSnooze("a"); !errors.Is(err, ErrMutedByOther) {
				t.Fatalf("self-unmute of it = %v, want ErrMutedByOther", err)
			}
			requireMute(t, st, true, until, false)
		})
	}
}

// The operator handing a session something lifts its own snooze, so the
// reply is not hidden from them, and leaves a mute or snooze they set alone.
func TestTheOperatorsInputLiftsOnlyASelfSnooze(t *testing.T) {
	st := newSelfSnoozeStore(t)
	if err := st.SetSelfSnoozed("a", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("self-snooze: %v", err)
	}
	at := time.Now()
	if err := st.SetOperatorAt("a", at); err != nil {
		t.Fatalf("SetOperatorAt: %v", err)
	}
	got, _ := st.Get("a")
	if !got.OperatorAt.Equal(at) {
		t.Fatalf("operator_at = %v, want %v", got.OperatorAt, at)
	}
	requireMute(t, st, false, time.Time{}, false)

	userUntil := time.Now().Add(2 * time.Hour)
	if err := st.SetSnoozed("a", userUntil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetOperatorAt("a", time.Now()); err != nil {
		t.Fatal(err)
	}
	requireMute(t, st, true, userUntil, false)

	if err := st.SetMuted("a", true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetOperatorAt("a", time.Now()); err != nil {
		t.Fatal(err)
	}
	requireMute(t, st, true, time.Time{}, false)
}

// The board's pass ends a self-snooze the way it ends any other: at its
// time, or when the session stops on a dialog or errors.
func TestThePassEndsASelfSnoozeLikeAnyOther(t *testing.T) {
	st := newSelfSnoozeStore(t)
	until := time.Now().Add(time.Hour)
	if err := st.SetSelfSnoozed("a", until); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyDerivedStates(time.Now(), []DerivedState{{ID: "a", EndSnooze: until}}); err != nil {
		t.Fatalf("ApplyDerivedStates: %v", err)
	}
	requireMute(t, st, false, time.Time{}, false)
}

func TestSelfSnoozeIsRefusedWhileTheExperimentIsOff(t *testing.T) {
	st := newTestStore(t)
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSelfSnoozed("a", time.Now().Add(time.Hour)); !errors.Is(err, ErrSnoozeOff) {
		t.Fatalf("self-snooze while off = %v, want ErrSnoozeOff", err)
	}
	requireMute(t, st, false, time.Time{}, false)
}

// A database the board has not migrated to 00014 yet has no column to tell a
// session's own snooze by, so no session may snooze itself, and every other
// mute write, and the operator's stamp, still works.
func TestWithoutTheColumnNoSessionSnoozesItself(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.db.Exec(`ALTER TABLE sessions DROP COLUMN self_snooze_until`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatal(err)
	}
	enableSnooze(t, st)
	if err := st.SetSelfSnoozed("a", time.Now().Add(time.Hour)); !errors.Is(err, ErrSelfSnoozeUnavailable) {
		t.Fatalf("self-snooze without the column = %v, want ErrSelfSnoozeUnavailable", err)
	}
	if err := st.LiftSelfSnooze("a"); err != nil {
		t.Fatalf("lifting an unmuted row without the column = %v", err)
	}
	until := time.Now().Add(time.Hour)
	if err := st.SetSnoozed("a", until); err != nil {
		t.Fatalf("snooze without the column: %v", err)
	}
	if err := st.SetOperatorAt("a", time.Now()); err != nil {
		t.Fatalf("SetOperatorAt without the column: %v", err)
	}
	requireMute(t, st, true, until, false)
	if err := st.LiftSelfSnooze("a"); !errors.Is(err, ErrMutedByOther) {
		t.Fatalf("self-unmute of a user snooze without the column = %v, want ErrMutedByOther", err)
	}
	if err := st.SetMuted("a", false); err != nil {
		t.Fatalf("unmute without the column: %v", err)
	}
}
