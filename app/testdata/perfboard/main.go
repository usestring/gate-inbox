// The board the perf gate measures: this module's own build, plus one
// extension that reads the board the way the extensions an operator runs do.
//
// It imports only the public app and extension packages, so the same source
// builds against any tree of this module, older ones included. That is what
// lets the gate measure a base and a head build under the same load: the load
// lives here and in the test, never in the tree being measured.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/usestring/gate-inbox/app"
	"github.com/usestring/gate-inbox/extension"
)

// passLister is the shape of the per-pass reading an operator's extensions
// do, without their behaviour. On the board the December 2026 profiles
// measured, an extension supervising long-running work listed the whole board
// from OnPass three times a pass, and three more extensions listed it once
// each: the ~6 whole-board listings per pass those profiles found. Each
// listing here is the host's Board.List, read a page of 500 at a time as
// those extensions read it, so it costs what theirs do: the store read, the
// pane scan and a tmux call per adopted pane.
//
// It is off unless lists_per_pass is set, so the build without config is the
// plain board.
type passLister struct {
	perPass int
	page    int
}

type passListerSettings struct {
	ListsPerPass int `toml:"lists_per_pass"`
	Page         int `toml:"page"`
}

func (*passLister) Descriptor() extension.Descriptor {
	return extension.Descriptor{ID: "passlister", Version: "0.0.1"}
}

func (p *passLister) Configure(cfg extension.Config) error {
	s := passListerSettings{Page: 500}
	if err := cfg.Decode(&s); err != nil {
		return err
	}
	if s.ListsPerPass < 0 || s.Page < 1 {
		return fmt.Errorf("passlister: lists_per_pass must be >= 0 and page >= 1")
	}
	p.perPass, p.page = s.ListsPerPass, s.Page
	return nil
}

func (p *passLister) Enabled() bool { return p.perPass > 0 }

func (p *passLister) StartBoard(ctx context.Context, board extension.BoardHost) (func(), error) {
	log := board.Logger()
	unsubscribe := board.OnPass(func(extension.Pass) {
		for range p.perPass {
			if err := p.listAll(ctx, board); err != nil && ctx.Err() == nil {
				log.Info("passlister could not list the board", "error", err)
				return
			}
		}
	})
	return unsubscribe, nil
}

// listAll reads every page of the board-wide listing.
func (p *passLister) listAll(ctx context.Context, board extension.Board) error {
	filter := extension.SessionFilter{Limit: p.page}
	for {
		page, err := board.List(ctx, filter)
		if err != nil {
			return err
		}
		if page.Cursor == "" || page.Cursor == filter.After {
			return nil
		}
		filter.After = page.Cursor
	}
}

func main() {
	err := app.Run(context.Background(), os.Args[1:], app.Options{
		Extensions: []extension.Extension{&passLister{}},
		BuildInfo:  app.BuildInfo{Version: "0.0.0-perfgate"},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "perfboard:", err)
		os.Exit(app.ExitCode(err))
	}
}
