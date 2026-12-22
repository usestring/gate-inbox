package ui

import (
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// trackedBadge marks a session whose CLI Proxy usage is tracked under a
// workload: "tracked: <name>", inherited workloads included, so no session
// is tracked without its row saying so. It gives way to the bare word, then
// to nothing, as room runs out; the selected session's details always
// carry the full value (trackedFact).
func trackedBadge(sess store.Session, room int) string {
	if sess.TrackUsageAs == "" {
		return ""
	}
	for _, text := range []string{trackusage.RowLabel(sess.TrackUsageAs), "tracked"} {
		if badgeSeparator+textfmt.Width(text) <= room {
			return badgeGap + annotationStyle.Render(text)
		}
	}
	return ""
}

// trackedFact is the details rail's line for a tracked session, nothing for
// an untracked one.
func trackedFact(pad string, sess store.Session, room int) []string {
	if sess.TrackUsageAs == "" {
		return nil
	}
	return []string{railFact(pad, "tracked", annotationStyle.Render(textfmt.TruncateWidth(sess.TrackUsageAs, max(room-railFactLabelWidth, 1), "…")))}
}
