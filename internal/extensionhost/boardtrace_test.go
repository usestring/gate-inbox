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
