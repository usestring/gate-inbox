package launchpace

import (
	"errors"
	"testing"
	"time"
)

// withRoom makes p sample a host whose headroom is whatever *room holds.
func withRoom(p *Pacer, room *Room) { p.room = func() Room { return *room } }

// With room, four launches go a second apart without waiting for each
// other to settle; once the CPUs fill, the next look holds the next launch
// to the default pace and says the host is busy.
func TestRoomyHostTakesSeveralLaunchesThenBacksOffWhenCPUFills(t *testing.T) {
	p, h := newPaced(t, Limits{})
	room := Room{Known: true, Busy: 0.2}
	withRoom(p, &room)
	for i, id := range []string{"a", "b", "c", "d"} {
		if _, _, err := p.Try(id); err != nil {
			t.Fatalf("launch %d with room: %v", i+1, err)
		}
		h.now = h.now.Add(time.Second)
	}
	_, _, hold, err := p.try("e", p.limits.MaxInFlight, p.limits.RoomInFlight, false)
	if !errors.Is(err, ErrBusy) || hold.Reason != HoldStarting || hold.InFlight != 4 || hold.Limit != 4 {
		t.Fatalf("fifth launch with four starting = %v, %+v; want held for the four starting", err, hold)
	}

	h.rested["a"], h.rested["b"], h.rested["c"], h.rested["d"] = true, true, true, true
	room = Room{Known: true, Busy: 0.9}
	_, wait, hold, err := p.try("e", p.limits.MaxInFlight, p.limits.RoomInFlight, false)
	if !errors.Is(err, ErrBusy) || hold.Reason != HoldBusy || hold.Limit != 1 {
		t.Fatalf("launch on a busy host = %v, %+v; want held for the busy host", err, hold)
	}
	// The last launch was a second ago: the default gap leaves four more.
	if wait != 4*time.Second || !hold.Until.Equal(h.now.Add(4*time.Second)) {
		t.Fatalf("busy host wait = %v until %v, want the default 5s gap's last 4s", wait, hold.Until)
	}
}

// Without room the pace is today's: one in flight, five seconds apart,
// whether the host was not sampled, was busy, or is short of memory.
func TestNoRoomKeepsTheDefaultPace(t *testing.T) {
	for name, room := range map[string]*Room{
		"not sampled": nil,
		"busy":        {Known: true, Busy: 0.6},
		"memory":      {Known: true, Busy: 0.1, Memory: true},
		"unknown CPU": {Busy: 0},
	} {
		t.Run(name, func(t *testing.T) {
			p, h := newPaced(t, Limits{})
			if room != nil {
				withRoom(p, room)
			}
			if _, _, err := p.Try("a"); err != nil {
				t.Fatalf("first launch: %v", err)
			}
			h.now = h.now.Add(6 * time.Second)
			if _, _, err := p.Try("b"); !errors.Is(err, ErrBusy) {
				t.Fatalf("second launch while the first starts = %v; want one at a time", err)
			}
			h.rested["a"] = true
			if _, _, err := p.Try("b"); err != nil {
				t.Fatalf("second launch once the first rests: %v", err)
			}
			h.rested["b"] = true
			h.now = h.now.Add(2 * time.Second)
			if _, wait, err := p.Try("c"); !errors.Is(err, ErrBusy) || wait != 3*time.Second {
				t.Fatalf("third launch 2s after the second = %v, wait %v; want the 5s gap", err, wait)
			}
		})
	}
}

// A max_in_flight or min_gap the operator set holds with room as without.
func TestConfiguredLimitsWinOverRoom(t *testing.T) {
	p, h := newPaced(t, Limits{MaxInFlight: 2, MinGap: 3 * time.Second})
	withRoom(p, &Room{Known: true, Busy: 0})
	if p.limits.RoomInFlight != 2 || p.limits.RoomGap != 3*time.Second {
		t.Fatalf("room limits = %d, %v; want the configured 2 and 3s", p.limits.RoomInFlight, p.limits.RoomGap)
	}
	if _, _, err := p.Try("a"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Second)
	if _, wait, err := p.Try("b"); !errors.Is(err, ErrBusy) || wait != 2*time.Second {
		t.Fatalf("second launch 1s later = %v, wait %v; want the configured 3s gap", err, wait)
	}
	h.now = h.now.Add(2 * time.Second)
	if _, _, err := p.Try("b"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(3 * time.Second)
	if _, _, err := p.Try("c"); !errors.Is(err, ErrBusy) {
		t.Fatalf("third launch with two starting = %v; want the configured two in flight", err)
	}
}

// WaitWatch says why each look did not admit the launch.
func TestWaitWatchReportsEachHold(t *testing.T) {
	p, h := newPaced(t, Limits{})
	if _, _, err := p.Try("a"); err != nil {
		t.Fatal(err)
	}
	h.rested["a"] = true
	gapEnds := h.now.Add(DefaultMinGap)
	var holds []Hold
	if _, err := p.WaitWatch(t.Context(), "b", func(hold Hold) { holds = append(holds, hold) }); err != nil {
		t.Fatal(err)
	}
	if len(holds) == 0 || holds[0].Reason != HoldGap || !holds[0].Until.Equal(gapEnds) {
		t.Fatalf("holds = %+v; want the gap, ending at %v", holds, gapEnds)
	}
}

// The sampler measures from its last reading, takes a short sample when it
// has none fresh enough, and answers from its cache in between.
func TestCPUSamplerMeasuresAndCaches(t *testing.T) {
	clock := time.Date(2026, 12, 28, 2, 38, 0, 0, time.UTC)
	reads, slept := 0, time.Duration(0)
	busy, total := 0.0, 0.0
	s := &cpuSampler{
		times: func() (cpuTimes, bool) {
			reads++
			return cpuTimes{busy: busy, total: total}, true
		},
		memory: func() bool { return false },
		now:    func() time.Time { return clock },
		sleep: func(d time.Duration) {
			slept += d
			clock = clock.Add(d)
			busy, total = busy+0.25, total+1 // a quarter busy over the sample
		},
	}
	if r := s.room(); !r.Known || r.Busy != 0.25 || !r.OK() || slept != roomSample || reads != 2 {
		t.Fatalf("first sample = %+v after %v and %d reads; want a short sample at 25%% busy", r, slept, reads)
	}
	clock = clock.Add(time.Second)
	if s.room(); reads != 2 {
		t.Fatalf("a look within %v read the CPU again", roomFresh)
	}
	// Five seconds at 80% busy since the last reading: no new sample needed.
	clock = clock.Add(4 * time.Second)
	busy, total = busy+4, total+5
	if r := s.room(); r.Busy != 0.8 || r.OK() || slept != roomSample || reads != 3 {
		t.Fatalf("later look = %+v after %v slept and %d reads; want 80%% busy from the last reading", r, slept, reads)
	}
}
