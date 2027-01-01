package ui

// The key map's catalog. Every row that is about a binding names the action
// rather than the key, so the screen prints what is bound now and the rebind
// cursor has something to land on; the rows that are about a glyph, a mouse
// gesture or a field in a form stay literal, because none of those is a
// binding anybody can move.
//
// A row names exactly one action. The combined rows this screen used to
// carry ("↑↓ / jk", "x / X") read well and rebind badly -- the cursor lands
// on one row and has two bindings to choose between -- so where the catalog
// has two actions, this has two rows.

import "github.com/usestring/gate-inbox/internal/keymap"

// helpRow is one line of the key map: a binding, or a note about the ones
// around it.
type helpRow struct {
	// ctx and action name the binding. A row that carries one prints the key
	// bound to it now and can be rebound from this screen.
	ctx    keymap.Context
	action keymap.Action
	// key is the literal for a row that is not a binding: a glyph, a mouse
	// gesture, a field key inside a form.
	key  string
	text string
}

// bound is a row about a binding.
func bound(ctx keymap.Context, action keymap.Action, text string) helpRow {
	return helpRow{ctx: ctx, action: action, text: text}
}

// listRow is bound for the list, which is most of them.
func listRow(action keymap.Action, text string) helpRow {
	return bound(keymap.ContextList, action, text)
}

// lit is a row whose key is not a binding.
func lit(key, text string) helpRow { return helpRow{key: key, text: text} }

// note is a row with no key at all: prose about the rows around it.
func note(text string) helpRow { return helpRow{text: text} }

// helpSection is one context's bindings, titled for the thing the keys act
// on.
type helpSection struct {
	title string
	rows  []helpRow
}

// selfEvident are the bindings the key map leaves out: plain arrows move
// the cursor, and a row saying so is a row the operator has to read past.
// They stay rebindable in keys.toml.
var selfEvident = map[keymap.Context]map[keymap.Action]bool{
	keymap.ContextList:       {keymap.CursorUp: true, keymap.CursorDown: true, keymap.StepIn: true, keymap.StepOut: true},
	keymap.ContextNameSweep:  {keymap.CursorUp: true, keymap.CursorDown: true},
	keymap.ContextWelcome:    {keymap.CursorUp: true, keymap.CursorDown: true},
	keymap.ContextReviews:    {keymap.CursorUp: true, keymap.CursorDown: true},
	keymap.ContextReviewPage: {keymap.CursorUp: true, keymap.CursorDown: true},
	keymap.ContextApprovals:  {keymap.CursorUp: true, keymap.CursorDown: true},
}

func helpSections() []helpSection {
	focus := keymap.ContextFocus
	return []helpSection{
		{title: "common: the list", rows: []helpRow{
			listRow(keymap.Open, "focus the session: keys reach the agent, the list stays on screen"),
			listRow(keymap.Attach, "attach: leave the list, fill the terminal with this pane"),
			listRow(keymap.QuickInput, "hotkeys: send a snippet to the session without entering it"),
			listRow(keymap.Priority, "priority: steps high → low → none (tiers set in Settings)"),
			listRow(keymap.Mute, "mute / unmute: keep it out of triage until unmuted"),
			listRow(keymap.Snooze, "snooze: mute it for 1h → 4h → 1d → off, or until it asks or errors"),
			listRow(keymap.FollowUpNow, "run its scheduled follow-up now, waking it with its note"),
			listRow(keymap.FollowUpStop, "cancel its scheduled follow-up"),
			listRow(keymap.UnmuteAll, "unmute every muted session listed"),
			listRow(keymap.OpenLastURL, "open the most recent link the session showed"),
			listRow(keymap.PickReference, "list the PRs and tickets the session mentioned, to open one"),
			listRow(keymap.CopyJev, "copy what the classifier selects for you (experimental Smart copy)"),
			listRow(keymap.RunJev, "run the next command the classifier finds for you (Smart copy)"),
			listRow(keymap.LastPane, "back to the previous pane; again walks further back"),
			listRow(keymap.Rescind, "undo the latest submission while its turn is active"),
			listRow(keymap.NewSessionPick, "new session here: asks the agent; new session form asks everything"),
			listRow(keymap.NewSession, "quick new session: starts the agent settings names, asking only on ask"),
			listRow(keymap.Dismiss, "skip"),
			listRow(keymap.Archive, "kill it: close the pane and file the row"),
			listRow(keymap.Search, "words in any order, \"quote\" a phrase; tab title-only, esc closes"),
			listRow(keymap.Triage, "triage: this group as one queue, head first"),
			listRow(keymap.Settings, "settings"),
			listRow(keymap.QuickActions, "quick actions: type what you want, ↵ runs it, and it shows the key"),
			listRow(keymap.RemoteSessions, "browse and attach to sessions on configured SSH hosts"),
			listRow(keymap.Help, "this key map, where a binding is changed"),
			listRow(keymap.Quit, "quit (sessions keep running)"),
		}},
		{title: "common: enter the next session", rows: []helpRow{
			listRow(keymap.PreviousPane, "previous pane in list order, from any screen; wraps"),
			listRow(keymap.NextPane, "next pane in list order, from any screen; wraps"),
			listRow(keymap.JumpAttention, "waiting on you"),
			listRow(keymap.HandOver, "hand over to the next in line (triage or leave behavior set to next)"),
			note("one key per state lives under advanced, unbound"),
		}},
		{title: "common: inside a session", rows: []helpRow{
			note("typing goes straight to the agent, every letter of it"),
			bound(focus, keymap.Leave, "back to the list, ending a triage drain"),
			bound(focus, keymap.HandOver, "hand over: the next session or pull request, in triage and out"),
			bound(focus, keymap.LeaveHard, "back to the list, always stopping there"),
			bound(focus, keymap.QuickInput, "hotkey menu: send a snippet without leaving"),
			bound(focus, keymap.Dismiss, "skip"),
			bound(focus, keymap.Rescind, "undo the latest submission while its turn is active"),
			bound(focus, keymap.Attach, "attach: the pane takes the terminal"),
			bound(focus, keymap.Archive, "kill it and file the row"),
			bound(focus, keymap.Priority, "cycle priority: high → low → none (tiers set in Settings)"),
			bound(focus, keymap.LowerPriority, "lower session priority in triage"),
			bound(focus, keymap.Mute, "mute / unmute: keep it out of triage until unmuted"),
			bound(focus, keymap.Snooze, "snooze: mute it for 1h → 4h → 1d → off, or until it asks or errors"),
			bound(focus, keymap.UnmuteAll, "unmute every muted session listed"),
			bound(focus, keymap.RestoreAll, "restore every dead session listed"),
			bound(focus, keymap.Help, "this key map, in place: only this chord reaches it here"),
		}},
		{title: "advanced: the list", rows: []helpRow{
			note("rows marked — ship unbound: run them from quick actions"),
			note("or rebind them on this screen"),
			listRow(keymap.CursorTop, "jump to the top of the list"),
			listRow(keymap.CursorBottom, "jump to the bottom"),
			listRow(keymap.JumpWaiting, "enter the next waiting session"),
			listRow(keymap.JumpFinished, "enter the next finished session"),
			listRow(keymap.JumpErrored, "enter the next errored or dead session"),
			listRow(keymap.JumpIdle, "enter the next idle session"),
			listRow(keymap.JumpWorking, "enter the next working session or background shell"),
			note("tab above walks the whole queue already"),
			listRow(keymap.JumpPane, "find a listed pane by name and focus it"),
			listRow(keymap.ReorderUp, "reorder the row up: swap with the visible sibling above"),
			note("reordering is manual order: triage and sorted views refuse it"),
			listRow(keymap.ReorderDown, "reorder the row down: swap with the visible sibling below"),
			listRow(keymap.PreviewUp, "scroll the preview up"),
			listRow(keymap.PreviewDown, "scroll the preview down"),
			listRow(keymap.PreviewPageUp, "scroll the preview a page up"),
			listRow(keymap.PreviewPageDown, "scroll the preview a page down"),
			listRow(keymap.PreviewTop, "the preview's oldest history"),
			listRow(keymap.PreviewBottom, "back to the preview's live bottom"),
			note("scrolling past either end moves to the adjacent row"),
			listRow(keymap.NewSessionForm, "the full form: name, CLI, directory, first task"),
			listRow(keymap.NewGroup, "new group"),
			listRow(keymap.NewTerminal, "new terminal tab: a shell under the selected agent, or in the group"),
			lit("1-9", "jump to the group with that number, 0 for root"),
			note("the next digit walks in: 2 then 1 is the subgroup numbered 2.1"),
			listRow(keymap.ClearSearch, "clear the search: delete the field's text (ctrl+u wipes it)"),
			listRow(keymap.LegendPeek, "peek at every key available for this row"),
			listRow(keymap.StatusFilter, "filter to what needs attention (waiting, finished, errored)"),
			listRow(keymap.ToolFilter, "filter to one CLI's sessions, or show all"),
			note("in triage, answering hands a session over and opens the next;"),
			note("turning settings' triage auto proceed off keeps you in the session"),
			listRow(keymap.ShowAllWork, "show all of a session's pull requests and tickets"),
			listRow(keymap.ArchivedView, "archived view: killed rows wait 7 days; restore brings one back"),
			listRow(keymap.EmptyGroups, "hide / show empty groups"),
			listRow(keymap.RecentSort, "sort each group by your last interaction, or back to the prior order"),
			listRow(keymap.FoldAll, "fold / unfold every group and every session's work"),
			listRow(keymap.Resize, "resize the split (←→ or hl, or drag; ↵ commits, esc cancels)"),
			listRow(keymap.NameSweep, "name sweep: ask idle, warm adopted panes to name themselves"),
			listRow(keymap.IngestReviews, "fetch the reviews asked of you on GitHub onto the Reviews tab"),
			listRow(keymap.RefillReviewBatch, "refresh the review batch with GitHub and pull in the next reviews"),
			listRow(keymap.ReviewsTab, "switch between Sessions and Reviews"),
			listRow(keymap.CombinedViews, "show Sessions and Reviews together"),
			listRow(keymap.FoldRailSessions, "with both shown, collapse / expand Sessions, or click its heading"),
			listRow(keymap.FoldRailReviews, "with both shown, collapse / expand Reviews, or click its heading"),
			listRow(keymap.ApprovalsView, "approvals: every Approval question waiting, answered together"),
			listRow(keymap.TriageContent, "cycle triage: sessions, reviews, or both"),
			listRow(keymap.RefreshCLIs, "re-detect installed CLIs; pickers gray out the ones not on PATH"),
			listRow(keymap.TakeOver, "take over the adopted panes now; busy ones once they go idle"),
			listRow(keymap.BringIn, "bring an outside pane in: resumed as a board session once idle"),
			listRow(keymap.LeaveOut, "leave an outside pane off the board; it keeps running"),
			listRow(keymap.ToggleChrome, "hide / show the key hints along the foot"),
			listRow(keymap.ToggleRail, "hide / show the list beside the pane: the board, under a key"),
			listRow(keymap.FoldRailDetails, "collapse / expand the details panel under the list, or click it"),
			listRow(keymap.FoldRailSystem, "collapse / expand the system panel under the list, or click it"),
			listRow(keymap.ExpandRecovery, "expand / shrink the recovery card over the pane"),
			listRow(keymap.QuotaGraph, "pin a quota graph: spend per hour → stop-now → close; hover opens it"),
			note("w on this key map, or settings, reopens the welcome guide"),
			note("settings: \"on reopen\" sets what startup does with sessions that died"),
			note("settings: \"outside panes\" can take adopted panes over unasked"),
			note("settings: \"claude code setup\" keeps the board in claude's own config"),
			note("to stop sessions: gate-inbox park, and unpark to bring them back"),
			note("to leave for good: the README's \"Stop using it\" section"),
		}},
		{title: "advanced: session under the cursor", rows: []helpRow{
			note("settings swap what focus and attach do"),
			note("an archived row cannot be focused: attach reaches it, restore revives"),
			listRow(keymap.ToggleConversation, "show full or shortened messages"),
			listRow(keymap.Fork, "fork it into a new session in the same group"),
			listRow(keymap.Migrate, "migrate it to another CLI: a new session there reads its transcript"),
			listRow(keymap.RenameSelf, "rename it after the conversation running in it"),
			listRow(keymap.Rename, "rename it yourself, and re-pick its tool"),
			listRow(keymap.Move, "move it to a group, or a terminal into a session"),
			listRow(keymap.Restart, "restart it on an empty context (same name, group, dir, tool)"),
			listRow(keymap.RestartWith, "restart it with extra flags (same row, fresh context, plus flags)"),
			listRow(keymap.ArchiveAll, "kill every session listed (asks for a tick)"),
			listRow(keymap.Revive, "revive it, or restart a live one on the conversation it is on"),
			listRow(keymap.ReviveAll, "revive every dead session"),
			listRow(keymap.WakeAll, "wake every hibernated session listed, each on its conversation"),
			listRow(keymap.SwitchAccount, "switch account; migrates context over its tier's cutoff"),
			listRow(keymap.Restore, "restore it out of the archive (and revive it)"),
			listRow(keymap.RestoreAll, "restore every dead session listed, archived ones included"),
			listRow(keymap.UndoArchive, "undo archive: bring back what the last kill filed away"),
			note("a row left in the archive is deleted for good after 7 days"),
		}},
		{title: "advanced: group under the cursor", rows: []helpRow{
			listRow(keymap.Open, "fold / unfold"),
			listRow(keymap.RenameSelf, "edit it: name, parent, default path"),
			listRow(keymap.Move, "move it, with its whole subtree, under another group"),
			listRow(keymap.Archive, "kill the subtree"),
			listRow(keymap.Restore, "restore the subtree out of the archive"),
		}},
		{title: "advanced: hotkey menu", rows: []helpRow{
			note("Snippets only, no text box: type in a focused session."),
			lit("a-z § ±", "send the snippet on that key"),
			lit("↑↓", "on the list, switch the target session"),
			lit("space esc", "close"),
		}},
		{title: "advanced: inside a session", rows: []helpRow{
			bound(focus, keymap.BackAtPrompt, "Left/Right at prompt edges: list; triage: finished Right next"),
			bound(focus, keymap.Dismiss, "skip"),
			bound(focus, keymap.ToggleConversation, "switch conversation / terminal"),
			bound(focus, keymap.LastPane, "back to the previous pane; again walks further back"),
			bound(focus, keymap.JumpPane, "find a listed pane and focus it"),
			bound(focus, keymap.ToggleChrome, "hide / show the key hints along the foot; the pane takes the rows"),
			bound(focus, keymap.ToggleRail, "hide / show the list beside the pane; the pane takes the columns"),
			bound(focus, keymap.FoldRailDetails, "collapse / expand the details panel under the list"),
			bound(focus, keymap.FoldRailSystem, "collapse / expand the system panel under the list"),
			bound(focus, keymap.ExpandRecovery, "expand / shrink the recovery card over the pane"),
			bound(focus, keymap.QuotaGraph, "pin a quota graph: spend per hour → stop-now → close"),
			bound(focus, keymap.Archive, "kill it and advance to the next session in triage"),
			bound(focus, keymap.NewSessionPick, "new session here, asks which agent (a chord: letters reach the agent)"),
			bound(focus, keymap.NewSession, "quick new session: the agent settings names, asking only on ask"),
			bound(focus, keymap.ReviewsTab, "switch between Sessions and Reviews"),
			bound(focus, keymap.CombinedViews, "show Sessions and Reviews together"),
			bound(focus, keymap.FoldRailSessions, "with both shown, collapse / expand Sessions in the list"),
			bound(focus, keymap.FoldRailReviews, "with both shown, collapse / expand Reviews in the list"),
			bound(focus, keymap.ApprovalsView, "leave and open the Approvals view"),
			bound(focus, keymap.TriageContent, "cycle triage: sessions, reviews, or both"),
			bound(focus, keymap.Triage, "leave and triage this group as one queue"),
			bound(focus, keymap.Search, "leave and search the sessions"),
			bound(focus, keymap.QuickActions, "leave and open quick actions"),
			bound(focus, keymap.Settings, "leave and open settings"),
			bound(focus, keymap.NewGroup, "leave and start a new group"),
			bound(focus, keymap.NewTerminal, "leave and open a shell tab under this session"),
			bound(focus, keymap.ReviveAll, "leave and revive every dead session"),
			bound(focus, keymap.WakeAll, "leave and wake every hibernated session listed"),
			bound(focus, keymap.IngestReviews, "leave and fetch the reviews asked of you"),
			bound(focus, keymap.UndoArchive, "leave and bring back what the last kill filed away"),
			bound(focus, keymap.RenameSelf, "leave and rename it after its conversation"),
			bound(focus, keymap.PreviewPageUp, "scroll a page up"),
			bound(focus, keymap.PreviewPageDown, "scroll a page down"),
			bound(focus, keymap.CopySessionID, "copy the agent's session id"),
			bound(focus, keymap.OpenLastURL, "open the most recent link the session showed"),
			bound(focus, keymap.PickReference, "list the PRs and tickets the session mentioned, to open one"),
			bound(focus, keymap.CopyJev, "copy what the classifier selects for you (experimental Smart copy)"),
			bound(focus, keymap.RunJev, "run the next command the classifier finds for you (Smart copy)"),
			bound(focus, keymap.PreviewUp, "focused: scroll a step without a wheel"),
			bound(focus, keymap.PreviewDown, "focused: scroll a step down"),
			bound(focus, keymap.PreviewTop, "focused: oldest history"),
			bound(focus, keymap.PreviewBottom, "focused: back to the live bottom"),
			note("scrolling past either end leaves to the adjacent row"),
			note("in triage, answering hands the session over and opens the next"),
			note("turning settings' triage auto proceed off keeps you in the session"),
			lit("wheel", "focused: scroll the pane's history, type to catch up"),
			lit("drag", "focused: select pane text and copy it"),
			lit("double click", "focused: copy the word"),
			lit("triple click", "focused: copy the line"),
			lit("click", "focused: goes to the agent UI when it tracks the mouse"),
			lit(keymap.Display("alt+drag"), "focused: pass a whole drag to that agent UI"),
			note("every key this screen does not claim is typed into the agent, so a"),
			note("binding rebound onto a plain letter is a letter you can no longer type"),
		}},
		{title: "advanced: the name sweep", rows: []helpRow{
			bound(keymap.ContextNameSweep, keymap.Confirm, "run the sweep"),
			bound(keymap.ContextNameSweep, keymap.Cancel, "cancel it, or stop one that is sending"),
			bound(keymap.ContextNameSweep, keymap.PageUp, "scroll the plan a page up"),
			bound(keymap.ContextNameSweep, keymap.PageDown, "scroll the plan a page down"),
		}},
		{title: "advanced: a confirmation", rows: []helpRow{
			bound(keymap.ContextConfirm, keymap.Confirm, "go ahead"),
			bound(keymap.ContextConfirm, keymap.ConfirmAlways, "go ahead, and stop asking about it"),
			bound(keymap.ContextConfirm, keymap.Toggle, "answer the tick a destructive dialog asks for"),
			lit("k", "keep the children rather than ending them with the parent"),
			lit("esc", "any other key cancels"),
		}},
		{title: "advanced: a subscription limit", rows: []helpRow{
			lit("enter", "open the move to the selected agent, without launching it"),
			lit("tab", "pick another agent"),
			bound(keymap.ContextLimitSwitch, keymap.SwitchAccount, "open the switch to another subscription"),
			lit("esc", "dismiss it until the next limit"),
		}},
		{title: "advanced: approvals", rows: []helpRow{
			bound(keymap.ContextApprovals, keymap.Toggle, "select or unselect the question under the cursor"),
			bound(keymap.ContextApprovals, keymap.ApprovalApprove, "approve the selected (or the one under the cursor); asks first"),
			bound(keymap.ContextApprovals, keymap.Confirm, "go ahead with the approvals just asked for"),
			lit("a–e", "answer the question under the cursor with that option, approve or not"),
			bound(keymap.ContextApprovals, keymap.ApprovalSkip, "skip it: hidden here until its session asks something else"),
			bound(keymap.ContextApprovals, keymap.Open, "open its session"),
			bound(keymap.ContextApprovals, keymap.Refresh, "read the panes again"),
			bound(keymap.ContextApprovals, keymap.Close, "back to the sessions"),
		}},
		{title: "advanced: the review queue", rows: []helpRow{
			bound(keymap.ContextReviews, keymap.ReviewView, "open the review: why, brief and diff"),
			bound(keymap.ContextReviews, keymap.ReviewStart, "open the live review chat"),
			bound(focus, keymap.QuickActions, "show actions for the focused review chat"),
			bound(keymap.ContextReviews, keymap.ReviewAuthor, "ask the originating session about this pull request"),
			bound(keymap.ContextReviews, keymap.ReviewOpen, "open the pull request on GitHub"),
			bound(keymap.ContextReviews, keymap.ReviewDismiss, "remove it from the queue: a new ask queues it again"),
			bound(keymap.ContextReviews, keymap.ReviewMerge, "merge it on GitHub, after asking"),
			bound(keymap.ContextReviews, keymap.ReviewDraftToggle, "turn it into a draft, or mark it ready for review"),
			bound(keymap.ContextReviews, keymap.ReviewExplain, "ask its session to explain the pull request"),
			bound(keymap.ContextReviews, keymap.ReviewAddressComments, "ask its session to address the open review comments"),
			bound(keymap.ContextReviews, keymap.ReviewResolveConflicts, "ask its session to resolve the conflicts by merging the base in"),
			bound(keymap.ContextReviews, keymap.ReviewSplit, "ask its session how to split it, without splitting yet"),
			bound(keymap.ContextReviews, keymap.ReviewCloseSuperseded, "ask its session to close it unmerged as superseded, after you confirm"),
			bound(keymap.ContextList, keymap.Priority, "tier the session behind this pull request: high → low → none"),
			bound(keymap.ContextReviews, keymap.ReviewDifficulty, "set its difficulty by hand, or go back to the guess"),
			bound(keymap.ContextReviews, keymap.ReviewDifficultyFilter, "hand over only reviews up to a difficulty, or every one"),
			bound(keymap.ContextReviews, keymap.Refresh, "fetch new reviews"),
			bound(keymap.ContextReviews, keymap.Close, "back to the sessions"),
		}},
		{title: "advanced: the review queue, one pull request", rows: []helpRow{
			bound(keymap.ContextReviewPage, keymap.ReviewBrief, "the review: why it exists, its brief, checks and the diff"),
			bound(keymap.ContextReviewPage, keymap.ReviewConversation, "the conversation"),
			bound(keymap.ContextReviewPage, keymap.ReviewFiles, "the files changed, with review threads under their lines"),
			bound(keymap.ContextReviewPage, keymap.ReviewChecks, "the checks"),
			bound(keymap.ContextReviewPage, keymap.ReviewNextTab, "the next tab"),
			bound(keymap.ContextReviewPage, keymap.ReviewNextFile, "the next file"),
			bound(keymap.ContextReviewPage, keymap.ReviewPrevFile, "the previous file"),
			bound(keymap.ContextReviewPage, keymap.ReviewNextDraft, "select the next draft comment"),
			bound(keymap.ContextReviewPage, keymap.ReviewPrevDraft, "select the previous draft comment"),
			bound(keymap.ContextReviewPage, keymap.ReviewComment, "comment on the marked line"),
			bound(keymap.ContextReviewPage, keymap.ReviewKeepDraft, "keep the selected draft"),
			bound(keymap.ContextReviewPage, keymap.ReviewDropDraft, "drop the selected draft"),
			bound(keymap.ContextReviewPage, keymap.ReviewEditDraft, "rewrite the selected draft"),
			bound(keymap.ContextReviewPage, keymap.ReviewApprove, "approve, with the kept drafts"),
			bound(keymap.ContextReviewPage, keymap.ReviewRequestChanges, "request changes, with the kept drafts"),
			bound(keymap.ContextReviewPage, keymap.ReviewCommentOnly, "submit the kept drafts as a comment"),
			bound(keymap.ContextReviewPage, keymap.PageUp, "a page up"),
			bound(keymap.ContextReviewPage, keymap.PageDown, "a page down"),
			bound(keymap.ContextReviewPage, keymap.Top, "the top"),
			bound(keymap.ContextReviewPage, keymap.Bottom, "the bottom"),
			bound(keymap.ContextReviewPage, keymap.ReviewAsk, "ask the review session a question; the answer shows on the page"),
			bound(keymap.ContextReviewPage, keymap.ReviewStart, "open the live review chat"),
			bound(keymap.ContextReviewPage, keymap.ReviewAuthor, "return to the originating session to ask about this pull request"),
			bound(keymap.ContextReviewPage, keymap.ReviewOpen, "open this tab on GitHub; the diff from the review"),
			bound(keymap.ContextReviewPage, keymap.ReviewDismiss, "remove it from the queue and go back"),
			bound(keymap.ContextReviewPage, keymap.ReviewMerge, "merge it on GitHub, after asking"),
			bound(keymap.ContextReviewPage, keymap.ReviewDraftToggle, "turn it into a draft, or mark it ready for review"),
			bound(keymap.ContextReviewPage, keymap.ReviewExplain, "ask its session to explain the pull request"),
			bound(keymap.ContextReviewPage, keymap.ReviewAddressComments, "ask its session to address the open review comments"),
			bound(keymap.ContextReviewPage, keymap.ReviewResolveConflicts, "ask its session to resolve the conflicts by merging the base in"),
			bound(keymap.ContextReviewPage, keymap.ReviewSplit, "ask its session how to split it, without splitting yet"),
			bound(keymap.ContextReviewPage, keymap.ReviewCloseSuperseded, "ask its session to close it unmerged as superseded, after you confirm"),
			bound(keymap.ContextReviewPage, keymap.Refresh, "fetch it again"),
			bound(keymap.ContextReviewPage, keymap.Close, "back to the queue"),
		}},
		{title: "advanced: the welcome guide", rows: []helpRow{
			bound(keymap.ContextWelcome, keymap.Close, "close it"),
			bound(keymap.ContextWelcome, keymap.Help, "this key map"),
			bound(keymap.ContextWelcome, keymap.PageUp, "a page up"),
			bound(keymap.ContextWelcome, keymap.PageDown, "a page down"),
			bound(keymap.ContextWelcome, keymap.Top, "the top"),
			bound(keymap.ContextWelcome, keymap.Bottom, "the bottom"),
		}},
		{title: "advanced: settings", rows: []helpRow{
			lit("type", "filter by a setting's name or value"),
			lit("↑↓", "move between the matches"),
			lit("←→", "change the selected value"),
			lit("↵", "run the field's action (snippets, CLIs, guide, keys)"),
			lit("esc", "clear the filter before saving and closing"),
			note("settings also reopens the welcome guide and the key map"),
		}},
		{title: "advanced: dialogs", rows: []helpRow{
			lit("tab", "next field"),
			lit("ctrl+v", "in a prompt field, paste an image as a chip"),
			lit("↵", "confirm"),
			lit("esc", "cancel"),
		}},
	}
}

// legendSections is the glyph map the key map used to carry: the marks on a
// session row and the marks under it. It lives on its own screen now, one key
// off the key map, so readers hunting a binding stop reading past glyphs and
// readers hunting a glyph stop reading past bindings. Every row is literal:
// none of these is a binding anybody can move.
func legendSections() []helpSection {
	return []helpSection{
		{title: "legend: the mark on a session row", rows: []helpRow{
			lit("◐ working", "the agent is busy on a turn"),
			lit("◆ waiting", "blocked on you: a dialog, a permission ask, a question"),
			lit("● finished", "the turn ended; entering the session clears it to idle"),
			lit("○ idle", "nothing running"),
			lit("◎ waiting on sessions", "blocked on child results; resumes to synthesize them when they return"),
			lit("◒ background shell", "the turn ended with a shell, monitor or task still running; it may need your input"),
			lit("◍ pending", "offline: a send is held in the outbox until the network returns"),
			lit("◓ hibernating", "stopped to give its memory back; entering it or sending it a message wakes it on its conversation"),
			lit("✕ errored", "the tool reported an error, or the session is dead"),
			lit("◌ starting", "the pane is still launching"),
		}},
		{title: "legend: a pull request or ticket under a session", rows: []helpRow{
			lit("■ ◧ ◰", "a pull request: merged, open, checks running"),
			lit("▢ □", "a pull request: draft, closed"),
			lit("▣", "a pull request blocked on you"),
			lit("▲ ◭ △", "a ticket: done, started, not started"),
		}},
	}
}
