package extensionhost

import (
	"context"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/tracetest"
)

// An extension listing the board through the BoardHost it was lent is one
// sessioncmd.board.list span, named as it has always been, that succeeds.
func TestAnExtensionsBoardListIsOneSpan(t *testing.T) {
	configDir, cmds := workBoard(t)
	events := NewEvents(NewBoard(configDir, cmds), nil)
	host, release := events.For("charters")
	defer release()

	read := tracetest.Capture(t)
	list, err := host.List(context.Background(), extension.SessionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	recorded := read()

	if len(list.Sessions) != 1 || list.Sessions[0].ID != "cafe0001" {
		t.Fatalf("listed %+v, want the one stored session", list.Sessions)
	}
	span := tracetest.One(t, recorded, "sessioncmd.board.list")
	if span.Failed {
		t.Error("the list succeeded, so its span must not carry a failure")
	}
}

// board.list is the board's largest cost, and its callers are the extensions
// listing it on every pass. The span has to say which one asked, under the
// key the extension's own spans use, and how many rows the list read; a list
// no extension asked for names none rather than a blank one.
func TestABoardListNamesTheExtensionThatAskedForIt(t *testing.T) {
	configDir, cmds := workBoard(t)
	board := NewBoard(configDir, cmds)
	events := NewEvents(board, nil)
	host, release := events.For("charters")
	defer release()

	read := tracetest.Capture(t)
	if _, err := host.List(context.Background(), extension.SessionFilter{}); err != nil {
		t.Fatal(err)
	}
	if _, err := board.List(context.Background(), extension.SessionFilter{}); err != nil {
		t.Fatal(err)
	}
	lists := tracetest.Named(read(), "sessioncmd.board.list")

	if len(lists) != 2 {
		t.Fatalf("recorded %d board lists, want 2", len(lists))
	}
	if got := lists[0].Attr("extension"); got != "charters" {
		t.Errorf("extension = %v, want charters", got)
	}
	if got := lists[0].Attr("sessions"); got != int64(1) {
		t.Errorf("sessions = %v, want the one row returned", got)
	}
	if got := lists[1].Attr("extension"); got != nil {
		t.Errorf("a list no extension asked for names %v", got)
	}
}

// A session-side extension lists through the Host it was lent, as its
// session; that list names the extension too.
func TestASessionListNamesTheExtensionItWasLentTo(t *testing.T) {
	configDir, cmds := workBoard(t)
	host := New(configDir, "cafe0001", cmds).ForExtension("pages")

	read := tracetest.Capture(t)
	if _, err := host.Sessions().List(context.Background(), extension.SessionFilter{}); err != nil {
		t.Fatal(err)
	}
	span := tracetest.One(t, read(), "sessioncmd.list")
	if got := span.Attr("extension"); got != "pages" {
		t.Errorf("extension = %v, want pages", got)
	}
}
