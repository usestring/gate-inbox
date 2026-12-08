package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestFocusTypingVisibleEndToEnd(t *testing.T) {
	for _, tool := range []string{"claude", "codex", "opencode"} {
		for _, variant := range []string{"default", "saved-conversation", "hotkey"} {
			t.Run(tool+"/"+variant, func(t *testing.T) {
				m := buildModel(t)
				cfg, err := config.Default()
				if err != nil {
					t.Fatal(err)
				}
				m.cfg.Tools[tool] = cfg.Tools[tool]
				if variant == "saved-conversation" {
					if err := m.store.SetSetting(focusViewSetting, focusViewConversation); err != nil {
						t.Fatal(err)
					}
				}
				m = New(m.cfg, m.store, m.tmux, liveEngine(t), m.hooks, "dev")
				m.width, m.height = 120, 40
				update := func(msg tea.Msg) {
					next, _ := m.Update(msg)
					m = next.(*Model)
				}
				dir := t.TempDir()
				submitted := filepath.Join(dir, "submitted")
				binary, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				command := "GATE_INBOX_COMPOSER_STANDIN=" + tool + " GATE_INBOX_SUBMITTED=" + shellQuote(submitted) + " " + shellQuote(binary) + " -test.run=^TestFocusComposerStandin$"
				sess := store.Session{ID: newID(), Name: "typing-e2e", Tool: tool, Cwd: dir,
					Status: status.Idle, CreatedAt: time.Now(), LastStatusAt: time.Now()}
				if err := m.tmux.Create(sess.ID, dir, command, nil, 100, 35); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { m.tmux.Kill(sess.ID) })
				if err := m.store.CreateSession(sess); err != nil {
					t.Fatal(err)
				}
				m.applyCmd(t, m.refreshCmd())
				m.selectSessionRow(t, sess.Name)
				update(key("enter"))
				if m.mode != modeFocus {
					t.Fatalf("Enter did not open focus: %v (%s)", m.mode, m.errBar.text)
				}
				if variant == "hotkey" {
					update(tea.KeyPressMsg{Code: tea.KeyF3})
				}
				m.applyConversation(conversationMsg{key: conversationKey(sess.ID, ""),
					messages: []search.Message{{Role: "assistant", Text: "Saved concise assistant reply."}}})
				capture := func() string {
					m.applyCmd(t, m.previewCmd(sess, m.previewGen, false))
					return m.frame()
				}
				wait := func(what string, check func(string) bool) string {
					t.Helper()
					deadline := time.Now().Add(5 * time.Second)
					for {
						frame := capture()
						if check(frame) {
							return frame
						}
						if time.Now().After(deadline) {
							t.Fatalf("%s missing from rendered focus; downstream pane:\n%s\nrendered frame:\n%s", what, ansi.Strip(m.preview), ansi.Strip(frame))
						}
						time.Sleep(10 * time.Millisecond)
					}
				}
				prefix := focusComposerPrefix(tool)
				before := wait("empty native composer", func(frame string) bool {
					return strings.Contains(ansi.Strip(m.preview), strings.TrimSpace(prefix))
				})
				plain := ansi.Strip(before)
				if variant != "default" {
					if !strings.Contains(plain, "Saved concise assistant reply.") || strings.Contains(plain, "RAW TOOL OUTPUT") {
						t.Fatalf("chosen focus view did not compress the transcript:\n%s", plain)
					}
				} else if !strings.Contains(plain, "RAW TOOL OUTPUT") || strings.Contains(plain, "Saved concise assistant reply.") {
					t.Fatalf("default focus hid the live terminal:\n%s", plain)
				}
				assertDraft := func(draft string) string {
					t.Helper()
					lit := wait("visible draft "+draft, func(frame string) bool {
						for _, row := range strings.Split(ansi.Strip(m.preview), "\n") {
							if strings.TrimSpace(row) == strings.TrimSpace(prefix+draft) {
								return regexp.MustCompile(regexp.QuoteMeta(strings.TrimSpace(row)) + ` *│`).MatchString(ansi.Strip(frame))
							}
						}
						return false
					})
					update(cursorBlinkMsg{gen: m.blinkGen})
					dark := m.frame()
					if ansi.Strip(lit) != ansi.Strip(dark) {
						t.Fatalf("blinking the caret changed the visible text:\nlit:\n%s\ndark:\n%s", ansi.Strip(lit), ansi.Strip(dark))
					}
					litRows, darkRows := strings.Split(lit, "\n"), strings.Split(dark, "\n")
					changed := 0
					for i, row := range litRows {
						if row == darkRows[i] {
							continue
						}
						changed++
						caretCell := regexp.MustCompile(regexp.QuoteMeta(draft) + `\x1b\[[0-9;]*m `)
						if !strings.Contains(ansi.Strip(row), draft) || caretCell.FindString(row) == "" || caretCell.FindString(row) == caretCell.FindString(darkRows[i]) {
							t.Fatalf("caret was not rendered immediately after the draft: %q", row)
						}
					}
					if changed != 1 {
						t.Fatalf("caret blink changed %d rendered rows, want exactly the draft row", changed)
					}
					update(cursorBlinkMsg{gen: m.blinkGen})
					return lit
				}
				for _, r := range "visible" {
					update(tea.KeyPressMsg{Code: r, Text: string(r)})
				}
				if typed := assertDraft("visible"); ansi.Strip(typed) == ansi.Strip(before) {
					t.Fatal("typing left the visible focus frame unchanged")
				}
				update(tea.KeyPressMsg{Code: tea.KeyBackspace})
				assertDraft("visibl")
				update(tea.PasteMsg{Content: "e draft"})
				assertDraft("visible draft")
				update(key("enter"))
				wait("submitted input and cleared composer", func(frame string) bool {
					got, err := os.ReadFile(submitted)
					return err == nil && string(got) == "visible draft" && !strings.Contains(ansi.Strip(frame), "visible draft")
				})
			})
		}
	}
}

// A session stopped on a permission prompt is answered inside the shortened
// conversation: its turns stay on screen above the dialog, keys reach the
// dialog, and the board never swaps the conversation for the terminal.
func TestFocusWaitingDialogAnsweredInCompressedView(t *testing.T) {
	m := buildModel(t)
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Tools["claude"] = cfg.Tools["claude"]
	if err := m.store.SetSetting(focusViewSetting, focusViewConversation); err != nil {
		t.Fatal(err)
	}
	m = New(m.cfg, m.store, m.tmux, liveEngine(t), m.hooks, "dev")
	m.width, m.height = 120, 44
	update := func(msg tea.Msg) {
		next, _ := m.Update(msg)
		m = next.(*Model)
	}
	dir := t.TempDir()
	answered := filepath.Join(dir, "answered")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := "GATE_INBOX_DIALOG_STANDIN=claude GATE_INBOX_ANSWERED=" + shellQuote(answered) + " " + shellQuote(binary) + " -test.run=^TestFocusDialogStandin$"
	sess := store.Session{ID: newID(), Name: "dialog-e2e", Tool: "claude", Cwd: dir,
		Status: status.Waiting, CreatedAt: time.Now(), LastStatusAt: time.Now()}
	if err := m.tmux.Create(sess.ID, dir, command, nil, 100, 35); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.tmux.Kill(sess.ID) })
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, sess.Name)
	update(key("enter"))
	if m.mode != modeFocus {
		t.Fatalf("Enter did not open focus: %v (%s)", m.mode, m.errBar.text)
	}
	m.applyConversation(conversationMsg{key: conversationKey(sess.ID, ""),
		messages: []search.Message{
			{Role: "user", Text: strings.Repeat("an older instruction\n", 12)},
			{Role: "assistant", Text: "I asked for permission to touch the file."},
		}})
	capture := func() string {
		m.applyCmd(t, m.previewCmd(sess, m.previewGen, false))
		return ansi.Strip(m.frame())
	}
	wait := func(what string, check func(string) bool) string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			frame := capture()
			if check(frame) {
				return frame
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s missing from the rendered focus; pane:\n%s\nframe:\n%s", what, ansi.Strip(m.preview), frame)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	frame := wait("the shortened conversation above the dialog", func(frame string) bool {
		return strings.Contains(frame, "an older instruction") && strings.Contains(frame, "more lines") &&
			strings.Contains(frame, "Do you want to proceed?") && strings.Contains(frame, "1. Yes")
	})
	// The dialog is drawn from its own top edge down: the turn above it is
	// the conversation's, drawn once.
	if strings.Contains(frame, "RAW TOOL OUTPUT") {
		t.Fatalf("the compressed view kept the live rows above the dialog:\n%s", frame)
	}
	update(key("enter"))
	wait("the answer reaching the pane", func(string) bool {
		got, err := os.ReadFile(answered)
		return err == nil && string(got) == "answered"
	})
}

func TestFocusDialogStandin(t *testing.T) {
	if os.Getenv("GATE_INBOX_DIALOG_STANDIN") == "" {
		return
	}
	cmd := exec.Command("stty", "raw", "-echo")
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	rows := []string{
		"● I asked for permission to touch the file.",
		"RAW TOOL OUTPUT: command details",
		"",
		"────────────────────────────────────────",
		" Bash command",
		" Create an empty file named",
		" perm-probe.txt",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" touch perm-probe.txt",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		"",
		" Esc to cancel · Tab to amend",
	}
	fmt.Print("\x1b[2J\x1b[H" + strings.Join(rows, "\r\n"))
	fmt.Printf("\x1b[%d;4H", len(rows)-3)
	var input [1]byte
	for {
		if _, err := os.Stdin.Read(input[:]); err != nil {
			return
		}
		if input[0] == '\r' || input[0] == '\n' {
			if err := os.WriteFile(os.Getenv("GATE_INBOX_ANSWERED"), []byte("answered"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestFocusComposerStandin(t *testing.T) {
	tool := os.Getenv("GATE_INBOX_COMPOSER_STANDIN")
	if tool == "" {
		return
	}
	cmd := exec.Command("stty", "raw", "-echo")
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	prefix := focusComposerPrefix(tool)
	draft := ""
	draw := func() {
		rows := []string{"Native " + tool + " local composer", "RAW TOOL OUTPUT: command details", "", "", "", prefix + draft}
		switch tool {
		case "claude":
			rows[4] = "────────────────────────────────────────"
			rows = append(rows, "────────────────────────────────────────", "  ? for shortcuts")
		case "codex":
			rows = append(rows, "", "  gpt-6 · 100% context left", "  ? for shortcuts")
		case "opencode":
			rows = append(rows, "  ┃ Build auto", "  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀", "  ctrl+p commands")
		}
		fmt.Print("\x1b[2J\x1b[H" + strings.Join(rows, "\r\n"))
		fmt.Printf("\x1b[6;%dH", ansi.StringWidth(prefix+draft)+1)
	}
	draw()
	var input [1]byte
	for {
		if _, err := os.Stdin.Read(input[:]); err != nil {
			return
		}
		switch input[0] {
		case '\r', '\n':
			if err := os.WriteFile(os.Getenv("GATE_INBOX_SUBMITTED"), []byte(draft), 0600); err != nil {
				t.Fatal(err)
			}
			draft = ""
		case 127, 8:
			if len(draft) > 0 {
				draft = draft[:len(draft)-1]
			}
		default:
			draft += string(input[0])
		}
		draw()
	}
}

func focusComposerPrefix(tool string) string {
	switch tool {
	case "claude":
		return "❯\u00a0"
	case "codex":
		return "› "
	default:
		return "  ┃ "
	}
}
