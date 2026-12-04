package tmux

import "testing"

func TestPaneVerbsAreFoundWhereverACommandListPutsThem(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"-L", "s", "set-environment", "-g", "X", ";", "new-session", "-d"}, true},
		{[]string{"-L", "s", "if-shell", "-F", "-t", "=gi_a:", "#{c}", "kill-session -t =gi_a", `if-shell -F "c" "kill-window -t @1 ; rename-session -t =gi_a x"`}, true},
		{[]string{"-L", "s", "capture-pane", "-p", "-t", "gi_a"}, false},
		{[]string{"-L", "s", "send-keys", "-t", "gi_a", "list the sessions"}, false},
	} {
		before := PaneGeneration()
		notePaneArgs(tc.args)
		if moved := PaneGeneration() != before; moved != tc.want {
			t.Errorf("%q moved the generation = %v, want %v", tc.args, moved, tc.want)
		}
	}
	before := PaneGeneration()
	notePaneCommand("kill-pane -t %3")
	if PaneGeneration() == before {
		t.Errorf("a kill-pane over a control client left the generation alone")
	}
}
