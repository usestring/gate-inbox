package tmux

import "sync"

// SessionSet answers Exists for many sessions off one listing of the
// manager's server, where asking Exists of each costs a has-session fork.
//
// The child sweep asks it of every candidate on every poll pass, and a
// candidate that is held -- a dead row whose pane is still up, a finished
// child with a shell left running -- is asked again on the next pass, and
// the one after. On a board that keeps many of them that was a steady run of
// forks, most of them failing, to a server shared with every pane on it.
//
// The listing is one moment's answer, taken when the first question needs
// it, so a caller keeps a set for one sweep rather than across them. A set
// nobody asks costs nothing.
//
// An adopted session is still asked on its own: it is a pane on a server of
// its own, which this listing does not cover. A listing that fails for any
// reason other than an empty or absent server falls back to asking each
// session, which is what Exists did before.
type SessionSet struct {
	d     *Driver
	once  sync.Once
	names map[string]bool
	err   error
}

// SessionSet returns a set over the manager's server, read on first use.
func (d *Driver) SessionSet() *SessionSet {
	return &SessionSet{d: d}
}

// Exists is Driver.Exists, answered from the set's listing.
//
// It matches the session's name exactly. has-session also takes a name that
// is the prefix of exactly one session, so it could call a session that had
// gone alive on the strength of another whose name began with its own. The
// ids the manager makes are eight characters, so the two agree on its names.
func (s *SessionSet) Exists(id string) bool {
	if _, adopted := s.d.AdoptedTarget(id); adopted {
		return s.d.Exists(id)
	}
	s.once.Do(func() {
		names, err := s.d.managedSessions()
		s.err = err
		s.names = make(map[string]bool, len(names))
		for _, name := range names {
			s.names[name] = true
		}
	})
	if s.err != nil {
		return s.d.Exists(id)
	}
	return s.names[sessionName(id)]
}
