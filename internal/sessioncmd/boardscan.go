package sessioncmd

import (
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// boardScanAge is how long a pane listing answers the board's reads. Board
// extensions list the board and then read row after row of it, and each of
// those used to fork its own tmux listing: on an operator's board of sixty
// sessions that was eight list-panes a second, most of what the board
// forked. The board's own poll pass reads panes every two seconds, so a
// listing up to a second old is no staler than what the board itself shows.
const boardScanAge = time.Second

// boardScan is the last pane listing a board read took, shared by the reads
// that follow it. Only the board's reads use it (see openBoard): a command an
// agent or the operator runs keeps its own fresh listing.
//
// A listing is reused only while it is younger than boardScanAge, nothing
// this process has done since could have changed which panes exist (see
// tmux.PaneGeneration), and, for a whole-board list, it accounts for every
// row the store says is alive. The last condition catches the pane another
// process started after the listing was taken.
type boardScan struct {
	mu     sync.Mutex
	socket string
	scan   tmux.PaneScan
	at     time.Time
	gen    uint64
	ok     bool
}

// fresh is the kept listing when it may still answer for socket.
func (b *boardScan) fresh(socket string, now time.Time) (tmux.PaneScan, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ok || b.socket != socket || b.gen != tmux.PaneGeneration() || now.Sub(b.at) >= boardScanAge || now.Before(b.at) {
		return tmux.PaneScan{}, false
	}
	return b.scan, true
}

// take lists the panes afresh and keeps the listing. The generation is read
// before the listing, so a pane change racing the listing leaves the kept
// copy already stale rather than passing for current.
func (b *boardScan) take(driver *tmux.Driver, socket string) (tmux.PaneScan, error) {
	gen := tmux.PaneGeneration()
	at := time.Now()
	scan, err := driver.ScanPanesWithPaths()
	if err != nil {
		return tmux.PaneScan{}, err
	}
	b.mu.Lock()
	b.socket, b.scan, b.at, b.gen, b.ok = socket, scan, at, gen, true
	b.mu.Unlock()
	return scan, nil
}

// covers reports whether scan has an answer for every row that should have a
// pane: listed, or proven gone. A row it has never heard of is one started
// after it was taken.
func covers(scan tmux.PaneScan, rows []store.Session) bool {
	for _, sess := range rows {
		if sess.Status == status.Dead || sess.Status == status.Hibernating {
			continue
		}
		if _, listed := scan.PIDs[sess.ID]; listed {
			continue
		}
		if scan.Gone[sess.ID] {
			continue
		}
		return false
	}
	return true
}

// paneScan is the listing list reads every row's liveness and directory from.
func (r *runtime) paneScan(rows []store.Session) (tmux.PaneScan, error) {
	if r.boardScan == nil {
		return r.driver.ScanPanesWithPaths()
	}
	if scan, ok := r.boardScan.fresh(r.cfg.TmuxSocket, time.Now()); ok && covers(scan, rows) {
		return scan, nil
	}
	return r.boardScan.take(r.driver, r.cfg.TmuxSocket)
}

// livePaneDir is driver.LivePaneDir, answered from the board's kept listing
// when that has the pane. A pane the listing lacks -- an adopted one, whose
// directory the listing does not read, or one newer than it -- is asked of
// tmux as before.
func (r *runtime) livePaneDir(id string) (string, bool) {
	if r.boardScan != nil {
		scan, ok := r.boardScan.fresh(r.cfg.TmuxSocket, time.Now())
		if !ok {
			if taken, err := r.boardScan.take(r.driver, r.cfg.TmuxSocket); err == nil {
				scan, ok = taken, true
			}
		}
		if ok {
			if dir, listed := scan.Paths[id]; listed {
				if _, alive := scan.PIDs[id]; alive {
					return dir, true
				}
			}
		}
	}
	return r.driver.LivePaneDir(id)
}
