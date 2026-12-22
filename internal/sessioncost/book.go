package sessioncost

// Target is one session's transcript.
type Target struct {
	// Key is the board's session id.
	Key    string
	Format string
	Path   string
}

// Book keeps a ledger per session on the board. It is not safe for
// concurrent use: one goroutine refreshes it and hands out copies.
type Book struct {
	ledgers map[string]*Ledger
	// start rotates where a pass begins, so a cold transcript that spends a
	// pass's whole budget does not hold the same sessions back every time.
	start int
}

func NewBook() *Book { return &Book{ledgers: map[string]*Ledger{}} }

// Refresh catches every target up, reading about budget bytes in all. A
// session no longer among the targets is dropped. done is false while some
// transcript still has bytes unread; changed says some spend moved.
func (b *Book) Refresh(targets []Target, budget int64) (changed, done bool) {
	want := make(map[string]bool, len(targets))
	for _, t := range targets {
		if Readable(t.Format) && t.Path != "" {
			want[t.Key] = true
		}
	}
	for key := range b.ledgers {
		if !want[key] {
			delete(b.ledgers, key)
			changed = true
		}
	}
	done = true
	if len(targets) == 0 {
		return changed, done
	}
	b.start = (b.start + 1) % len(targets)
	for i := range targets {
		t := targets[(b.start+i)%len(targets)]
		if !want[t.Key] {
			continue
		}
		l := b.ledgers[t.Key]
		// A row whose conversation moved to another transcript (a /clear, a
		// switched tool) is counted from that transcript.
		if l == nil || l.Path() != t.Path || l.format != t.Format {
			l = NewLedger(t.Format, t.Path)
			b.ledgers[t.Key] = l
			changed = true
		}
		if budget <= 0 {
			done = false
			continue
		}
		n, moved, finished, _ := l.Read(budget)
		budget -= n
		changed = changed || moved
		done = done && finished
	}
	return changed, done
}

// Spends is every session's spend, keyed by session id. Sessions with nothing
// read yet are left out.
func (b *Book) Spends() map[string]Spend {
	out := make(map[string]Spend, len(b.ledgers))
	for key, l := range b.ledgers {
		if s := l.Spend(); s.Known {
			out[key] = s
		}
	}
	return out
}
