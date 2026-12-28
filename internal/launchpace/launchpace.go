// Package launchpace spaces out the relaunches of agent sessions that are
// already on the board: an account switch, a stale-sandbox restart, a
// revive. Every launch runs the CLI's startup hooks, its MCP servers and a
// transcript read before it reaches its prompt, so a burst of them on a
// busy machine overlaps into a pile-up. On 2026-10-20 a manager restart
// re-routed 50 sessions about one every seven seconds, and the host's
// load average climbed from an already-saturated level to 120 on 8 cores
// with a run queue of 489.
//
// By default the pacer admits one launch at a time (Limits.MaxInFlight), holds the
// next until the last has settled at its prompt or Limits.Settle has passed,
// and keeps a gap between starts that stretches with the host's load. Its
// state is a small file under the config directory, locked while it is read
// and written, so the board, the CLI and every session's MCP server share
// one queue.
//
// While the host has room -- its CPUs mostly idle over the last few seconds
// and memory not short (see Room) -- the pacer goes faster: up to
// Limits.RoomInFlight launches at once, Limits.RoomGap apart. Each look
// samples afresh within a few seconds, so once launches fill the CPUs the
// next look is back on the default pace. A max_in_flight or min_gap the
// operator set is kept with or without room. Room is judged in each process
// and never written to the shared file, whose format is unchanged.
//
// A session its account's limit has already cut off can run nothing until
// it moves, so its move goes ahead (TryAhead): while one is waiting no
// routine relaunch is admitted, and it may start beside one launch still
// in flight, up to AheadInFlight. On 2026-11-05 a backlog of spent
// sessions moved about one a minute behind routine near-limit sheds.
package launchpace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// FileName is the pacer's state file under the config directory.
const FileName = "relaunches.json"

// Defaults, used where Limits leaves a field zero.
const (
	DefaultMaxInFlight = 1
	DefaultMinGap      = 5 * time.Second
	DefaultMaxGap      = time.Minute
	DefaultSettle      = 90 * time.Second
	// DefaultLoadPerCPU is the one-minute load average per CPU the minimum
	// gap is set for. Above it the gap grows in proportion, up to MaxGap:
	// at 16 on 8 cores it is 5s, at 64 it is 20s, at 120 it is 37.5s, and
	// from 192 it is a minute.
	DefaultLoadPerCPU = 2.0
	// DefaultAheadInFlight is how many launches may be unsettled when one
	// going ahead is admitted.
	DefaultAheadInFlight = 2
	// DefaultRoomInFlight and DefaultRoomGap are the pace while the host
	// has room, where the config leaves max_in_flight and min_gap unset.
	DefaultRoomInFlight = 4
	DefaultRoomGap      = time.Second
)

// aheadHold is how long a refused TryAhead holds routine launches back: a
// caller that does not wait looks again within a minute, and one that
// stopped looking must not stall the queue for longer than this.
const aheadHold = 3 * time.Minute

// pollEvery bounds one wait between checks, so a launch settling early is
// seen soon after it does.
const pollEvery = 2 * time.Second

// ErrBusy is Try's answer when a launch may not start yet.
var ErrBusy = errors.New("another session is relaunching; this one waits its turn")

// ErrMemoryPressure leaves the running session intact so the caller can retry
// after the host recovers instead of adding another CLI startup under pressure.
var ErrMemoryPressure = errors.New("macOS is under memory pressure; free memory before retrying this relaunch")

// Limits is how launches are paced. A zero field takes its default.
type Limits struct {
	// MaxInFlight is how many launches may be unsettled at once.
	MaxInFlight int
	// MinGap is the least time between two launches starting.
	MinGap time.Duration
	// MaxGap is the most the gap stretches to on a loaded host.
	MaxGap time.Duration
	// Settle is how long a launch is waited on to reach its prompt before
	// the next is let go anyway.
	Settle time.Duration
	// LoadPerCPU is the load average per CPU above which the gap stretches.
	LoadPerCPU float64
	// AheadInFlight is how many launches may be unsettled when one going
	// ahead is admitted; never fewer than MaxInFlight.
	AheadInFlight int
	// RoomInFlight is MaxInFlight while the host has room. Left zero it is
	// MaxInFlight when that was set, else DefaultRoomInFlight.
	RoomInFlight int
	// RoomGap is MinGap while the host has room. Left zero it is MinGap
	// when that was set, else DefaultRoomGap.
	RoomGap time.Duration
}

func (l Limits) withDefaults() Limits {
	// An explicit limit holds with or without room, so these are read
	// before the defaults fill the fields they copy.
	if l.RoomInFlight <= 0 {
		l.RoomInFlight = DefaultRoomInFlight
		if l.MaxInFlight > 0 {
			l.RoomInFlight = l.MaxInFlight
		}
	}
	if l.RoomGap <= 0 {
		l.RoomGap = DefaultRoomGap
		if l.MinGap > 0 {
			l.RoomGap = l.MinGap
		}
	}
	if l.MaxInFlight <= 0 {
		l.MaxInFlight = DefaultMaxInFlight
	}
	if l.MinGap <= 0 {
		l.MinGap = DefaultMinGap
	}
	if l.MaxGap <= 0 {
		l.MaxGap = DefaultMaxGap
	}
	l.MaxGap = max(l.MaxGap, l.MinGap)
	if l.Settle <= 0 {
		l.Settle = DefaultSettle
	}
	if l.LoadPerCPU <= 0 {
		l.LoadPerCPU = DefaultLoadPerCPU
	}
	if l.AheadInFlight <= 0 {
		l.AheadInFlight = DefaultAheadInFlight
	}
	l.AheadInFlight = max(l.AheadInFlight, l.MaxInFlight)
	l.RoomInFlight = max(l.RoomInFlight, l.MaxInFlight)
	l.RoomGap = min(l.RoomGap, l.MinGap)
	return l
}

// Gap is the time between two launch starts at a load average per CPU of
// load: MinGap up to LoadPerCPU, then in proportion to it, at most MaxGap.
func (l Limits) Gap(load float64) time.Duration {
	return l.gap(load, false)
}

// gap is Gap, from RoomGap rather than MinGap while the host has room.
func (l Limits) gap(load float64, room bool) time.Duration {
	l = l.withDefaults()
	least := l.MinGap
	if room {
		least = l.RoomGap
	}
	if load <= l.LoadPerCPU {
		return least
	}
	return min(time.Duration(float64(least)*load/l.LoadPerCPU), l.MaxGap)
}

// HoldReason is why a launch is not admitted yet.
type HoldReason int

const (
	// HoldGap is the least time between two launch starts.
	HoldGap HoldReason = iota
	// HoldBusy is a gap stretched, or the roomy pace withheld, because the
	// host's CPUs or memory are busy.
	HoldBusy
	// HoldStarting is launches still on their way to their prompts.
	HoldStarting
	// HoldAhead is a launch going ahead of the routine ones.
	HoldAhead
)

// Hold is why a launch was not admitted on its last look, and the earliest
// it could be: the end of the gap, or for HoldStarting the time the oldest
// launch in flight stops being waited on even if it never settles.
type Hold struct {
	Reason   HoldReason
	Until    time.Time
	InFlight int
	Limit    int
	// Room is the host's headroom on that look; Known is false where the
	// pacer does not sample it.
	Room Room
}

// Settled says whether the session launched at since has come to rest. It
// is asked only of launches still in flight. A nil Settled lets a launch go
// only once Limits.Settle has passed.
type Settled func(id string, since time.Time) bool

// Pacer admits relaunches one slot at a time.
type Pacer struct {
	path    string
	limits  Limits
	settled Settled
	// now, sleep and load are the clock, the wait and the host's one-minute
	// load average per CPU; tests replace them.
	now                 func() time.Time
	sleep               func(ctx context.Context, d time.Duration) error
	load                func() (float64, bool)
	underMemoryPressure func() bool
	// room is the host's headroom (hostRoom), or nil to keep the default
	// pace throughout. It is asked before the queue's lock is taken, since
	// a fresh sample can take a quarter of a second.
	room func() Room
}

// New is the pacer whose state lives in dir.
func New(dir string, limits Limits, settled Settled) *Pacer {
	return &Pacer{
		path:    filepath.Join(dir, FileName),
		limits:  limits.withDefaults(),
		settled: settled,
		now:     time.Now,
		sleep:   sleepCtx,
		load:    hostLoad,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// launch is one admitted launch still waited on.
type launch struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

type state struct {
	// Last is when the newest launch was admitted.
	Last     time.Time `json:"last"`
	InFlight []launch  `json:"in_flight"`
	// Ahead is launches refused by TryAhead and still asking, each held
	// back no longer than aheadHold.
	Ahead []launch `json:"ahead,omitempty"`
}

// Slot is an admitted launch. Cancel gives it back when the launch did not
// happen, so the next is not held for one that never started.
type Slot struct {
	p  *Pacer
	id string
	at time.Time
}

// Cancel drops the slot from the queue. A zero Slot ignores it.
func (s Slot) Cancel() {
	if s.p == nil {
		return
	}
	_ = s.p.update(func(st *state) {
		for i, l := range st.InFlight {
			if l.ID == s.id && l.At.Equal(s.at) {
				st.InFlight = append(st.InFlight[:i], st.InFlight[i+1:]...)
				break
			}
		}
	})
}

// Try admits a launch of id now, or says ErrBusy or ErrMemoryPressure and
// how long until the next look is worth making.
func (p *Pacer) Try(id string) (Slot, time.Duration, error) {
	slot, wait, _, err := p.try(id, p.limits.MaxInFlight, p.limits.RoomInFlight, false)
	return slot, wait, err
}

// TryAhead is Try for a launch that goes ahead of the rest: one whose
// session can run nothing where it is. It is admitted while fewer than
// AheadInFlight launches are unsettled, and while it is refused no Try is
// admitted, for up to aheadHold after its last look.
func (p *Pacer) TryAhead(id string) (Slot, time.Duration, error) {
	slot, wait, _, err := p.try(id, p.limits.AheadInFlight, max(p.limits.AheadInFlight, p.limits.RoomInFlight), true)
	return slot, wait, err
}

// TryWarm lets a bounded triage lookahead fill while earlier launches are
// still starting. It shares the launch gap and yields to queued priority moves.
func (p *Pacer) TryWarm(id string, limit int) (Slot, time.Duration, error) {
	slot, wait, _, err := p.try(id, limit, limit, false)
	return slot, wait, err
}

// try admits id while fewer than limit launches are unsettled, or roomLimit
// while the host has room, and otherwise says why not in a Hold.
func (p *Pacer) try(id string, limit, roomLimit int, ahead bool) (Slot, time.Duration, Hold, error) {
	if p.underMemoryPressure != nil && p.underMemoryPressure() {
		return Slot{}, pollEvery, Hold{}, ErrMemoryPressure
	}
	var room Room
	if p.room != nil {
		room = p.room()
	}
	roomy := room.OK()
	if roomy {
		limit = max(limit, roomLimit)
	}
	var (
		slot Slot
		wait time.Duration
		hold = Hold{Limit: limit, Room: room}
	)
	err := p.update(func(st *state) {
		now := p.now()
		kept := st.InFlight[:0]
		for _, l := range st.InFlight {
			if l.ID == id || now.Sub(l.At) >= p.limits.Settle || now.Before(l.At) || p.settled != nil && p.settled(l.ID, l.At) {
				continue
			}
			kept = append(kept, l)
		}
		st.InFlight = kept
		hold.InFlight = len(kept)
		waiting := st.Ahead[:0]
		for _, l := range st.Ahead {
			if l.ID == id || now.Sub(l.At) >= aheadHold || now.Before(l.At) {
				continue
			}
			waiting = append(waiting, l)
		}
		st.Ahead = waiting
		load, ok := p.load()
		if !ok {
			load = 0
		}
		gap := p.limits.gap(load, roomy)
		gapLeft := time.Duration(0)
		if !st.Last.IsZero() && !now.Before(st.Last) {
			gapLeft = st.Last.Add(gap).Sub(now)
		}
		switch {
		case !ahead && len(st.Ahead) > 0:
			wait = pollEvery
			hold.Reason, hold.Until = HoldAhead, now.Add(max(wait, gapLeft))
		case len(st.InFlight) >= limit:
			wait = pollEvery
			free := p.limits.Settle
			for _, l := range st.InFlight {
				left := max(l.At.Add(p.limits.Settle).Sub(now), time.Millisecond)
				wait = min(wait, left)
				free = min(free, left)
			}
			wait = max(wait, gapLeft)
			hold.Reason, hold.Until = HoldStarting, now.Add(max(free, gapLeft))
		case gapLeft > 0:
			wait = gapLeft
			hold.Reason, hold.Until = HoldGap, now.Add(gapLeft)
			// The gap is longer than the least it could be only because
			// the host is busy: the load stretched it, or a sample found no
			// room for the roomy pace.
			if gap > p.limits.gap(0, roomy) || room.Known && !roomy && p.limits.RoomGap < p.limits.MinGap {
				hold.Reason = HoldBusy
			}
		default:
			st.Last = now
			st.InFlight = append(st.InFlight, launch{ID: id, At: now})
			slot = Slot{p: p, id: id, at: now}
		}
		if ahead && slot.p == nil {
			st.Ahead = append(st.Ahead, launch{ID: id, At: now})
		}
	})
	if err != nil {
		// The queue file cannot be read or written: pacing fails open, since
		// refusing every relaunch would be worse than an unpaced one.
		return Slot{}, 0, Hold{}, nil
	}
	if slot.p == nil {
		return Slot{}, wait, hold, ErrBusy
	}
	return slot, 0, Hold{}, nil
}

// Record enters a launch of id that has already started without waiting --
// one the operator asked for on the board, whose screen cannot block -- so
// the paced launches behind it wait on it all the same.
func (p *Pacer) Record(id string) {
	_ = p.update(func(st *state) {
		now := p.now()
		st.Last = now
		st.InFlight = append(st.InFlight, launch{ID: id, At: now})
	})
}

// Wait admits a launch of id once the queue lets it. Memory pressure returns
// immediately: callers may be waiting with no deadline while the old agent runs.
func (p *Pacer) Wait(ctx context.Context, id string) (Slot, error) {
	return p.WaitWatch(ctx, id, nil)
}

// WaitWatch is Wait, handing watch the reason for each look that did not
// admit the launch, so a caller can show what it is waiting on.
func (p *Pacer) WaitWatch(ctx context.Context, id string, watch func(Hold)) (Slot, error) {
	for {
		slot, wait, hold, err := p.try(id, p.limits.MaxInFlight, p.limits.RoomInFlight, false)
		if !errors.Is(err, ErrBusy) {
			return slot, err
		}
		if watch != nil {
			watch(hold)
		}
		if err := p.sleep(ctx, min(wait, pollEvery)); err != nil {
			return Slot{}, err
		}
	}
}

// update rewrites the state file under its lock.
func (p *Pacer) update(fn func(*state)) error {
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(p.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	var st state
	if raw, err := os.ReadFile(p.path); err == nil {
		// A broken file is an empty queue: the worst it costs is one
		// launch that was not waited for.
		_ = json.Unmarshal(raw, &st)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fn(&st)
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.path); err != nil {
		return fmt.Errorf("relaunch queue: %w", err)
	}
	return nil
}
