package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// skipTrustWindow bounds how long after a launch the board answers the
// startup workspace-trust dialog for a session launched with permissions
// skipped. The dialog is the CLI's first screen, so it is up within seconds;
// the window is generous for a loaded box, and exists so a trust question
// raised later -- or the dialog's words quoted in a transcript -- is never
// answered on the strength of the launch.
const skipTrustWindow = 5 * time.Minute

// skipTrustKeys is the keys that pick a skip-permissions session's
// skip_permissions_trust_option on the workspace-trust dialog its pane is
// holding, or nil when nothing should be sent.
//
// The operator's choice is what answers: only a row launched with
// SkipPermissions -- set by the operator, or inherited from the subtree they
// allowed it for, never by an agent's own say -- qualifies, and only on the
// startup dialog (not Claude Code's mid-session "new directory" one), within
// skipTrustWindow of the launch, with the option on screen by its exact label,
// and only for the directory the row was launched to work in: the dialog
// names its workspace, and one naming any other directory is left alone.
func skipTrustKeys(sess store.Session, tool config.Tool, pane string, capturedAt time.Time) []string {
	option := strings.TrimSpace(tool.SkipPermissionsTrustOption)
	if !sess.SkipPermissions || option == "" || tool.SkipPermissionsFlag == "" {
		return nil
	}
	launched := sess.LaunchTime()
	if capturedAt.Before(launched) || capturedAt.Sub(launched) > skipTrustWindow {
		return nil
	}
	screen, ok := dialog.ReadScreen(pane)
	if !ok || screen.Kind != dialog.ScreenWorkspaceTrust || screen.DirectoryTrust() || !namesWorkspace(screen, sess.Cwd) {
		return nil
	}
	want := screen.Choose(option)
	if want == 0 || dialog.Compact(screen.Choices[want-1].Label) != dialog.Compact(option) {
		return nil
	}
	return dialog.SelectKeys(screen.Cursor()+1, want)
}

// namesWorkspace reports whether the dialog names dir as the workspace it
// asks about: dir as written, resolved, or under ~ for the home directory,
// compared as Compact so a path the pane wrapped still matches. The path must
// be a whole line of the dialog, so a dialog about dir's parent or a sibling
// sharing its prefix does not count.
func namesWorkspace(screen dialog.Screen, dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	var forms []string
	for _, path := range []string{filepath.Clean(dir), resolvedDir(dir)} {
		forms = append(forms, dialog.Compact(path))
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if rest, ok := strings.CutPrefix(path, filepath.Clean(home)); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
				forms = append(forms, dialog.Compact("~"+rest))
			}
		}
	}
	// A wrapped path spans consecutive lines, so each run of lines is tried.
	lines := screen.Lines
	for i := range lines {
		joined := ""
		for j := i; j < len(lines) && j < i+4; j++ {
			joined += dialog.Compact(lines[j])
			if slices.Contains(forms, joined) {
				return true
			}
		}
	}
	return false
}

func resolvedDir(dir string) string {
	clean := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

// maybeAcceptSkipTrust answers the startup workspace-trust dialog for a
// session the operator launched with permissions skipped; see skipTrustKeys.
// answered reports that keys went out on this capture.
func (p *poller) maybeAcceptSkipTrust(sess store.Session, pane string, capturedAt time.Time) (answered bool, err error) {
	tool := p.tools[sess.Tool]
	keys := skipTrustKeys(sess, tool, pane, capturedAt)
	if len(keys) == 0 {
		return false, nil
	}
	// The pass's capture may already be stale: read the pane again and key
	// only when it still shows the same dialog, marker in the same place.
	fresh, err := p.tmux.CapturePane(sess.ID)
	if err != nil {
		return false, err
	}
	before, _ := dialog.ReadScreen(pane)
	now, _ := dialog.ReadScreen(fresh)
	if again := skipTrustKeys(sess, tool, fresh, time.Now()); !slices.Equal(again, keys) ||
		now.Identity() != before.Identity() || now.Cursor() != before.Cursor() {
		return false, nil
	}
	if err := p.tmux.SendKeys(sess.ID, keys...); err != nil {
		return false, fmt.Errorf("answer the workspace-trust dialog for %s: %w", sess.Name, err)
	}
	logging.Info("answered the workspace-trust dialog of a skip-permissions session", "session", sess.ID, "tool", sess.Tool)
	return true, nil
}
