// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// An instant launch off the event loop. Choosing the provider and
// account, composing the launch (settings writes, plugin ensure,
// shared-server ask) and creating the pane used to run inside the
// board's Update, freezing the board — and stranding whatever the
// operator typed next — for the duration. Now the choice returns at
// once, the holding box stays up while the launch runs in a command
// (see placing.go), and the landing focuses the pane when it exists.
//
// Only instant launches go this way: the form's spawn keeps its
// synchronous path, because the form reads whether an extension
// opened a view of the new session before focusing, and its launch
// hint retry is a synchronous closure.

// instantSpawnRun is one instant launch decided on the loop and run
// off it. Everything it reads is a snapshot taken at the keypress; it
// touches no Model state — the store, the tmux driver and the hooks
// manager are the board's shared, goroutine-safe pieces, the same
// ones a relaunch command uses (see relaunchoffloop.go).
type instantSpawnRun struct {
	cfg      config.Config
	st       *store.Store
	driver   *tmux.Driver
	hooks    *hooks.Manager
	tool     config.Tool
	toolName string
	dir      string
	group    string
	model    string
	provider string
	account  string
	prompt   string
	width    int
	height   int
	// gen is the holding box the launch waits in, so the landing can
	// find it (or learn it was cancelled under the launch).
	gen uint64
	// doneNote is reported on a successful landing when the status
	// bar has nothing more pressing to say (auto's account of itself).
	doneNote string
	// sess is the row as the keypress templated it; do fills in what
	// the launch decides (provider, model, prompt, conversation id).
	sess store.Session
	// ready is the ready agent claimed for this launch, nil when none was.
	// sess carries its id until do takes its pane or ends it.
	ready *readyagent.Record
}

// spawnInstantDoneMsg is an instantSpawnRun landed.
type spawnInstantDoneMsg struct {
	run          instantSpawnRun
	sess         store.Session
	warning      string
	providerNote string
	labelErr     error
	err          error
}

// do runs the launch: the same sequence spawnSessionWith and
// launchNewSessionWith run on the loop, minus everything that touches
// Model state (the landing, finishInstantSpawn, does that).
func (r instantSpawnRun) do() spawnInstantDoneMsg {
	msg := spawnInstantDoneMsg{run: r}
	sess := r.sess
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = time.Now()
	}
	if sess.LastStatusAt.IsZero() {
		sess.LastStatusAt = sess.CreatedAt
	}
	tool := r.tool
	provider, model, fallbackFrom, err := providers.ForLaunch(r.cfg, r.toolName, tool, r.provider, r.model, r.account,
		extension.ProviderRequest{SessionID: sess.ID, Reason: extension.LaunchSpawn}, func(why string) { msg.providerNote = why })
	if err != nil {
		msg.err = err
		return msg
	}
	account := ""
	if provider == "" {
		account, err = accounts.Select(r.st, tool, r.account, accounts.Request{
			SessionID: sess.ID, ToolName: r.toolName, Reason: extension.LaunchSpawn,
			Warn: func(why string) { msg.warning = why },
		})
		if err != nil {
			msg.err = err
			return msg
		}
		msg.warning = accounts.OnOwnLogin(msg.warning, account)
	}
	tool = r.cfg.Naming.LaunchTool(tool)
	if r.ready != nil {
		took, err := r.launchReady(*r.ready, tool, sess, provider, fallbackFrom, model, account, &msg)
		if err != nil {
			msg.err = err
			return msg
		}
		if took {
			return msg
		}
		sess.ID = newID()
	}
	plan, err := launch.Assemble(r.toolName, tool, r.prompt, "", false, model, account)
	if err != nil {
		msg.err = err
		return msg
	}
	sess.AgentSessionID = plan.AgentSessionID
	sess.PendingInputs = plan.PendingInputs
	sess.LaunchPrompt = plan.LaunchPrompt
	sess.Model = plan.Model
	sess.Account = plan.Account
	sess.Provider, sess.FallbackFrom = provider, fallbackFrom

	sessionHooks, err := sessionhooks.CheckSpawn(sess, extension.SpawnByOperator)
	if err != nil {
		msg.err = err
		return msg
	}
	contributed, err := sessionhooks.Env(sessionHooks, sess, extension.LaunchSpawn, "", nil)
	if err != nil {
		msg.err = err
		return msg
	}
	base := launch.WithEffort(r.toolName, tool, plan.Command, sess.Effort)
	base, err = launch.WithSkipPermissions(r.toolName, tool, base, sess.Cwd, sess.SkipPermissions)
	if err != nil {
		msg.err = err
		return msg
	}
	command, env, err := launch.Environment(r.hooks, r.toolName, tool, base, sess.ID, plan.Model, plan.Account, sess.Provider, sess.SkipPermissions, contributed)
	if err != nil {
		msg.err = err
		return msg
	}
	launched := false
	if err := r.st.LaunchSession(sess, func() error {
		err := r.driver.Create(sess.ID, sess.Cwd, command, env, r.width, r.height)
		launched = err == nil
		return err
	}); err != nil {
		if launched {
			_ = r.driver.Kill(sess.ID)
		}
		msg.err = err
		return msg
	}
	msg.run.tool = tool
	msg.sess = sess
	r.tool = tool
	sessionhooks.Spawned(sessionHooks, sess, extension.SpawnByOperator)
	accounts.RecordLaunch(sess.ID, sess.Tool, sess.Account)
	msg.labelErr = r.driver.SetLabel(sess.ID, sessionLabel(sess.Group, sess.Name))
	return msg
}

// launchReady is do taking the ready agent's pane for sess, when the agent
// is exactly the one this launch would start; readyLaunch on the form's
// synchronous path is the same steps. It reports whether it took it.
// Otherwise, or when anything on the way fails, the agent is ended and false
// comes back with no error, for do to launch cold. An error is one a cold
// launch would meet too, such as an extension refusing the spawn.
func (r instantSpawnRun) launchReady(rec readyagent.Record, tool config.Tool, sess store.Session, provider, fallbackFrom, model, account string, msg *spawnInstantDoneMsg) (bool, error) {
	taken := false
	defer func() {
		if !taken {
			readyagent.Discard(r.hooks, r.driver, rec)
		}
		readyagent.Done(rec)
	}()
	if provider != "" || !rec.Fresh(time.Now()) || rec.Spec.Tool != r.toolName {
		return false, nil
	}
	tool = readyagent.Prepared(tool)
	plan, err := launch.AssembleAs(r.toolName, tool, r.prompt, "", false, model, account, rec.AgentSessionID)
	if err != nil {
		return false, nil
	}
	sess.ID = rec.ID
	// The agent started with the ready pane, before this row: capture and
	// revive look for its conversation from then (Session.LaunchTime).
	sess.AgentLaunchedAt = rec.CreatedAt
	sess.AgentSessionID = plan.AgentSessionID
	sess.PendingInputs = plan.PendingInputs
	sess.LaunchPrompt = plan.LaunchPrompt
	sess.Model = plan.Model
	sess.Account = plan.Account
	sess.Provider, sess.FallbackFrom = provider, fallbackFrom
	sessionHooks, err := sessionhooks.CheckSpawn(sess, extension.SpawnByOperator)
	if err != nil {
		return false, err
	}
	contributed, err := sessionhooks.Env(sessionHooks, sess, extension.LaunchSpawn, "", nil)
	if err != nil {
		return false, err
	}
	if !readyMatch(r.cfg, r.hooks, r.st, r.driver, rec, sess, tool, plan.Command, contributed) {
		logging.Info("ready agent not taken; launching cold", "session", rec.ID, "reason", errReadyRefused.Error())
		return false, nil
	}
	launched := false
	if err := r.st.LaunchSession(sess, func() error {
		err := r.driver.ClaimReady(sess.ID)
		launched = err == nil
		return err
	}); err != nil {
		if launched {
			_ = r.driver.Kill(sess.ID)
		}
		_ = r.hooks.Remove(sess.ID)
		logging.Info("ready agent not taken; launching cold", "session", rec.ID, logging.Err(err))
		return false, nil
	}
	taken = true
	msg.run.tool = tool
	msg.sess = sess
	sessionhooks.Spawned(sessionHooks, sess, extension.SpawnByOperator)
	accounts.RecordLaunch(sess.ID, sess.Tool, sess.Account)
	msg.labelErr = r.driver.SetLabel(sess.ID, sessionLabel(sess.Group, sess.Name))
	return true, nil
}

// finishInstantSpawn lands a finished instant launch on the loop: the
// row joins the model, the holding box comes down (or stays, when
// text typed during the start is still waiting to be pushed), and
// focus goes into the pane as the synchronous spawn landed it.
func (m *Model) finishInstantSpawn(msg spawnInstantDoneMsg) (tea.Model, tea.Cmd) {
	// The launch hint's retry (after an install it offered) re-fires
	// the async launch and reports nil: the landing focuses on success
	// and reports any later failure itself.
	retry := func() error {
		r := msg.run
		_, _ = m.spawnInstantWithPromptGen(r.toolName, r.group, r.model, r.provider, r.account, r.prompt, 0, r.doneNote)
		return nil
	}
	live := m.placingLive(msg.run.gen)
	if msg.err != nil {
		if live {
			m.clearPlacing()
		}
		m.reportLaunchError(msg.err, retry)
		return m, nil
	}
	sess := msg.sess
	m.markFreshPane(sess.ID)
	if m.launched == nil {
		m.launched = map[string]time.Time{}
	}
	m.launched[sess.ID] = time.Now()
	m.sessions = append(m.sessions, sess)
	m.rebuildRows()
	m.rememberTool(msg.run.toolName)
	m.touchReadyDemand(msg.run.tool, sess)
	if isPiTool(msg.run.toolName, msg.run.tool) {
		m.rememberPiProvider(msg.run.provider)
	}
	m.rememberRecentWorktree(msg.run.dir)
	// A new session is starting, which the attention filter excludes, so
	// the row this keypress made would otherwise land off screen.
	m.statusFilter = statusFilterAll

	note := ""
	switch {
	case msg.warning != "":
		note = msg.warning
	case msg.providerNote != "":
		note = msg.providerNote
	}
	if msg.labelErr != nil {
		if live {
			m.clearPlacing()
		}
		m.reportLaunchError(msg.labelErr, retry)
		return m, nil
	}

	if live {
		followUp := strings.TrimSpace(m.placing.prompt.message())
		if followUp != "" && !m.placing.ready {
			// Typed during the start but not yet handed over: keep
			// the box up over the new session until Enter pushes it
			// or esc opens the session discarding it.
			m.placing.starting = false
			m.placing.startedID = sess.ID
			m.placing.status = sess.Tool + " is up — enter pushes your text into it"
			if note != "" {
				m.errBar.text = note
			}
			return m, nil
		}
		m.clearPlacing()
		if followUp != "" {
			m.pushFollowUp(sess, followUp)
		}
	} else if msg.run.gen != 0 {
		// The holding box was closed (esc) while the launch ran: the
		// row is in the list, unfocused, as esc asked.
		m.errBar.text = "started " + sess.Tool + " in the list"
		if note != "" {
			m.errBar.text = note
		}
		m.requestRefresh()
		return m, nil
	}

	if note != "" {
		m.errBar.text = note
	}
	model, cmd := m.landInNewSession(sess.ID)
	if msg.run.doneNote != "" && m.errBar.text == "" {
		m.reportDone(msg.run.doneNote)
	}
	m.noteAutoLanding(msg.run)
	return model, cmd
}

// pushFollowUp queues text typed in the holding box during a launch
// for the poller to type into the new session once it is at its
// prompt. It goes through the inbox rather than straight into the
// pane, because a pane still booting may clear its composer before
// the text would be read.
func (m *Model) pushFollowUp(sess store.Session, text string) {
	if text == "" {
		return
	}
	if _, err := m.store.EnqueueHeldSnippet(store.InboxMessage{
		SessionID:   sess.ID,
		SenderID:    snippetSenderID,
		Body:        text,
		Fingerprint: textfmt.Fingerprint(text),
		SentAt:      time.Now(),
	}, false); err != nil {
		m.errBar.text = err.Error()
	}
}
