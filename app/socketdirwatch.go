package app

import (
	"os"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

// socketDirCheckEvery is how often a board started under a TMUX_TMPDIR
// checks that the directory is still there.
const socketDirCheckEvery = 5 * time.Second

// watchSocketDir calls gone once, with tmuxguard.SocketDirErr's error, when
// the TMUX_TMPDIR this board started under stops resolving. The driver
// already refuses every tmux call from then on; this ends a board that would
// otherwise sit refused forever, holding its lock and polling nothing. A
// board started with no TMUX_TMPDIR has nothing to watch.
func watchSocketDir(every time.Duration, gone func(error)) (stop func()) {
	if os.Getenv("TMUX_TMPDIR") == "" {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := tmuxguard.SocketDirErr(); err != nil {
					gone(err)
					return
				}
			}
		}
	}()
	return sync.OnceFunc(func() { close(done) })
}
