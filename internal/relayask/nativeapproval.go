package relayask

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const OpenNativeApproval = "open approval "

type NativeApproval struct {
	Ref     string   `json:"ref" jsonschema:"approval reference bound to the session and the observed version; pass as approval_ref on the next read_session"`
	Action  string   `json:"action" jsonschema:"paste this into Gate Inbox Quick actions (Ctrl+K by default), then press Enter to focus the exact live dialog"`
	Screen  string   `json:"screen" jsonschema:"the drawn reason or command and every choice, with credentials scrubbed"`
	Choices []string `json:"choices" jsonschema:"every native choice in screen order"`
}

func (a NativeApproval) Instruction() string {
	return "Ask the operator to open Quick actions on the Gate Inbox board (Ctrl+K by default), paste " +
		fmt.Sprintf("`%s` and press Enter. Gate Inbox verifies the live version before focusing its Codex dialog. ", a.Action) +
		"Codex presents all the choices there. Follow up with read_session using approval_ref " + a.Ref + "."
}

type NativeOutcome struct {
	Ref      string `json:"ref"`
	State    string `json:"state" jsonschema:"live, answered, cleared, expired or unknown"`
	Evidence string `json:"evidence,omitempty"`
}

func NativeRef(sessionID, version string) string { return sessionID + "/" + version }

func ParseNativeRef(ref string) (sessionID, version string, ok bool) {
	sessionID, version, ok = strings.Cut(ref, "/")
	if !ok || len(version) != 32 || sessionID == "" || strings.ContainsAny(sessionID, " \t\r\n") {
		return "", "", false
	}
	_, err := hex.DecodeString(version)
	return sessionID, version, err == nil
}

// ApprovalScreen accepts any numbered live Codex permission prompt: the
// three-choice command and edit prompts as well as the four-choice MCP tool
// prompt. The board observes and opens all of them. A hook review screen is
// also classified as a permission screen, but has no choices or submit legend.
func ApprovalScreen(tool, pane string) (dialog.Screen, bool) {
	if tool != "codex" {
		return dialog.Screen{}, false
	}
	screen, ok := dialog.ReadCodexScreen(pane)
	if !ok || screen.Kind != dialog.ScreenPermission || len(screen.Choices) < 2 || screen.Cursor() < 0 {
		return dialog.Screen{}, false
	}
	legend := strings.ToLower(screen.Legend)
	return screen, strings.Contains(legend, "enter to submit") || strings.Contains(legend, "enter to confirm")
}

// NativeScreen is an approval only the operator can answer in place. Codex's
// own question tool offers at most three options, so a Codex parent can still
// relay a three-choice prompt to its user word for word; only a longer one is
// handed to the operator instead of answer_session.
func NativeScreen(tool, pane string) (dialog.Screen, bool) {
	screen, ok := ApprovalScreen(tool, pane)
	if !ok || len(screen.Choices) <= 3 {
		return dialog.Screen{}, false
	}
	return screen, true
}

func NativeScreenRef(sess store.Session, screen dialog.Screen) string {
	// Keep the case, command whitespace and option text. Reflow that changes
	// those lines invalidates this reference rather than weakening the match.
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%s",
		sess.LaunchTime().UTC(), sess.TmuxSocket, sess.TmuxPaneID, screen.Identity(), screen.Legend))
	return hex.EncodeToString(sum[:])
}

func approvalView(sessionID, version string, screen dialog.Screen) *NativeApproval {
	ref := NativeRef(sessionID, version)
	choices := screen.Labels()
	for i := range choices {
		choices[i] = logging.ScrubWrapped(choices[i])
	}
	return &NativeApproval{
		Ref: ref, Action: OpenNativeApproval + ref,
		Screen: logging.ScrubWrapped(screen.Text()), Choices: choices,
	}
}

// ObserveNative applies only a fresh, live-bottom capture. An unreadable
// redraw does not settle an outstanding version.
func ObserveNative(st *store.Store, sess store.Session, engine *status.Engine, pane string, at time.Time) (*NativeApproval, error) {
	if sess.Tool != "codex" || at.IsZero() || strings.TrimSpace(pane) == "" {
		return nil, nil
	}
	clean := ansi.Strip(pane)
	if engine.ViewportDisplaced(sess.Tool, clean) {
		return nil, nil
	}
	if screen, ok := ApprovalScreen(sess.Tool, clean); ok {
		version, err := st.ObserveNativeApproval(sess.ID, NativeScreenRef(sess, screen), "", at)
		if err != nil || version == "" {
			return nil, err
		}
		return approvalView(sess.ID, version, screen), nil
	}
	_, dialogUp := dialog.ReadCodexScreen(clean)
	_, questionUp := dialog.ParseCodexAsk(clean)
	if _, matched := engine.Match(sess.Tool, clean); !matched && !dialogUp && !questionUp {
		return nil, nil
	}
	_, err := st.ObserveNativeApproval(sess.ID, "", "a later live pane capture no longer showed this approval", at)
	return nil, err
}

func NativeResult(st *store.Store, sess store.Session, ref string, live *NativeApproval) (NativeOutcome, error) {
	result := NativeOutcome{Ref: ref, State: store.NativeApprovalUnknown, Evidence: "the reference does not match this session"}
	sessionID, version, ok := ParseNativeRef(ref)
	if !ok || sessionID != sess.ID {
		return result, nil
	}
	found, err := st.NativeApproval(sessionID, version)
	if err != nil {
		return result, err
	}
	result.State, result.Evidence = found.State, found.Evidence
	if result.State == store.NativeApprovalLive {
		switch {
		case live != nil && live.Ref == ref:
			result.Evidence = "the same version is on the live pane"
		case sess.Archived || sess.Status == status.Dead:
			result.State, result.Evidence = store.NativeApprovalExpired, "the session has ended"
		default:
			result.State, result.Evidence = store.NativeApprovalUnknown, "a fresh live capture could not verify this version"
		}
	}
	return result, nil
}
