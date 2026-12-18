// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package sessioncmd

import (
	"fmt"
	"github.com/usestring/gate-inbox/internal/trackusage"
	"path/filepath"
	"strings"
)

// The CLI subcommands and the MCP tools describe the same workspace to the
// same agents, so the sentences live beside the types both fronts return.

func groupLabel(group string) string {
	if group == "" {
		return "root"
	}
	return group
}

func FormatTerminal(terminal Terminal) string {
	return fmt.Sprintf("%s (id %s) in %s at %s", terminal.Name, terminal.ID, groupLabel(terminal.Group), terminal.Directory)
}

func FormatTerminalList(terminals []Terminal) string {
	if len(terminals) == 0 {
		return "no managed terminals"
	}
	lines := make([]string, 0, len(terminals))
	for _, terminal := range terminals {
		lines = append(lines, fmt.Sprintf("- %s; status=%s; running=%t", FormatTerminal(terminal), terminal.Status, terminal.Running))
	}
	return strings.Join(lines, "\n")
}

func FormatTerminalInput(input TerminalInput) string {
	return fmt.Sprintf("sent %s to terminal %s", input.Sent, input.TerminalID)
}

func FormatTerminalScreen(screen TerminalScreen) string {
	if screen.Output == "" {
		return "terminal screen is empty"
	}
	return screen.Output
}

func FormatSession(session Session) string {
	tool := session.Tool
	// The model rides with the CLI it qualifies, and is left off entirely
	// when the session is on that CLI's own default -- which is most of them.
	if session.Model != "" {
		tool += " (" + session.Model + ")"
	}
	// The account likewise: a session on the CLI's own login says nothing.
	if session.Provider != "" {
		tool += " on " + session.Provider
	}
	if session.Account != "" {
		tool += " as " + session.Account
	}
	if session.SkipPermissions {
		tool += " with permissions skipped"
	}
	line := fmt.Sprintf("%s (id %s) running %s in %s at %s", session.Name, session.ID, tool, groupLabel(session.Group), session.Directory)
	if session.Host != "" {
		line = fmt.Sprintf("%s (id %s) running %s on worker %s at %s", session.Name, session.ID, tool, session.Host, session.Directory)
	}
	// Named on the row rather than drawn as a tree: these lines are read one
	// at a time, and a caller checking where its own spawn landed should not
	// have to infer that from the order of a list.
	if session.ParentID != "" {
		line += " under " + session.ParentID
	}
	if session.Detached {
		line += " detached from " + session.SpawnedBy
	}
	if len(session.Permissions) > 0 {
		line += " granted " + strings.Join(session.Permissions, ", ")
	}
	if session.AccountNote != "" {
		line += " (" + session.AccountNote + ")"
	}
	// Said on every line that names the session, as the board's badge says
	// it on the row: no session is tracked without it showing.
	if session.TrackUsageAs != "" {
		line += "; " + trackusage.RowLabel(session.TrackUsageAs)
	}
	return line
}

func FormatSessionList(list SessionList) string {
	if len(list.Sessions) == 0 {
		return "no agent sessions matched"
	}
	lines := make([]string, 0, len(list.Sessions)+1)
	for _, session := range list.Sessions {
		line := fmt.Sprintf("- %s; status=%s; running=%t", FormatSession(session), session.Status, session.Running)
		if session.Archived {
			line += "; archived"
		}
		if session.Self {
			line += "; this session"
		}
		lines = append(lines, line)
	}
	if list.Truncated {
		lines = append(lines, fmt.Sprintf("(%d of %d matching sessions; narrow parent or status, or raise limit)", list.Returned, list.Matched))
	}
	return strings.Join(lines, "\n")
}

// compactNameLimit bounds a name on a compact line. Names are short by
// convention, but nothing enforces it, and one runaway name should not undo
// what the compact form saves on every other row.
const compactNameLimit = 60

// CompactSessionLines is one short line per row: id, name, status and the
// directory's last element, plus only the flags that change what a caller
// can do with the row. It is what a coordinator re-reads all day to find an
// id or see who finished; the model, account, group, full path, spawner and
// permissions stay on the full rows, which a caller asks for when it needs them.
func CompactSessionLines(list SessionList) []string {
	lines := make([]string, 0, len(list.Sessions))
	for _, session := range list.Sessions {
		name := session.Name
		if runes := []rune(name); len(runes) > compactNameLimit {
			name = string(runes[:compactNameLimit-1]) + "…"
		}
		line := fmt.Sprintf("%s %s: %s", session.ID, name, session.Status)
		if session.Directory != "" {
			line += " in " + filepath.Base(session.Directory)
		}
		if session.Host != "" {
			line += " on " + session.Host
		}
		// dead and hibernating already say there is no pane; any other
		// status without one is a row a message would queue against.
		if !session.Running && session.Status != "dead" && session.Status != "hibernating" {
			line += "; not running"
		}
		if session.Archived {
			line += "; archived"
		}
		if session.Self {
			line += "; this session"
		}
		lines = append(lines, line)
	}
	return lines
}

// FormatCompactSessionList renders CompactSessionLines with the same empty
// and truncated wording as FormatSessionList.
func FormatCompactSessionList(list SessionList) string {
	if len(list.Sessions) == 0 {
		return "no agent sessions matched"
	}
	lines := CompactSessionLines(list)
	for i, line := range lines {
		lines[i] = "- " + line
	}
	if list.Truncated {
		lines = append(lines, fmt.Sprintf("(%d of %d matching sessions; narrow parent or status, or raise limit)", list.Returned, list.Matched))
	}
	return strings.Join(lines, "\n")
}

// FormatArchiveState reads the verb off the row the call returned, so
// neither front says "archived" about a row that came back active.
func FormatArchiveState(session Session) string {
	if session.Archived {
		return "archived " + FormatSession(session) + releasedNote(session.ReleasedTasks)
	}
	return "restored " + FormatSession(session)
}

// FormatKilled is kill_session's line, and the CLI kill's.
func FormatKilled(session Session) string {
	return "killed " + FormatSession(session) + releasedNote(session.ReleasedTasks)
}

// releasedNote says how many task claims an end handed back, so the caller
// that ended a worker knows its tasks are up for claiming again. Nothing at
// all when there were none, which is most ends.
func releasedNote(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "\nreleased 1 in-progress task back to pending"
	}
	return fmt.Sprintf("\nreleased %d in-progress tasks back to pending", n)
}

// FormatSessionScreen leads with the digest, because the questions a reader
// has -- has it finished, is it stuck on something -- are answered there, and
// a reader that has them answered can stop reading. The output follows, and
// is included for pane and delta reads.
func FormatSessionScreen(screen SessionScreen) string {
	var parts []string
	if screen.Digest.Status != "" {
		parts = append(parts, "status: "+screen.Digest.Status)
	}
	if screen.Digest.Question != "" {
		parts = append(parts, "waiting on:\n"+screen.Digest.Question)
	}
	if screen.Digest.Next != "" {
		parts = append(parts, "next:\n"+screen.Digest.Next)
	}
	if screen.Digest.RelayAsk != nil {
		parts = append(parts, "relay_ask (pass as is to your own AskUserQuestion to put it to your user):\n"+
			screen.Digest.RelayAsk.JSON())
	}
	if approval := screen.Digest.NativeApproval; approval != nil {
		parts = append(parts, "native approval:\n"+approval.Screen+"\n\n"+approval.Instruction())
	}
	if result := screen.Digest.ApprovalOutcome; result != nil {
		parts = append(parts, fmt.Sprintf("approval %s: %s (%s)", result.Ref, result.State, result.Evidence))
	}
	if screen.Digest.Result != "" {
		parts = append(parts, "last said:\n"+screen.Digest.Result)
	}
	if screen.Degraded != "" {
		parts = append(parts, "note: "+screen.Degraded)
	}
	switch {
	case screen.Mode == ReadDigestView:
	case screen.Output == "" && screen.Mode == ReadDeltaView:
		parts = append(parts, "nothing new since your last read")
	case screen.Output == "":
		parts = append(parts, "session screen is empty")
	case screen.Mode == ReadDeltaView:
		parts = append(parts, "since your last read:\n"+screen.Output)
	default:
		parts = append(parts, "screen:\n"+screen.Output)
	}
	if screen.Cursor != "" {
		parts = append(parts, "cursor: "+screen.Cursor)
	}
	return strings.Join(parts, "\n\n")
}

func FormatSendResult(result SendResult, targetID string) string {
	if result.Relayed && result.MessageID == 0 {
		return fmt.Sprintf("relayed; the extension that launched this session took it, and nothing was queued for session %s", targetID)
	}
	text := fmt.Sprintf("queued message %d for session %s at position %d", result.MessageID, targetID, result.QueuePosition)
	if result.Restored != "" {
		text = result.Restored + ", and " + text
	}
	if result.Superseded == 1 {
		text += ", replacing one of yours still queued"
	} else if result.Superseded > 1 {
		text += fmt.Sprintf(", replacing %d of yours still queued", result.Superseded)
	}
	if !result.ManagerAwake {
		text += "; Gate Inbox is not running, so it waits until the user opens it"
	}
	// A queued message is one the recipient has not seen, and a sender that
	// reads the line above as a handoff tells its user the work was passed
	// on when nothing has reached the other agent yet.
	if result.Interrupt {
		text += "; its current turn is interrupted first unless a dialog is showing"
	}
	text += ". It has not reached the agent yet; message_status says delivered once it is in the agent's prompt"
	for _, handled := range result.Handled {
		text += fmt.Sprintf(". Extension %s: %s", handled.Extension, handled.Result)
	}
	if result.Attestation != "" {
		text += fmt.Sprintf(". It carries relay attestation %s: your user's answer, checked in your own transcript; "+
			"the child's hook spends it once", result.Attestation)
	}
	// Last, because it is the part a sender has to act on: everything above
	// says the send worked, and this says the message is not going anywhere
	// yet and what would move it.
	if result.Held != "" {
		text += ". It is held rather than waiting its turn: " + result.Held
	}
	return text
}

func FormatMessageState(state MessageState) string {
	text := fmt.Sprintf("message %d to session %s is %s", state.MessageID, state.SessionID, state.State)
	if state.Interrupt {
		text += " (sent with interrupt)"
	}
	if state.DeliveredAt != "" {
		text += " (delivered " + state.DeliveredAt + ")"
	}
	if state.Reason != "" {
		text += ": " + state.Reason
	}
	return text
}

func FormatWaitResult(result WaitResult) string {
	if receipt := result.Receipt; receipt != nil {
		text := fmt.Sprintf("message %d to session %s is %s after %s", receipt.MessageID, receipt.SessionID, receipt.State, result.Waited)
		if result.Outcome == WaitTimedOut {
			text = "timed out: " + text
		}
		if receipt.Reason != "" {
			text += ": " + receipt.Reason
		}
		if receipt.Reply != nil {
			text += fmt.Sprintf("\nExplicit reply %d from agent session %s: %q",
				receipt.Reply.MessageID, receipt.SessionID, receipt.Reply.Body)
		}
		return text
	}
	text := fmt.Sprintf("%s is %s after %s", FormatSession(result.Session), result.Session.Status, result.Waited)
	switch result.Outcome {
	case WaitTimedOut:
		text = "timed out: " + text
	case WaitDied:
		text = "the session died before reaching any awaited state: " + text
	}
	if !result.ManagerAwake {
		text += "; Gate Inbox is not running, so this status is the last one it recorded"
	}
	if result.Digest != nil {
		text += "\n\n" + FormatSessionScreen(SessionScreen{
			Mode: ReadDigestView, Digest: *result.Digest, Cursor: result.Cursor, Degraded: result.Degraded,
		})
	} else if result.Degraded != "" {
		text += "\n\nnote: " + result.Degraded
	}
	if len(result.Standing) < 2 {
		return text
	}
	// The rest of the set, in one answer. A parent told only that child
	// three finished has to spend a list to learn what the other four are
	// doing, which is the cost this whole call exists to remove.
	reached, working, died := 0, 0, 0
	for _, standing := range result.Standing {
		switch standing.Outcome {
		case WaitReached:
			reached++
		case WaitDied:
			died++
		default:
			working++
		}
	}
	text += fmt.Sprintf("\n%d of %d reached, %d still working, %d died", reached, len(result.Standing), working, died)
	for _, standing := range result.Standing {
		text += fmt.Sprintf("\n- [%s] %s is %s", standing.Outcome, FormatSession(standing.Session), standing.Session.Status)
	}
	return text
}

func FormatTask(task Task) string {
	line := fmt.Sprintf("%s (%s) [%s]", task.Title, task.ID, task.State)
	if task.OwnerName != "" {
		line += " held by " + task.OwnerName
	}
	if task.Assignee != "" {
		line += " assigned to " + nameOr(task.AssigneeName, task.Assignee)
	}
	if task.Blocked {
		line += " blocked on " + strings.Join(task.BlockedBy, ", ")
	}
	// The id goes with the name, since it is what created_by filters on
	// and it still names a creator whose row is gone.
	switch {
	case task.CreatorName != "":
		line += fmt.Sprintf(" created by %s (%s)", task.CreatorName, task.CreatedBy)
	case task.CreatedBy != "":
		line += " created by " + task.CreatedBy
	}
	if task.Note != "" {
		line += "; note: " + oneLine(task.Note, taskNoteExcerptBytes)
	}
	return line
}

// taskNoteExcerptBytes is how much of a finish note a task's row shows in
// text. The note is up to MaxTaskNoteBytes, and a list of finished work
// read as text is a list of rows; the structured reply, and include_body,
// carry it whole.
const taskNoteExcerptBytes = 160

// FormatTaskFinish is a finish as text: the task with its note whole, what
// the finish made claimable, and whether the creator was told.
func FormatTaskFinish(finish TaskFinish) string {
	task := finish.Task
	task.Note = ""
	lines := []string{"finished " + FormatTask(task)}
	if finish.Task.Note != "" {
		lines = append(lines, "note: "+finish.Task.Note)
	}
	for _, dep := range finish.Unblocked {
		lines = append(lines, "now claimable: "+FormatTask(dep))
	}
	switch {
	case finish.Notified != "":
		lines = append(lines, "told its creator "+finish.Notified)
	case finish.NotNotified != "":
		lines = append(lines, "did not tell its creator: "+finish.NotNotified)
	}
	return strings.Join(lines, "\n")
}

// FormatTaskDeletion is a delete as text, with the dependents it unblocked.
func FormatTaskDeletion(deletion TaskDeletion) string {
	lines := []string{"deleted " + FormatTask(deletion.Task)}
	for _, dep := range deletion.Unblocked {
		lines = append(lines, "now claimable: "+FormatTask(dep))
	}
	return strings.Join(lines, "\n")
}

// maxPrunedRows bounds the rows a prune prints; the structured reply
// carries every one.
const maxPrunedRows = 50

// FormatTaskPrune is a prune as text: the count, then each task's row.
func FormatTaskPrune(prune TaskPrune) string {
	verb := "deleted"
	if prune.DryRun {
		verb = "would delete"
	}
	head := fmt.Sprintf("%s %d stale %s: pending, older than %d days, created by a session that is archived, deleted or unrecorded",
		verb, prune.Count, plural(prune.Count, "task", "tasks"), prune.OlderThanDays)
	if prune.DryRun {
		head += "; dry run, nothing was deleted"
	}
	lines := []string{head}
	lines = append(lines, prunedRows(prune.Tasks)...)
	if len(prune.Kept) > 0 {
		lines = append(lines, fmt.Sprintf("kept %d stale %s a task in progress depends on:", len(prune.Kept), plural(len(prune.Kept), "task", "tasks")))
		lines = append(lines, prunedRows(prune.Kept)...)
	}
	for _, dep := range prune.Unblocked {
		lines = append(lines, "now claimable: "+FormatTask(dep))
	}
	return strings.Join(lines, "\n")
}

// prunedRows is the tasks as list rows, up to maxPrunedRows.
func prunedRows(tasks []Task) []string {
	lines := make([]string, 0, min(len(tasks), maxPrunedRows)+1)
	for i, task := range tasks {
		if i == maxPrunedRows {
			lines = append(lines, fmt.Sprintf("(and %d more)", len(tasks)-i))
			break
		}
		lines = append(lines, "- "+FormatTask(task))
	}
	return lines
}

func FormatTaskList(list TaskList) string {
	if len(list.Tasks) == 0 {
		// Said outright, because the default leaves finished work out and an
		// empty answer would otherwise read as an empty list.
		return "no tasks matched; done tasks are left out unless asked for"
	}
	lines := make([]string, 0, len(list.Tasks)+1)
	for _, task := range list.Tasks {
		line := "- " + FormatTask(task)
		if task.Mine {
			line += "; yours"
		}
		lines = append(lines, line)
		// A body is only present when the caller asked for it, and then it
		// belongs under its own row rather than in the structured half alone.
		if task.Body != "" {
			lines = append(lines, "  "+strings.ReplaceAll(task.Body, "\n", "\n  "))
		}
		// Asking for bodies is asking for the full text, and the row above
		// carried only the start of the note.
		if list.Bodies && len(task.Note) > taskNoteExcerptBytes {
			lines = append(lines, "  note: "+strings.ReplaceAll(task.Note, "\n", "\n  "))
		}
	}
	if list.Truncated {
		lines = append(lines, fmt.Sprintf("(%d of %d matching tasks; narrow state or mine, or raise limit)", list.Returned, list.Matched))
	}
	return strings.Join(lines, "\n")
}

func FormatReservation(reservation Reservation) string {
	line := fmt.Sprintf("%s (%s) held by %s for %s", reservation.Pattern, reservation.Mode, reservation.Holder, reservation.ExpiresIn)
	if reservation.Note != "" {
		line += ": " + reservation.Note
	}
	return line
}

func FormatReservations(reservations []Reservation) string {
	if len(reservations) == 0 {
		return "no files are reserved"
	}
	lines := make([]string, 0, len(reservations))
	for _, reservation := range reservations {
		line := "- " + FormatReservation(reservation)
		if reservation.Mine {
			line += "; yours"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func FormatReserveResult(result ReserveResult) string {
	lines := make([]string, 0, len(result.Reserved)+len(result.Conflicts)+1)
	for _, reservation := range result.Reserved {
		lines = append(lines, "reserved "+reservation.Pattern)
	}
	if len(result.Conflicts) > 0 {
		lines = append(lines, "conflicts with leases already held; message the holder before editing:")
		for _, conflict := range result.Conflicts {
			lines = append(lines, "- "+FormatReservation(conflict))
		}
	}
	return strings.Join(lines, "\n")
}

func FormatReleased(count int) string {
	return fmt.Sprintf("released %d reservation(s)", count)
}

func FormatGroupRemoval(removal GroupRemoval) string {
	line := fmt.Sprintf("deleted %s", strings.Join(removal.Removed, ", "))
	if len(removal.Moved) > 0 {
		line += fmt.Sprintf("; %d session(s) moved to the root group: %s",
			len(removal.Moved), strings.Join(removal.Moved, ", "))
	}
	return line
}

func FormatGroupList(groups []Group) string {
	if len(groups) == 0 {
		return "no groups; sessions live in the root"
	}
	lines := make([]string, 0, len(groups))
	for _, group := range groups {
		line := fmt.Sprintf("- %s; sessions=%d", group.Path, group.Sessions)
		if group.Directory != "" {
			line += "; directory=" + group.Directory
		}
		if group.Pinned {
			line += "; pinned"
		}
		if group.Archived {
			line += "; archived"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func FormatParkResult(result ParkResult) string {
	verb := "parked"
	if result.DryRun {
		verb = "dry run: would park"
	}
	head := fmt.Sprintf("%s %d session(s); unpark will revive %d", verb, len(result.Parked), result.Owed)
	if n := result.OwedDormant; n > 0 {
		head = fmt.Sprintf("%s %d session(s); unpark will revive all %d: the %d with work in flight first, told to continue where interrupted, then the %d at rest with nothing sent",
			verb, len(result.Parked), result.Owed, result.Owed-n, n)
	}
	lines := []string{head}
	for _, session := range result.Parked {
		lines = append(lines, "- "+FormatSession(session))
	}
	if n := len(result.Hibernated); n > 0 {
		hibernated := "hibernated"
		if result.DryRun {
			hibernated = "would hibernate"
		}
		lines = append(lines, fmt.Sprintf("%s %d session(s) idle at least %s instead of parking them: they stay on the board and wake on their next message", hibernated, n, result.HibernateAfter))
		for _, session := range result.Hibernated {
			lines = append(lines, "- "+FormatSession(session))
		}
	}
	if result.Promoted > 0 {
		lines = append(lines, fmt.Sprintf("%d of those were adopted panes, now owned rows: unpark restarts them as gi_ sessions, not in the windows they borrowed", result.Promoted))
	}
	if result.Recovered > 0 {
		lines = append(lines, fmt.Sprintf("%d of those were gi_ sessions with no board row and were given one", result.Recovered))
	}
	if len(result.Orphans) > 0 {
		lines = append(lines, fmt.Sprintf("left %d gi_ session(s) running whose agent could not be identified, so nothing records them for unpark: %s",
			len(result.Orphans), strings.Join(result.Orphans, ", ")))
	}
	if result.Terminals > 0 {
		lines = append(lines, fmt.Sprintf("left %d terminal(s) running: a shell has nothing to resume", result.Terminals))
	}
	if result.Self {
		lines = append(lines, "left this session running")
	}
	if len(result.Working) > 0 {
		lines = append(lines, fmt.Sprintf("%d stopped mid-turn or on a background shell; unpark tells them to continue: %s", len(result.Working), strings.Join(result.Working, ", ")))
	}
	for _, warning := range result.Warnings {
		lines = append(lines, "warning: "+warning)
	}
	for _, failure := range result.Errors {
		lines = append(lines, "failed: "+failure)
	}
	return strings.Join(lines, "\n")
}

func FormatUnparkResult(result UnparkResult) string {
	lines := []string{fmt.Sprintf("revived %d session(s); %d still parked", len(result.Revived), result.Owed)}
	for _, session := range result.Revived {
		lines = append(lines, "- "+FormatSession(session))
	}
	if len(result.Nudged) > 0 {
		lines = append(lines, fmt.Sprintf("%d were mid-turn when parked and were told to continue: %s", len(result.Nudged), strings.Join(result.Nudged, ", ")))
	}
	if result.Continued > 0 {
		lines = append(lines, fmt.Sprintf("%d revived with the tool's continue command: no conversation id was captured, so they may resume the wrong conversation", result.Continued))
	}
	if result.AlreadyRunning > 0 {
		lines = append(lines, fmt.Sprintf("%d already running, dropped from the set", result.AlreadyRunning))
	}
	if result.Gone > 0 {
		lines = append(lines, fmt.Sprintf("%d deleted or archived since, dropped from the set", result.Gone))
	}
	for _, failure := range result.Errors {
		lines = append(lines, "failed, kept for a retry: "+failure)
	}
	return strings.Join(lines, "\n")
}

// FormatAnswer says what the answer did, in one line: the option it landed
// on, or that it was typed. A caller that picked an option nobody offered
// gets to see that its words went in as words.
func FormatAnswer(answered AnsweredQuestion) string {
	if len(answered.Answers) > 1 || (len(answered.Answers) == 1 && answered.Submitted) {
		parts := make([]string, 0, len(answered.Answers))
		for _, filled := range answered.Answers {
			label := fmt.Sprint(filled.Index)
			if filled.Header != "" {
				label += " " + filled.Header
			}
			part := fmt.Sprintf("%s: typed %q", label, filled.Answer)
			if filled.Selected != "" {
				part = fmt.Sprintf("%s: picked %q", label, filled.Selected)
				if !strings.EqualFold(strings.Join(strings.Fields(filled.Answer), " "), filled.Selected) {
					part += fmt.Sprintf(" for %q", filled.Answer)
				}
			}
			parts = append(parts, part)
		}
		line := fmt.Sprintf("answered %d question(s) of %s (%s) -- %s", len(answered.Answers),
			answered.Name, answered.SessionID, strings.Join(parts, "; "))
		if answered.Verified {
			line += "; read back from " + answered.readSource() + " as given"
		}
		switch {
		case answered.Submitted:
			line += "; submitted, so it has its answers"
		case answered.Standing > 0:
			line += fmt.Sprintf("; not submitted: %d question(s) still stand", answered.Standing)
		default:
			line += "; every question has an answer but it was not submitted"
		}
		return line
	}
	line := fmt.Sprintf("answered %s (%s) by typing", answered.Name, answered.SessionID)
	if answered.Selected != "" {
		line = fmt.Sprintf("answered %s (%s) with option %q", answered.Name, answered.SessionID, answered.Selected)
	}
	switch {
	case answered.Verified:
		line += "; read back from " + answered.readSource() + " as given"
	case answered.readFrom != "":
		line += "; not read back yet: " + answered.readFrom + " records the answers once the dialog is submitted"
	default:
		line += "; not read back, because this dialog draws no record of the answer it took"
	}
	if answered.Standing > 0 {
		line += fmt.Sprintf("; %d more question(s) in the same dialog still stand", answered.Standing)
	}
	if answered.Submitted {
		line += "; that was the last question, so the dialog was submitted"
	}
	return line
}

func (a AnsweredQuestion) readSource() string {
	if a.readFrom != "" {
		return a.readFrom
	}
	return "its screen"
}

// ForModel is a as answer_session hands it to the parent that answered. The
// parent read the question before answering it, and a relayed one went to
// its user word for word, so echoing it back cost a call about 1 KB and told
// it nothing. Questions is dropped too once none stands; while one does, it
// is what the parent answers next.
func (a AnsweredQuestion) ForModel() AnsweredQuestion {
	a.Question = ""
	if a.Standing == 0 {
		a.Questions = nil
	}
	return a
}

// FormatHibernateResult is hibernate's report: what it stopped, and for a
// sweep what it left running and why.
func FormatHibernateResult(result HibernateResult) string {
	verb := "hibernated"
	if result.DryRun {
		verb = "dry run: would hibernate"
	}
	lines := []string{fmt.Sprintf("%s %d session(s); each wakes on its conversation when a message arrives for it", verb, len(result.Hibernated))}
	for _, session := range result.Hibernated {
		lines = append(lines, "- "+FormatSession(session))
	}
	if len(result.Held) > 0 {
		lines = append(lines, fmt.Sprintf("left running (%d):", len(result.Held)))
		for _, held := range result.Held {
			lines = append(lines, "- "+held)
		}
	}
	for _, failure := range result.Errors {
		lines = append(lines, "error: "+failure)
	}
	return strings.Join(lines, "\n")
}
