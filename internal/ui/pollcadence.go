package ui

import (
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
	"github.com/usestring/gate-inbox/internal/tmux"
)

const (
	backgroundWorkingInterval = 4 * time.Second
	backgroundStableInterval  = 15 * time.Second
	submissionStatusGrace     = 3 * time.Second
)

type paneBinding struct {
	tool, conversation, cwd, role, parent, spawnedBy string
	socket, pane, status, pinned                     string
	acked                                            bool
}

type hookStamp struct {
	size     int64
	modified time.Time
}

type paneSample struct {
	pid         int
	binding     paneBinding
	hook        hookStamp
	capture     tmux.Capture
	proc        sysstat.ProcStat
	procAt      time.Time
	clean       string
	reading     screenReading
	questions   []convo.AskQuestion
	turnFailure string
	recovery    recoveryObservation
}

// screenReading is what a pass reads off a pane's stripped screen for the
// board's own use: the text the filter searches, the excerpt a working row
// shows, and the permission mode in Claude's footer. Each is a function of
// the screen, the tool and the pane's width alone.
//
// Most panes on a big board are not recaptured on a given pass (see
// paneQuiet), and the pass used to read all three again off the screen it
// had kept, every pass, for every pane: the activity region, the footer
// regexp and a lowered copy of the screen were a steady share of the
// poller's CPU with nothing new to find. The reading is kept with the
// sample and reused for as long as the screen, tool and width it was taken
// from are the same, which also covers a recapture that found the screen
// unchanged.
type screenReading struct {
	// of, tool and width are what the reading was taken from. ok tells a
	// reading apart from the zero value, which an empty screen would
	// otherwise match.
	of, tool    string
	width       int
	ok          bool
	search      string
	activity    string
	hasActivity bool
	mode        string
	hasMode     bool
}

// readScreen returns the reading of clean as tool shows it in a pane width
// cells wide, reusing was when it was taken from the same screen, tool and
// width.
func (p *poller) readScreen(was screenReading, tool, clean string, width int) screenReading {
	if was.ok && was.tool == tool && was.width == width && was.of == clean {
		return was
	}
	r := screenReading{of: clean, tool: tool, width: width, ok: true, search: paneSearchText(clean, width)}
	if region, ok := p.engine.ActivityRegion(tool, clean); ok {
		r.activity, r.hasActivity = activityExcerpt(region), true
	}
	r.mode, r.hasMode = paneMode(tool, clean)
	return r
}

// paneSearchText is the screen as the filter matches it: case folded, and
// with each row that fills the pane's width joined to the row after it.
// capture-pane prints a row the pane wrapped the same way it prints a row the
// program ended, so a path or id the pane broke at its edge would otherwise
// hold a newline that no typed query can match across.
//
// A full row is the only sign of a wrap this capture carries. capture-pane -J
// knows for certain, but it would hand every other reader of the capture
// joined lines in place of the rows the operator sees, and a second capture
// to have both would cost the pass another screen per pane. A row a program
// filled and then ended is joined as well. A query holds no newline, so that
// join can match a phrase across the edge but never loses one the rows held.
// A width of zero, where the pane's was not read, joins nothing.
func paneSearchText(clean string, width int) string {
	if width <= 0 {
		return strings.ToLower(clean)
	}
	var joined strings.Builder
	copied := 0
	for at := 0; ; {
		end := strings.IndexByte(clean[at:], '\n')
		if end < 0 {
			break
		}
		end += at
		if end+1 < len(clean) && fillsWidth(clean[at:end], width) {
			if copied == 0 {
				joined.Grow(len(clean))
			}
			joined.WriteString(clean[copied:end])
			copied = end + 1
		}
		at = end + 1
	}
	if copied == 0 {
		return strings.ToLower(clean)
	}
	joined.WriteString(clean[copied:])
	return strings.ToLower(joined.String())
}

// fillsWidth reports whether a row of the stripped screen takes up all width
// cells. No character is wider in cells than in UTF-8 bytes, so a row with
// fewer bytes than cells is settled without measuring it, which is nearly
// every row. Most of the rest are an agent's rules and box sides, and
// printable ASCII and box drawing are one cell each, so a row of only those
// is counted rune by rune rather than split into grapheme clusters.
func fillsWidth(row string, width int) bool {
	if len(row) < width {
		return false
	}
	cells := 0
	for _, r := range row {
		if r < ' ' || r > '~' && (r < '─' || r > '▟') {
			return ansi.StringWidth(row) >= width
		}
		cells++
	}
	return cells >= width
}

func (p *poller) paneBinding(sess store.Session) paneBinding {
	pinned, _ := p.pinnedStatus(sess.ID)
	return paneBinding{
		tool: sess.Tool, conversation: sess.AgentSessionID, cwd: sess.Cwd,
		role: sess.Role, parent: sess.ParentID, spawnedBy: sess.SpawnedBy,
		socket: sess.TmuxSocket, pane: sess.TmuxPaneID, status: sess.Status,
		pinned: pinned, acked: sess.Acked,
	}
}

func (p *poller) hookStamp(sess store.Session) hookStamp {
	if p.hooks == nil || !hooks.FileStatus(p.statusSources[sess.Tool]) && !sessionhooks.Role(sess.Role).PinnedStatus {
		return hookStamp{}
	}
	info, err := os.Stat(p.hooks.StatusFile(sess.ID))
	if err != nil {
		return hookStamp{}
	}
	return hookStamp{size: info.Size(), modified: info.ModTime()}
}

func (p *poller) paneInterval(sess store.Session) time.Duration {
	if sess.ParentID != "" || sess.SpawnedBy != "" {
		return p.interval
	}
	switch sess.Status {
	case status.Working, status.Background:
		return max(p.interval, backgroundWorkingInterval)
	case status.Idle, status.Waiting, status.Finished, status.Errored:
		return max(p.interval, backgroundStableInterval)
	default:
		return p.interval
	}
}

func (p *poller) paneDue(sess store.Session, sample paneSample, selectedID string, now time.Time, hook hookStamp, queued, force bool) bool {
	if force || sess.ID == selectedID || queued || len(sess.PendingInputs) > 0 || sample.capture.Err != nil ||
		sample.capture.At.IsZero() || sample.binding != p.paneBinding(sess) || sample.hook != hook {
		return true
	}
	p.mu.Lock()
	input, settled := p.operatorInputAt[sess.ID], p.settledAt[sess.ID]
	p.mu.Unlock()
	if input.After(sample.capture.At) || !settled.Before(sample.capture.At) && !settled.IsZero() {
		return true
	}
	// The first post-submit capture may precede the agent's redraw. Keep
	// sampling through the grace so that capture cannot hide the new turn.
	if !sess.OperatorAt.IsZero() && sample.capture.At.Before(sess.OperatorAt.Add(submissionStatusGrace)) {
		return true
	}
	if p.paneQuiet(sess, sample, now) {
		return false
	}
	return now.Sub(sample.capture.At) >= p.paneInterval(sess)
}

// quietCeiling is the longest a resting pane goes uncaptured on the strength
// of tmux saying nothing was written to it. It is a backstop, not a cadence:
// whatever a pass derives from a screen that has not changed is what it
// derived last time, so the only thing the recapture can catch is a reading
// of tmux's stamp this program got wrong.
const quietCeiling = time.Minute

// paneQuiet reports whether a resting pane has had no output since its last
// capture, so capturing it again would read the same screen and derive the
// same status.
//
// The capture is what made the board cost what it did. On a 209-pane box the
// pass read about 33 panes a second, most of them children -- which poll at
// the base interval whatever their status, so a parent waiting on one hears
// promptly -- sitting idle or finished with nothing new on screen.
//
// Only resting statuses qualify. A working pane's status moves with the
// clock as well as the screen: a region that stops changing ends the turn
// only after quietEndGrace, and that needs the passes in between. Idle,
// waiting, finished and errored are read off the screen alone, so an
// unchanged screen re-derives them unchanged. Everything else that can move
// a resting row without output -- a hook file, a queued message, operator
// input, the selection, a rebinding -- already makes the pane due above.
//
// The stamp is whole seconds, so output in the same second as the capture
// cannot be told from output just before it: the pane counts as quiet only
// when its newest output is in an earlier second than the capture started.
// A pane tmux gave no stamp for is never quiet.
func (p *poller) paneQuiet(sess store.Session, sample paneSample, now time.Time) bool {
	switch sess.Status {
	case status.Idle, status.Waiting, status.Finished, status.Errored:
	default:
		return false
	}
	activity, ok := p.paneActivity[sess.ID]
	if !ok || activity.IsZero() || sample.capture.At.IsZero() {
		return false
	}
	return activity.Unix() < sample.capture.At.Unix() && now.Sub(sample.capture.At) < quietCeiling
}

// usage is the sample's process tree as an extension reads it off a pass, or
// false when the tree has not been read.
func (s paneSample) usage() (extension.SessionUsage, bool) {
	if !s.proc.OK || s.procAt.IsZero() {
		return extension.SessionUsage{}, false
	}
	return extension.SessionUsage{RSSBytes: s.proc.RSS, CPUSeconds: s.proc.CPUSeconds, Procs: s.proc.Procs, At: s.procAt}, true
}

func sampledProc(previous paneSample, pid int, stat sysstat.ProcStat, now time.Time, ncpu int, memTotal uint64) sysstat.ProcStat {
	if !stat.OK {
		return stat
	}
	elapsed := now.Sub(previous.procAt).Seconds()
	if previous.pid == pid && previous.proc.OK && !previous.procAt.IsZero() && elapsed > 0.05 {
		delta := max(0, stat.CPUSeconds-previous.proc.CPUSeconds)
		stat.CPUPercent = sysstat.HostCPUFromDelta(delta, elapsed, ncpu)
	} else {
		stat.CPUPercent = sysstat.HostCPUPercent(stat.PCPU, ncpu)
	}
	stat.RamPercent = sysstat.HostRAMPercent(stat.RSS, memTotal)
	return stat
}
