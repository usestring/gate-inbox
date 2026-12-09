// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/clipboard"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/deps"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// launchFix is what the setup-step dialog holds: the text it shows, the
// command that unblocks the launch, the binary that command puts on PATH,
// the launch to run again once it is there, and the images that launch's
// prompt names. command is empty when the manager knows no recipe, which
// leaves the dialog read-only.
type launchFix struct {
	text    string
	command string
	binary  string
	retry   func() error
	images  []imageAttachment
}

// pendingInstall is an install the dialog started in a shell tab: the
// session running it, the files its script writes and runs from, and the
// launch to finish once the command's exit status lands.
type pendingInstall struct {
	sessionID  string
	name       string
	binary     string
	statusFile string
	script     string
	retry      func() error
	images     []imageAttachment
	// checking is a status read still out; the poll starts no second one.
	checking bool
}

// copyLaunchCommand is the seam tests swap so a copy never reaches the
// desktop clipboard.
var copyLaunchCommand = clipboard.WriteText

type launchCommandCopiedMsg struct {
	err error
}

// reportLaunchError routes a failed spawn to the right surface: a launch
// the manager refused for a missing prerequisite opens a dialog naming the
// command that unblocks it, anything else stays a line of status text.
// retry is the launch to run again once that command has done its work;
// none when the caller has no way to repeat it.
func (m *Model) reportLaunchError(err error, retry ...func() error) {
	var again func() error
	if len(retry) > 0 {
		again = retry[0]
	}
	var missing config.MissingToolError
	if errors.As(err, &missing) {
		m.openLaunchHint(launchFix{
			text:    missingToolText(missing),
			command: deps.Command(missing.Binary),
			binary:  missing.Binary,
			retry:   again,
		})
		return
	}
	var outdated config.OutdatedToolError
	if errors.As(err, &outdated) {
		m.openLaunchHint(launchFix{
			text:    outdatedToolText(outdated),
			command: deps.Command(outdated.Binary),
			binary:  outdated.Binary,
			retry:   again,
		})
		return
	}
	m.errBar.text = err.Error()
}

// outdatedToolText is missingToolText for a CLI that is installed but older
// than the board supports. The vendor installer is also the upgrade, so the
// dialog offers the same command.
func outdatedToolText(outdated config.OutdatedToolError) string {
	head := outdated.Binary + " " + outdated.Version + " is older than " + outdated.Floor +
		", the oldest version Gate Inbox supports."
	if command := deps.Command(outdated.Binary); command != "" {
		return head + "\n\nupgrade it with: " + command
	}
	return head
}

// missingToolText opens on why the launch stopped, then the command that
// unblocks it. A CLI installed only on Windows is on this PATH through
// WSL interop, which the distro cannot run as the agent, so the dialog
// says where that copy is rather than claiming nothing is installed.
func missingToolText(missing config.MissingToolError) string {
	head := missing.Binary + " is not installed."
	if missing.WindowsPath != "" {
		head = missing.Binary + " is installed on Windows, not in this WSL distro.\n\n" +
			"The Windows copy is at " + missing.WindowsPath + "."
	}
	return head + "\n\n" + deps.Hint(missing.Binary)
}

// openLaunchHint takes the refused prompt's images out of the composers:
// the prompt text already names their paths, and the dialog owns the
// files until the launch runs or is given up, so the form can be reopened
// meanwhile.
func (m *Model) openLaunchHint(fix launchFix) {
	fix.images = append(fix.images, m.form.prompt.attachments...)
	m.form.prompt.attachments = nil
	m.launchFix = fix
	m.mode = modeLaunchHint
}

func removeInstallFiles(statusFile, script string) {
	_ = os.Remove(statusFile)
	_ = os.Remove(script)
}

func dropImages(images []imageAttachment) {
	for _, att := range images {
		if att.path != "" {
			_ = os.Remove(att.path)
		}
	}
}

func (m *Model) handleLaunchHintKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "c":
		if m.launchFix.command == "" {
			return m, nil
		}
		command := m.launchFix.command
		return m, func() tea.Msg {
			return launchCommandCopiedMsg{err: copyLaunchCommand(command)}
		}
	case "i":
		if m.launchFix.command == "" {
			return m, nil
		}
		return m.startInstall()
	case "esc", "q", "enter":
		m.closeLaunchHint()
	}
	return m, nil
}

// closeLaunchHint drops the dialog and the images the refused prompt was
// holding: they stayed alive while an install could still spawn it.
func (m *Model) closeLaunchHint() {
	dropImages(m.launchFix.images)
	m.launchFix = launchFix{}
	m.mode = modeList
}

func (m *Model) handleLaunchCommandCopied(msg launchCommandCopiedMsg) {
	if msg.err != nil {
		m.errBar.text = "copy failed: " + msg.err.Error()
		return
	}
	m.reportDone("copied to clipboard")
}

// startInstall types the dialog's command into a new shell tab, so the
// user can watch it and answer its prompts, and remembers the launch to
// finish once the shell reports how the command ended. The command runs
// in the user's own shell so an installer sees the same PATH and tools
// a hand-typed one would.
func (m *Model) startInstall() (tea.Model, tea.Cmd) {
	if m.install != nil {
		m.errBar.text = "an install is already running in " + m.install.name
		return m, nil
	}
	fix := m.launchFix
	toolName, tool, ok := m.shellTool()
	if !ok {
		m.errBar.text = `no shell configured to run the install in: add a tool block with shell = true to config.toml`
		return m, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	sess := store.Session{
		ID:     newID(),
		Name:   "install-" + fix.binary,
		Tool:   toolName,
		Cwd:    home,
		Group:  m.contextGroup(),
		Status: status.Starting,
	}
	statusFile := m.hooks.InstallStatusFile(sess.ID)
	script, err := m.hooks.WriteInstallScript(sess.ID, installScript(fix.command, statusFile))
	if err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	if err := m.launchNewSession(sess, tool, tool.Command); err != nil {
		removeInstallFiles(statusFile, script)
		m.errBar.text = err.Error()
		return m, nil
	}
	// The line is typed on the session's send line, off the event loop (see
	// operatorsend.go), so the install is recorded and the dialog closed
	// now, and installTyped undoes the record if the line never got there.
	install := &pendingInstall{
		sessionID:  sess.ID,
		name:       sess.Name,
		binary:     fix.binary,
		statusFile: statusFile,
		script:     script,
		retry:      fix.retry,
		images:     fix.images,
	}
	m.install = install
	driver, line := m.tmux, "sh "+tmux.ShellQuote(script)
	send := m.queueSend(sess.ID, func() error {
		return sendTextTo(driver, sess.ID, line)
	}, func(m *Model, err error) tea.Cmd {
		m.installTyped(install, fix.command, err)
		return nil
	})
	m.launchFix = launchFix{}
	m.mode = modeList
	m.statusFilter = statusFilterAll
	m.toolFilter = ""
	m.focusSession(sess.ID)
	m.reportDone("installing " + fix.binary)
	return m, tea.Batch(send, m.refreshCmd())
}

// installTyped settles the line that starts an install. One that never
// reached the shell leaves nothing to wait for: the install is forgotten and
// its files removed. The shell is left open, a tab like any other, and since
// the dialog that showed the command has closed, the error carries it to
// copy.
func (m *Model) installTyped(install *pendingInstall, command string, err error) {
	if err == nil {
		return
	}
	if m.install == install {
		m.install = nil
		removeInstallFiles(install.statusFile, install.script)
		dropImages(install.images)
	}
	m.errBar.text = "could not start the " + install.binary + " install in " + install.name + ": " + err.Error() + "; run it yourself: " + command
}

// installScript shows the command, runs it, and records how it ended. The
// command runs in a subshell so an installer that exits cannot skip the
// status write, and the whole thing is a file so the pane's shell is typed
// one short line: an installer's own quoting then reaches sh unchanged
// whatever shell the user runs.
func installScript(command, statusFile string) string {
	interrupted := "printf %s 130 > " + tmux.ShellQuote(statusFile) + "; exit 130"
	return "#!/bin/sh\n" +
		"trap " + tmux.ShellQuote(interrupted) + " INT TERM\n" +
		"printf '%s\\n' " + tmux.ShellQuote("$ "+command) + "\n" +
		"(" + command + ")\n" +
		`printf %s "$?" > ` + tmux.ShellQuote(statusFile) + "\n"
}

type installCheckedMsg struct {
	install *pendingInstall
	data    []byte
	readErr error
	// alive is read only while the status file is missing, and installErr
	// only once it says the command succeeded.
	alive      bool
	installErr error
}

// settleInstall runs on every poll while an install is pending, and reads
// how it stands off the loop: whether the shell still exists is a tmux fork,
// and finding the installed binary walks PATH. installChecked acts on it.
func (m *Model) settleInstall() tea.Cmd {
	install := m.install
	if install == nil || install.checking {
		return nil
	}
	install.checking = true
	driver := m.tmux
	return func() tea.Msg {
		msg := installCheckedMsg{install: install}
		msg.data, msg.readErr = os.ReadFile(install.statusFile)
		switch {
		case errors.Is(msg.readErr, fs.ErrNotExist):
			msg.alive = driver.Exists(install.sessionID)
		case msg.readErr == nil && strings.TrimSpace(string(msg.data)) == "0":
			msg.installErr = config.CheckInstalled(install.binary)
		}
		return msg
	}
}

// installChecked settles a pending install once the shell has written the
// command's exit status: the launch the dialog refused runs again, or the
// failure is put on the status line with the tab still open to read.
func (m *Model) installChecked(msg installCheckedMsg) {
	install := msg.install
	install.checking = false
	if m.install != install {
		return
	}
	data, err := msg.data, msg.readErr
	if errors.Is(err, fs.ErrNotExist) {
		// A shell killed before the command ended takes the launch with it.
		if !msg.alive {
			m.install = nil
			removeInstallFiles(install.statusFile, install.script)
			dropImages(install.images)
		}
		return
	}
	if err != nil {
		m.install = nil
		removeInstallFiles(install.statusFile, install.script)
		m.errBar.text = err.Error()
		return
	}
	// The shell creates the file before printf fills it; an empty file is a
	// command that has just ended, and the next poll reads its status.
	code := strings.TrimSpace(string(data))
	if code == "" {
		return
	}
	m.install = nil
	removeInstallFiles(install.statusFile, install.script)
	if code != "0" {
		dropImages(install.images)
		m.errBar.text = fmt.Sprintf("%s install exited with status %s; its output is in %s", install.binary, code, install.name)
		return
	}
	if err := msg.installErr; err != nil {
		dropImages(install.images)
		var missing config.MissingToolError
		if !errors.As(err, &missing) {
			m.errBar.text = fmt.Sprintf("%s installer finished, and looking for it failed: %v", install.binary, err)
			return
		}
		m.errBar.text = fmt.Sprintf("%s installer finished, but %s is still not on PATH; add its directory to PATH, the installer's output names it", install.binary, install.binary)
		return
	}
	if install.retry == nil {
		dropImages(install.images)
		m.reportDone(install.binary + " installed")
		return
	}
	if err := install.retry(); err != nil {
		m.reportLaunchError(err, install.retry)
		if m.mode != modeLaunchHint {
			dropImages(install.images)
			return
		}
		// The dialog can still clear whatever stopped it this time and
		// spawn the same prompt, so it keeps holding the images.
		m.launchFix.images = append(install.images, m.launchFix.images...)
		return
	}
	// The launched prompt names the image paths, so the files stay for the
	// agent to read; the stale-paste sweep retires them.
	m.statusFilter = statusFilterAll
	m.toolFilter = ""
	m.rebuildRows()
	m.requestRefresh()
	m.reportDone(install.binary + " installed; the session it was holding up is launching")
}

func (m *Model) viewLaunchHint() string {
	width := m.cardWidth()
	inner := cardInnerWidth(width)
	tone := annotationStyle

	var body strings.Builder
	for i, paragraph := range strings.Split(m.launchFix.text, "\n\n") {
		style := mutedStyle
		if i == 0 {
			style = tone
		}
		if i > 0 {
			body.WriteString("\n")
		}
		for _, line := range strings.Split(ansi.Wordwrap(paragraph, inner, "-"), "\n") {
			body.WriteString(style.Render(line) + "\n")
		}
	}
	hint := [][2]string{{"esc", "close"}}
	if m.launchFix.command != "" {
		hint = [][2]string{{"i", "install"}, {"c", "copy"}, {"esc", "close"}}
	}
	return m.cardSized(width, "◈ Session needs a setup step", strings.TrimRight(body.String(), "\n"), hint)
}
