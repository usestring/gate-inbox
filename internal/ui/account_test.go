package ui

import (
	"fmt"
	"github.com/usestring/gate-inbox/internal/tmux"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// withAccountTools gives the harness's claude somewhere to take a token, and
// adds a tool an operator can still open the card on while the launch would
// refuse the account: account_env alone says a CLI takes one, and the rest of
// the block is what actually resolves it.
func withAccountTools(m *Model) {
	claude := m.cfg.Tools["claude"]
	claude.AccountEnv = "GATE_INBOX_TEST_OAUTH_TOKEN"
	claude.AccountSecret = "GATE_INBOX_TEST_SECRET_{account}"
	claude.AccountCommand = "echo sk-test"
	claude.AccountsCommand = `printf 'GATE_INBOX_TEST_SECRET_ALICE1\nGATE_INBOX_TEST_SECRET_BOB2\n'`
	m.cfg.Tools["claude"] = claude
	half := claude
	half.AccountCommand = ""
	m.cfg.Tools["half-configured"] = half
}

func seedAccountRow(t *testing.T, m *Model, id, name, tool, paneID string) {
	t.Helper()
	socket := ""
	if paneID != "" {
		socket = m.tmux.SocketName()
	}
	if err := m.store.CreateSession(store.Session{
		ID: id, Name: name, Tool: tool, Cwd: t.TempDir(),
		Status: status.Idle, CreatedAt: time.Now(), LastStatusAt: time.Now(),
		TmuxSocket: socket, TmuxPaneID: paneID,
	}); err != nil {
		t.Fatalf("CreateSession %s: %v", id, err)
	}
}

// Whether the row's session is still up decides what the card says a switch
// does. The card asks tmux once, off the event loop, when it opens, and an
// answer that lands after the operator moved on to another card is dropped
// rather than painted onto it.
func TestTheAccountCardAsksTmuxOffTheLoopAndDropsAStaleAnswer(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	seedAccountRow(t, m, "worker01", "worker", "claude", "")
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "worker")

	cmd := m.openAccountSwitch()
	first := m.account.generation
	if card := ansi.Strip(m.viewAccountSwitch()); !strings.Contains(card, "next revive") {
		t.Fatalf("a dead row should read as waiting for its revive:\n%s", card)
	}
	runCmd(t, m, cmd)
	if m.account.live {
		t.Fatal("tmux has no session for the row, yet the card reads it as live")
	}

	m.handleAccountKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.openAccountSwitch()
	m.update(accountLiveMsg{generation: first, live: true})
	if m.account.live {
		t.Fatal("an answer for the earlier card was painted onto this one")
	}
	m.update(accountLiveMsg{generation: m.account.generation, live: true})
	if card := ansi.Strip(m.viewAccountSwitch()); !strings.Contains(card, "restarts it on the conversation") {
		t.Fatalf("the card ignored its own answer:\n%s", card)
	}
}

// The card is the operator's half of switch_account. It offers the accounts
// the settings card offers, and re-points a dead row without launching
// anything: the token is read at launch, so the next revive is what picks the
// new account up.
func TestTheAccountCardRepointsADeadRow(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	seedAccountRow(t, m, "worker01", "worker", "claude", "")
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "worker")

	m.openAccountSwitch()
	if m.mode != modeAccount {
		t.Fatalf("the card did not open: mode %v, errBar %q", m.mode, m.errBar.text)
	}
	if got := strings.Join(m.account.names, ","); got != ownLogin+",ALICE1,BOB2" {
		t.Fatalf("choices = %q", got)
	}
	if card := m.viewAccountSwitch(); !strings.Contains(card, "next revive") {
		t.Errorf("the card does not say a dead row waits for its revive:\n%s", card)
	}

	// Right twice: past ALICE1 and onto BOB2, the way the operator picks.
	m.handleAccountKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	m.handleAccountKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if _, _ = m.submitAccountSwitch(); m.errBar.text != "" {
		t.Fatalf("submit reported %q", m.errBar.text)
	}
	if m.mode != modeList {
		t.Errorf("the card stayed open after a switch: mode %v", m.mode)
	}
	row, err := m.store.Get("worker01")
	if err != nil || row.Account != "BOB2" {
		t.Fatalf("stored account = %q, %v", row.Account, err)
	}
	if sess, ok := m.sessionByID("worker01"); !ok || sess.Account != "BOB2" {
		t.Errorf("the loaded row still reads %q", sess.Account)
	}
	if m.tmux.Exists("worker01") {
		t.Error("re-pointing a dead row launched it")
	}

	// The picker reopens on the account the row is now on, and submitting it
	// unmoved is not a switch: the only way to apply an account is to end the
	// session, and there is nothing to apply.
	m.openAccountSwitch()
	if m.account.names[m.account.index] != "BOB2" {
		t.Fatalf("the card reopened on %q", m.account.names[m.account.index])
	}
	// The picker shows the row's own account, one choice at a time, and
	// steps sideways to the others.
	card := ansi.Strip(m.viewAccountSwitch())
	if !strings.Contains(card, "account  ◂ BOB2 ▸") || strings.Contains(card, "ALICE1") {
		t.Errorf("the card does not show BOB2 alone on the picker:\n%s", card)
	}
	m.handleAccountKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	if card := ansi.Strip(m.viewAccountSwitch()); !strings.Contains(card, "account  ◂ ALICE1 ▸") {
		t.Errorf("left did not step to ALICE1:\n%s", card)
	}
	m.handleAccountKey(tea.KeyPressMsg{Code: tea.KeyRight})
	m.submitAccountSwitch()
	if !strings.Contains(m.errBar.text, "already on BOB2") {
		t.Errorf("errBar = %q", m.errBar.text)
	}
}

// A session on a provider has no account either, so the own login is not
// where it already is: the card takes it off the provider, as switch_account
// does.
func TestTheAccountCardTakesAProviderRowToItsOwnLogin(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	seedAccountRow(t, m, "worker01", "worker", "claude", "")
	if err := m.store.SetLaunchTarget("worker01", "proxy", "", ""); err != nil {
		t.Fatal(err)
	}
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "worker")

	m.openAccountSwitch()
	if m.mode != modeAccount || m.account.names[m.account.index] != ownLogin {
		t.Fatalf("mode %v, card on %q, errBar %q", m.mode, m.account.names[m.account.index], m.errBar.text)
	}
	m.submitAccountSwitch()
	if strings.Contains(m.errBar.text, "already on") {
		t.Fatalf("errBar = %q, want the switch made", m.errBar.text)
	}
	if row, err := m.store.Get("worker01"); err != nil || row.Provider != "" || row.Account != "" {
		t.Fatalf("row on provider %q, account %q, %v; want the own login", row.Provider, row.Account, err)
	}
}

// With an account chooser the card opens on auto, previews its pick without
// spending the chooser's turn, and enter switches to what it commits to.
func TestTheAccountCardOpensOnAutoWithAChooser(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	chooser := &accountstest.Chooser{Account: "BOB2"}
	t.Cleanup(accounts.UseChooser(chooser.Resolve))
	seedAccountRow(t, m, "worker01", "worker", "claude", "")
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "worker")

	cmd := m.openAccountSwitch()
	if m.mode != modeAccount || m.account.names[0] != accountAuto || m.account.index != 0 {
		t.Fatalf("mode %v, choices %v on %d, errBar %q", m.mode, m.account.names, m.account.index, m.errBar.text)
	}
	if cmd == nil {
		t.Fatal("the card did not ask the chooser")
	}
	runCmd(t, m, cmd)
	if card := ansi.Strip(m.viewAccountSwitch()); !strings.Contains(card, "◂ auto → BOB2 ▸") {
		t.Fatalf("the card does not show auto's pick:\n%s", card)
	}

	_, cmd = m.handleAccountKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter on auto did not ask the chooser")
	}
	m.update(cmd())
	if row, err := m.store.Get("worker01"); err != nil || row.Account != "BOB2" {
		t.Fatalf("stored account = %q, %v; errBar %q", row.Account, err, m.errBar.text)
	}
	requests := chooser.Requests()
	if len(requests) != 2 || !requests[0].Preview || requests[1].Preview {
		t.Fatalf("chooser requests = %+v", requests)
	}
}

// Auto never restarts a session onto the account it is already on: the card
// stays open and says why.
func TestTheAccountCardAutoKeepsARowOnItsOwnPick(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	chooser := &accountstest.Chooser{Account: "BOB2"}
	t.Cleanup(accounts.UseChooser(chooser.Resolve))
	seedAccountRow(t, m, "worker01", "worker", "claude", "")
	if err := m.store.SetAccount("worker01", "BOB2"); err != nil {
		t.Fatal(err)
	}
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "worker")

	m.openAccountSwitch()
	_, cmd := m.handleAccountKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter on auto did not ask the chooser")
	}
	m.update(cmd())
	// The card asks as a switch, so a chooser can leave the current account
	// out; From stays a migration's source session, never an account.
	requests := chooser.Requests()
	if len(requests) == 0 {
		t.Fatal("the card never asked the chooser")
	}
	for _, req := range requests {
		if req.Reason != extension.LaunchSwitch || req.From != "" {
			t.Fatalf("the card asked the chooser %+v, want a switch with no From", req)
		}
	}
	if m.mode != modeAccount || !strings.Contains(m.errBar.text, "already on") {
		t.Fatalf("mode %v, errBar %q", m.mode, m.errBar.text)
	}
	if card := ansi.Strip(m.viewAccountSwitch()); !strings.Contains(card, "auto no switch") {
		t.Fatalf("the card does not say auto will not switch:\n%s", card)
	}
}

func TestAccountCardKeepsTheSelectionAndControlsVisible(t *testing.T) {
	m := buildModel(t)
	m.mode = modeAccount
	m.account.sess = store.Session{ID: "account-window", Name: "worker", Tool: "claude"}
	for i := range 30 {
		m.account.names = append(m.account.names, fmt.Sprintf("ACCOUNT%02d", i))
	}
	for _, width := range []int{40, 100} {
		for _, height := range []int{12, 24, 50} {
			for _, errText := range []string{"", "account listing failed"} {
				t.Run(fmt.Sprintf("%dx%d/error=%t", width, height, errText != ""), func(t *testing.T) {
					m.width, m.height = width, height
					m.errBar.text = errText
					m.account.index = 0
					for range len(m.account.names) + 1 {
						card := m.viewAccountSwitch()
						if got := len(strings.Split(card, "\n")); got != height {
							t.Fatalf("card height = %d, want %d", got, height)
						}
						frame, _ := m.paint()
						frame = ansi.Strip(frame)
						for _, want := range []string{"◂ " + m.account.names[m.account.index] + " ▸", "account", "takes effect", "switch", "cancel", "╰", errText} {
							if !strings.Contains(frame, want) {
								t.Fatalf("selection %d hides %q:\n%s", m.account.index, want, frame)
							}
						}
						m.handleAccountKey(tea.KeyPressMsg{Code: 'j', Text: "j"})
					}
				})
			}
		}
	}
}

// The card takes over what the manager did not start instead of refusing
// it, and switch_account still refuses the same things through the MCP path:
// an account the launch could not use. A pane that is already gone only
// needs its row promoted, so a dead adopted row is re-pointed without
// launching anything; the picker refusal below does not depend on which
// account was picked.
func TestTheAccountCardTakesOverAdoptedAndRefusesUnlaunchable(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	seedAccountRow(t, m, "borrowed1", "borrowed", "claude", "%99")
	seedAccountRow(t, m, "halfway01", "halfway", "half-configured", "")
	if err := m.tmux.Adopt("borrowed1", tmux.Target{Socket: m.tmux.SocketName(), Name: "%99"}); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	m.applyCmd(t, nil)

	m.selectSessionRow(t, "borrowed")
	m.openAccountSwitch()
	if m.mode != modeAccount {
		t.Fatalf("the card did not open on an adopted pane: mode %v, errBar %q", m.mode, m.errBar.text)
	}
	m.handleAccountKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if _, _ = m.submitAccountSwitch(); m.errBar.text != "" {
		t.Fatalf("submit reported %q", m.errBar.text)
	}
	row, err := m.store.Get("borrowed1")
	if err != nil || row.Account != "ALICE1" || row.TmuxPaneID != "" || row.TmuxSocket != "" {
		t.Fatalf("taken-over row = %+v, %v", row, err)
	}
	if m.tmux.Exists("borrowed1") {
		t.Error("re-pointing a pane that was already gone launched it")
	}
	if _, adopted := m.tmux.AdoptedTarget("borrowed1"); adopted {
		t.Error("the promoted row is still registered as adopted, so its revive would be refused")
	}

	m.selectSessionRow(t, "halfway")
	m.openAccountSwitch()
	if m.mode != modeAccount {
		t.Fatalf("the card did not open on a listable tool: mode %v, errBar %q", m.mode, m.errBar.text)
	}
	m.handleAccountKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	m.submitAccountSwitch()
	if !strings.Contains(m.errBar.text, "cannot be launched on a chosen account") {
		t.Fatalf("errBar = %q", m.errBar.text)
	}
	if row, _ := m.store.Get("halfway01"); row.Account != "" {
		t.Errorf("a refused account was written anyway: %q", row.Account)
	}
}

// A live adopted pane is ended, promoted and relaunched on the picked
// account in one submit: the foreign pane dies, the row answers as a managed
// session, and the new agent carries the account the card named.
func TestTheAccountCardTakesOverALiveAdoptedPane(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	tool := m.cfg.Tools["claude"]
	tool.Command = "cat"
	tool.ResumeByIDCommand = "true resume {id}; cat"
	m.cfg.Tools["claude"] = tool
	socket, pane := uiForeignServer(t, "cat")
	const id = "takeover-live"
	if err := m.store.CreateSession(store.Session{
		ID: id, Name: "live-borrowed", Tool: "claude", Cwd: t.TempDir(),
		Status: status.Idle, CreatedAt: time.Now(), LastStatusAt: time.Now(),
		AgentSessionID: "conv-takeover-1",
		TmuxSocket:     socket, TmuxPaneID: pane,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := m.tmux.Adopt(id, tmux.Target{Socket: socket, Name: pane}); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "live-borrowed")

	m.openAccountSwitch()
	if m.mode != modeAccount {
		t.Fatalf("the card did not open on a live adopted pane: mode %v, errBar %q", m.mode, m.errBar.text)
	}
	m.handleAccountKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if _, _ = m.submitAccountSwitch(); m.errBar.text != "" {
		t.Fatalf("submit reported %q", m.errBar.text)
	}
	if foreignPaneAlive(t, socket, pane) {
		t.Fatal("the adopted pane survived the switch")
	}
	row, err := m.store.Get(id)
	if err != nil || row.Account != "ALICE1" || row.TmuxPaneID != "" || row.TmuxSocket != "" {
		t.Fatalf("taken-over row = %+v, %v", row, err)
	}
	if !m.tmux.Exists(id) {
		t.Fatal("the taken-over pane was not relaunched on the new account")
	}
}

// An adopted row records no account, so picking own login is still a switch:
// the pane may be spending a named subscription the row never saw.
func TestTheAccountCardTakesOverAnAdoptedPaneOntoOwnLogin(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	seedAccountRow(t, m, "borrowed2", "borrowed-own", "claude", "%98")
	m.applyCmd(t, nil)

	m.selectSessionRow(t, "borrowed-own")
	m.openAccountSwitch()
	if m.mode != modeAccount {
		t.Fatalf("the card did not open: mode %v, errBar %q", m.mode, m.errBar.text)
	}
	if m.account.names[m.account.index] != ownLogin {
		t.Fatalf("the card opened on %q", m.account.names[m.account.index])
	}
	if _, _ = m.submitAccountSwitch(); m.errBar.text != "" {
		t.Fatalf("submit reported %q", m.errBar.text)
	}
	row, err := m.store.Get("borrowed2")
	if err != nil || row.Account != "" || row.TmuxPaneID != "" || row.TmuxSocket != "" {
		t.Fatalf("taken-over row = %+v, %v", row, err)
	}
}

// A takeover that fails after the pane is gone still leaves a revivable
// row: the pane is ended and promoted first, and only then does the account
// resolve, so a refused account costs the pane but keeps its conversation.
func TestTheAccountCardLeavesARevivableRowWhenTheAccountFails(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	socket, pane := uiForeignServer(t, "cat")
	const id = "takeover-partial"
	if err := m.store.CreateSession(store.Session{
		ID: id, Name: "partial-borrowed", Tool: "half-configured", Cwd: t.TempDir(),
		Status: status.Idle, CreatedAt: time.Now(), LastStatusAt: time.Now(),
		AgentSessionID: "conv-partial-1",
		TmuxSocket:     socket, TmuxPaneID: pane,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := m.tmux.Adopt(id, tmux.Target{Socket: socket, Name: pane}); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	m.applyCmd(t, nil)
	m.selectSessionRow(t, "partial-borrowed")

	m.openAccountSwitch()
	if m.mode != modeAccount {
		t.Fatalf("the card did not open: mode %v, errBar %q", m.mode, m.errBar.text)
	}
	m.handleAccountKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if _, _ = m.submitAccountSwitch(); !strings.Contains(m.errBar.text, "cannot be launched on a chosen account") {
		t.Fatalf("submit reported %q", m.errBar.text)
	}
	if foreignPaneAlive(t, socket, pane) {
		t.Fatal("the refused switch left the adopted pane running")
	}
	row, err := m.store.Get(id)
	if err != nil || row.TmuxPaneID != "" || row.TmuxSocket != "" || row.AgentSessionID != "conv-partial-1" {
		t.Fatalf("refused row = %+v, %v", row, err)
	}
	if row.Account != "" {
		t.Errorf("a refused account was written anyway: %q", row.Account)
	}
}

func TestAccountCardMigratesLargeContextsOnChosenSubscription(t *testing.T) {
	for _, target := range []string{"BOB2", ""} {
		t.Run("target-"+target, func(t *testing.T) {
			m := buildModel(t)
			withAccountTools(m)
			source, transcript := seedMigrateSource(t, m)
			if err := m.store.SetAccount(source.ID, "ALICE1"); err != nil {
				t.Fatal(err)
			}
			// Still on a placeholder, so the "<source>-<tool>" name the
			// switch gives the new row must stay the title pass's to replace.
			if err := m.store.RenameSessionAs(source.ID, source.Name, store.SourceDerived); err != nil {
				t.Fatal(err)
			}
			if err := m.store.SetSetting(store.DefaultAccountSetting, "OTHER"); err != nil {
				t.Fatal(err)
			}
			raw := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":"claude-fixture","usage":{"input_tokens":1001,"cache_read_input_tokens":198000,"cache_creation_input_tokens":1000}}}`, time.Now().Format(time.RFC3339Nano))
			if err := os.WriteFile(transcript, []byte(raw+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			promptFile := filepath.Join(t.TempDir(), "prompt")
			tool := m.cfg.Tools["claude"]
			tool.Command = "sh -c 'printf %s \"$1\" > " + tmux.ShellQuote(promptFile) + "; exec cat' sh"
			m.cfg.Tools["claude"] = tool
			if err := m.tmux.Create(source.ID, source.Cwd, "cat", nil, 80, 24); err != nil {
				t.Fatal(err)
			}
			loadStoredRows(t, m)
			m.selectSessionRow(t, "source")
			m.openAccountSwitch()
			if card := m.viewAccountSwitch(); !strings.Contains(card, "over 200k context") {
				t.Fatalf("missing migration notice: %s", card)
			}
			for i, name := range m.account.names {
				if name == target || (target == "" && name == ownLogin) {
					m.account.index = i
				}
			}
			_, cmd := m.submitAccountSwitch()
			if m.errBar.text != "" || m.mode != modeFocus {
				t.Fatalf("mode=%v err=%s", m.mode, m.errBar.text)
			}
			m.applyCmd(t, cmd)
			m.leaveFocusForFixture(t)
			var moved store.Session
			rows, err := m.store.ListSessions(true)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.MigrationID == source.ID {
					moved = row
				}
			}
			if moved.ID == "" || moved.AgentSessionID == source.AgentSessionID || moved.Account != target || moved.Tool != source.Tool {
				t.Fatalf("wrong migration: %+v", moved)
			}
			if moved.Name != "source-claude" || moved.NameSource != store.SourceDerived {
				t.Fatalf("default name = %q, name source %q; want source-claude, derived", moved.Name, moved.NameSource)
			}
			kept, err := m.store.Get(source.ID)
			if err != nil || kept.Account != "ALICE1" || !kept.Archived || m.tmux.Exists(source.ID) {
				t.Fatalf("source not retired on its own account: %+v %v", kept, err)
			}
			deadline := time.Now().Add(3 * time.Second)
			var prompt []byte
			for time.Now().Before(deadline) {
				prompt, _ = os.ReadFile(promptFile)
				if len(prompt) > 0 {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if !strings.Contains(string(prompt), transcript) || !strings.Contains(string(prompt), "continue the work") || strings.Contains(moved.LaunchPrompt, "--resume") {
				t.Fatalf("not a migration handover: %s", prompt)
			}
		})
	}
}

// A large-context switch of a provider session migrates it off the provider
// onto the account, on a model that account serves: a model only the
// provider lists would launch the account on a model it cannot run, as the
// engine's switch_account migration already avoids.
func TestAccountCardMigratesAProviderSessionOffItsProvidersModel(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	m.cfg.Providers = map[string]config.Provider{
		"proxy": {Wire: "anthropic", BaseURL: "https://proxy.example", Models: []string{"glm-5"}},
	}
	source, transcript := seedMigrateSource(t, m)
	if err := m.store.SetLaunchTarget(source.ID, "proxy", "", "glm-5"); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"usage":{"input_tokens":200001}}}`, time.Now().Format(time.RFC3339Nano))
	if err := os.WriteFile(transcript, []byte(raw+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.tmux.Create(source.ID, source.Cwd, "cat", nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectSessionRow(t, "source")
	m.openAccountSwitch()
	if !m.account.migrate {
		t.Fatal("large context not detected")
	}
	for i, name := range m.account.names {
		if name == "BOB2" {
			m.account.index = i
		}
	}
	_, cmd := m.submitAccountSwitch()
	if m.errBar.text != "" || m.mode != modeFocus {
		t.Fatalf("mode=%v err=%s", m.mode, m.errBar.text)
	}
	m.applyCmd(t, cmd)
	m.leaveFocusForFixture(t)
	rows, err := m.store.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	var moved store.Session
	for _, row := range rows {
		if row.MigrationID == source.ID {
			moved = row
		}
	}
	if moved.ID == "" || moved.Provider != "" || moved.Account != "BOB2" || moved.Model != "" {
		t.Fatalf("migration on provider %q account %q model %q (%+v); want BOB2 on its default model", moved.Provider, moved.Account, moved.Model, moved)
	}
}

func TestAccountCardRechecksContextBeforeSwitch(t *testing.T) {
	for _, change := range []string{"shrunk", "missing", "same-account"} {
		t.Run(change, func(t *testing.T) {
			m := buildModel(t)
			withAccountTools(m)
			source, path := seedMigrateSource(t, m)
			if err := m.store.SetAccount(source.ID, "ALICE1"); err != nil {
				t.Fatal(err)
			}
			writeUsage := func(n int) {
				raw := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"usage":{"input_tokens":%d}}}`, time.Now().Format(time.RFC3339Nano), n)
				if err := os.WriteFile(path, []byte(raw+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeUsage(200001)
			loadStoredRows(t, m)
			m.selectSessionRow(t, "source")
			m.openAccountSwitch()
			if !m.account.migrate {
				t.Fatal("large context not detected")
			}
			for i, name := range m.account.names {
				if name == "BOB2" {
					m.account.index = i
				}
			}
			switch change {
			case "shrunk":
				writeUsage(200000)
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "same-account":
				for i, name := range m.account.names {
					if name == "ALICE1" {
						m.account.index = i
					}
				}
			}
			m.submitAccountSwitch()
			row, err := m.store.Get(source.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := "ALICE1"
			if change == "shrunk" {
				want = "BOB2"
			}
			if row.Account != want {
				t.Fatalf("account=%s want=%s", row.Account, want)
			}
			rows, err := m.store.ListSessions(true)
			if err != nil || len(rows) != 1 {
				t.Fatalf("unexpected migration: %+v %v", rows, err)
			}
			if change == "missing" && !strings.Contains(m.errBar.text, "cannot read current context") {
				t.Fatalf("missing refusal: %q", m.errBar.text)
			}
		})
	}
}

// A session on a provider says so where a pooled one names its account: on
// the rail's cli chip and on the account card, never as the CLI's own login.
func TestAProviderSessionNamesItsProvider(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 120, 34
	createSession(t, m, "routed", t.TempDir(), "")
	for i := range m.sessions {
		m.sessions[i].Provider, m.sessions[i].Model = "my-proxy", "claude-opus-5-5"
	}
	m.rebuildRows()
	if rail := railLinesText(m.sessionDetailLines(60)); !strings.Contains(rail, "claude-opus-5-5 via my-proxy") {
		t.Fatalf("the rail does not name the provider:\n%s", rail)
	}
	// A model spelled "<provider>/<model>" already names it.
	for i := range m.sessions {
		m.sessions[i].Tool, m.sessions[i].Model = "pi", "my-proxy/claude-opus-5-5"
	}
	m.rebuildRows()
	if rail := railLinesText(m.sessionDetailLines(60)); strings.Contains(rail, "via my-proxy") {
		t.Fatalf("the rail names the provider twice:\n%s", rail)
	}
	m.mode = modeAccount
	m.account.sess = store.Session{ID: "routed", Name: "worker", Tool: "claude", Provider: "my-proxy"}
	m.account.names = []string{ownLogin, "ALICE1"}
	card := ansi.Strip(m.viewAccountSwitch())
	if !strings.Contains(card, "on claude via my-proxy") || strings.Contains(card, "as own login") {
		t.Fatalf("the account card does not name the provider:\n%s", card)
	}
}
