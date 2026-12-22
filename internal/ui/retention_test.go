package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// The countdown is the one thing about an archived row that cannot be read
// off the row itself, so it has to be right at both ends of the window.
func TestArchiveTimeLeftCountsDown(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		sess store.Session
		want string
	}{
		{"live row is not on the clock", store.Session{}, ""},
		{"unstamped archive is not on the clock", store.Session{Archived: true}, ""},
		{"just filed", store.Session{Archived: true, ArchivedAt: now.Add(-time.Minute)}, "7d left"},
		{"most of the way through", store.Session{Archived: true, ArchivedAt: now.Add(-6*24*time.Hour - time.Minute)}, "24h left"},
		{"last hours", store.Session{Archived: true, ArchivedAt: now.Add(-archiveRetention + 90*time.Minute)}, "2h left"},
		{"last minutes", store.Session{Archived: true, ArchivedAt: now.Add(-archiveRetention + 30*time.Second)}, "1m left"},
		{"past the window", store.Session{Archived: true, ArchivedAt: now.Add(-archiveRetention - time.Hour)}, "due to go"},
	}
	for _, tc := range cases {
		got, turn := archiveTimeLeft(tc.sess, now)
		if got != tc.want {
			t.Errorf("%s: archiveTimeLeft = %q, want %q", tc.name, got, tc.want)
		}
		// The rail keeps the countdown until turn, so it must read the
		// same up to the nanosecond before and differently at it.
		if turn.IsZero() {
			if got != "" && got != "due to go" {
				t.Errorf("%s: %q never turns", tc.name, got)
			}
			continue
		}
		if before, _ := archiveTimeLeft(tc.sess, turn.Add(-time.Nanosecond)); !turn.After(now) || before != got {
			t.Errorf("%s: %q read %q before its turn at %v", tc.name, got, before, turn.Sub(now))
		}
		if at, _ := archiveTimeLeft(tc.sess, turn); at == got {
			t.Errorf("%s: %q still reads the same at its turn", tc.name, got)
		}
	}
}
