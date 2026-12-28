package launchpace

import (
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
)

// The one-minute load average trails a burst by tens of seconds: launches
// started a few seconds apart have all begun before it moves, and it keeps
// counting them for a minute after they settle. What the host is doing now
// is in how busy its CPUs have been over the last few seconds, so that is
// what decides whether the pacer may go faster than its default.

// Room is the host's headroom for launches as last sampled.
type Room struct {
	// Known says the CPU sample was taken.
	Known bool
	// Busy is the share of CPU time spent on work over the sample, 0 to 1.
	Busy float64
	// Memory says macOS reports memory pressure.
	Memory bool
}

// OK says the host has room for launches at the roomy pace: its CPUs were
// mostly idle over the sample and memory is not short.
func (r Room) OK() bool { return r.Known && !r.Memory && r.Busy < RoomBusyBelow }

// RoomBusyBelow is the CPU share in use under which the host has room. A
// launch's startup takes about a core for a few seconds, so at half busy a
// handful more still leaves the machine short of saturated, and a single
// sample above it puts the pacer back on its default pace.
const RoomBusyBelow = 0.5

const (
	// roomFresh is how long one sample answers for. Every process that
	// relaunches asks the pacer every couple of seconds while it waits, so
	// this keeps the cost to a few CPU-time reads a second at most, and is
	// short enough that a host filling up is seen within one more launch.
	roomFresh = 3 * time.Second
	// roomSample is the window measured when there is no recent reading to
	// measure from.
	roomSample = 250 * time.Millisecond
	// roomBaseMax is the oldest reading a sample is measured from; an older
	// one would average away the burst it is there to see.
	roomBaseMax = 15 * time.Second
)

type cpuTimes struct{ busy, total float64 }

// cpuSampler measures how busy the host's CPUs have been since its last
// reading, and caches the answer for roomFresh.
type cpuSampler struct {
	mu     sync.Mutex
	times  func() (cpuTimes, bool)
	memory func() bool
	now    func() time.Time
	sleep  func(time.Duration)

	base   cpuTimes
	baseAt time.Time
	last   Room
	lastAt time.Time
}

func (s *cpuSampler) room() Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if !s.lastAt.IsZero() && !now.Before(s.lastAt) && now.Sub(s.lastAt) < roomFresh {
		return s.last
	}
	cur, ok := s.times()
	if !ok {
		s.baseAt = time.Time{}
		return Room{Memory: s.memory()}
	}
	if s.baseAt.IsZero() || now.Before(s.baseAt) || now.Sub(s.baseAt) > roomBaseMax || now.Sub(s.baseAt) < roomSample {
		s.base, s.baseAt = cur, now
		s.sleep(roomSample)
		if cur, ok = s.times(); !ok {
			s.baseAt = time.Time{}
			return Room{Memory: s.memory()}
		}
		now = s.now()
	}
	room := Room{Memory: s.memory()}
	if total := cur.total - s.base.total; total > 0 {
		room.Known = true
		room.Busy = min(max((cur.busy-s.base.busy)/total, 0), 1)
	}
	s.base, s.baseAt = cur, now
	s.last, s.lastAt = room, now
	return room
}

func hostCPUTimes() (cpuTimes, bool) {
	stats, err := cpu.Times(false)
	if err != nil || len(stats) == 0 {
		return cpuTimes{}, false
	}
	t := stats[0]
	total := t.Total()
	return cpuTimes{busy: total - t.Idle - t.Iowait, total: total}, true
}

var hostSampler = &cpuSampler{
	times:  hostCPUTimes,
	memory: hostMemoryPressure,
	now:    time.Now,
	sleep:  time.Sleep,
}

// hostRoom is the host's headroom, sampled at most every roomFresh across
// every pacer in the process.
func hostRoom() Room { return hostSampler.room() }
