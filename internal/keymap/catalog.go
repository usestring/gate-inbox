package keymap

// The catalog is the defaults: every action the manager answers, the keys it
// answers on out of the box, and what to call it. It is the only place a key
// is written as a letter, and the order here is the order the key map screen
// reads in, so it is grouped the way the keys are learned rather than
// alphabetically.
//
// Adding a binding means adding a line here and one case in the handler that
// answers the action. Nothing else has to be told: the footer, the key map
// and the rebind screen all read this.

// List actions.
const (
	CursorUp        Action = "cursor_up"
	CursorDown      Action = "cursor_down"
	CursorTop       Action = "cursor_top"
	CursorBottom    Action = "cursor_bottom"
	Open            Action = "open"
	StepIn          Action = "step_in"
	StepOut         Action = "step_out"
	LastPane        Action = "last_pane"
	JumpPane        Action = "jump_pane"
	PreviousPane    Action = "previous_pane"
	NextPane        Action = "next_pane"
	JumpAttention   Action = "jump_attention"
	JumpWaiting     Action = "jump_waiting"
	JumpFinished    Action = "jump_finished"
	JumpErrored     Action = "jump_errored"
	JumpIdle        Action = "jump_idle"
	JumpWorking     Action = "jump_working"
	Attach          Action = "attach"
	ReorderUp       Action = "reorder_up"
	ReorderDown     Action = "reorder_down"
	PreviewUp       Action = "preview_scroll_up"
	PreviewDown     Action = "preview_scroll_down"
	PreviewPageUp   Action = "preview_page_up"
	PreviewPageDown Action = "preview_page_down"
	PreviewTop      Action = "preview_top"
	PreviewBottom   Action = "preview_bottom"

	// NewSession is the quick new-session key: it starts the CLI
	// new_session_agent names, and opens the CLI box only when that setting
	// is ask.
	NewSession     Action = "new_session"
	NewSessionForm Action = "new_session_form"
	// NewSessionPick is the new-session key that always asks: the CLI box,
	// whatever new_session_agent says.
	NewSessionPick Action = "new_session_pick"
	NewGroup       Action = "new_group"
	NewTerminal    Action = "new_terminal"
	Fork           Action = "fork"
	Migrate        Action = "migrate"
	TakeOver       Action = "take_over"
	BringIn        Action = "bring_in"
	LeaveOut       Action = "leave_out"

	Revive        Action = "revive"
	ReviveAll     Action = "revive_all"
	WakeAll       Action = "wake_all"
	SwitchAccount Action = "switch_account"
	Restart       Action = "restart"
	RestartWith   Action = "restart_with"
	Archive       Action = "archive"
	ArchiveAll    Action = "archive_all"
	Restore       Action = "restore"
	RestoreAll    Action = "restore_all"
	UndoArchive   Action = "undo_archive"
	Dismiss       Action = "dismiss"
	Priority      Action = "priority"
	LowerPriority Action = "lower_priority"
	Mute          Action = "mute"
	Snooze        Action = "snooze"
	FollowUpNow   Action = "follow_up_now"
	FollowUpStop  Action = "follow_up_cancel"
	UnmuteAll     Action = "unmute_all"
	CopySessionID Action = "copy_session_id"
	CopyJev       Action = "copy_jev"
	// OpenLastURL opens the newest link the session's pane printed.
	OpenLastURL Action = "open_last_url"
	RunJev      Action = "run_jev"
	HandOver    Action = "hand_over"
	QuickInput  Action = "quick_prompt"
	RenameSelf  Action = "rename_from_agent"
	Rename      Action = "rename"
	NameSweep   Action = "name_sweep"
	Move        Action = "move"

	// PickReference lists the work references in the session's recent text to open one.
	PickReference Action = "pick_reference"

	ShowAllWork  Action = "show_all_work"
	StatusFilter Action = "status_filter"
	ToolFilter   Action = "tool_filter"
	Triage       Action = "triage"
	EmptyGroups  Action = "empty_groups"
	RecentSort   Action = "recent_sort"
	FoldAll      Action = "fold_all"
	ArchivedView Action = "archived_view"
	Search       Action = "search"
	ClearSearch  Action = "clear_search"
	Resize       Action = "resize_split"
	Settings     Action = "settings"
	RefreshCLIs  Action = "refresh_clis"
	LegendPeek   Action = "legend_peek"
	QuickActions Action = "quick_actions"
	Help         Action = "help"
	Quit         Action = "quit"

	RemoteSessions Action = "remote_sessions"
	// IngestReviews asks GitHub for the reviews the operator was asked for
	// and queues the new ones: see reviews.go in the ui package.
	IngestReviews Action = "ingest_reviews"
	// RefillReviewBatch checks the review batch with GitHub and tops it up
	// from the backlog: see reviewbatch.go in the ui package.
	RefillReviewBatch Action = "refill_review_batch"
	// ReviewsTab switches the rail between the sessions and the review queue.
	ReviewsTab    Action = "reviews_tab"
	CombinedViews Action = "combined_views"
	TriageContent Action = "triage_content"
	// ApprovalsView opens the Approvals view: see approvals.go in the ui
	// package.
	ApprovalsView Action = "approvals_view"
)

// Approvals view actions.
const (
	// ApprovalApprove answers every selected question, or the one under the
	// cursor, with its own approve option, after one confirming press.
	ApprovalApprove Action = "approval_approve"
	// ApprovalSkip hides a question from the view without answering it.
	ApprovalSkip Action = "approval_skip"
)

// Review queue actions.
const (
	ReviewOpen    Action = "review_open"
	ReviewDismiss Action = "review_dismiss"
	ReviewStart   Action = "review_start"
	ReviewView    Action = "review_view"
	ReviewAuthor  Action = "review_author"
	// ReviewMerge lands the pull request on GitHub, and ReviewDraftToggle
	// turns it into a draft or marks it ready for review.
	ReviewMerge       Action = "review_merge"
	ReviewDraftToggle Action = "review_draft_toggle"
	// ReviewDifficulty cycles the selected pull request's difficulty tier;
	// ReviewDifficultyFilter cycles the hardest tier the queue hands over.
	ReviewDifficulty       Action = "review_difficulty"
	ReviewDifficultyFilter Action = "review_difficulty_filter"
	// The requests a pull request's Quick Actions send to the session that
	// opened it, or to its review chat once that session is gone.
	ReviewExplain          Action = "review_explain"
	ReviewAddressComments  Action = "review_fix_comments"
	ReviewResolveConflicts Action = "review_fix_conflicts"
	ReviewSplit            Action = "review_split"
	ReviewCloseSuperseded  Action = "review_superseded"
	// The tabs of a pull request's page: the board's brief, then GitHub's.
	ReviewBrief        Action = "review_brief"
	ReviewConversation Action = "review_conversation"
	ReviewFiles        Action = "review_files"
	ReviewChecks       Action = "review_checks"
	ReviewNextTab      Action = "review_next_tab"
	ReviewNextFile     Action = "review_next_file"
	ReviewPrevFile     Action = "review_prev_file"
	// The review being written: its drafts, and the three ways to submit it.
	ReviewNextDraft      Action = "review_next_draft"
	ReviewPrevDraft      Action = "review_prev_draft"
	ReviewComment        Action = "review_comment"
	ReviewAsk            Action = "review_ask"
	ReviewEditDraft      Action = "review_edit_draft"
	ReviewKeepDraft      Action = "review_keep_draft"
	ReviewDropDraft      Action = "review_drop_draft"
	ReviewApprove        Action = "review_approve"
	ReviewRequestChanges Action = "review_request_changes"
	ReviewCommentOnly    Action = "review_comment_only"
)

// Focus actions.
const (
	Leave        Action = "leave"
	LeaveHard    Action = "leave_stop"
	BackAtPrompt Action = "leave_at_prompt"
)

// Actions shared by more than one screen keep one name: closing a screen is
// Close wherever the screen is, and a cursor step is CursorUp on all of
// them. The context is what separates them.
const (
	Close   Action = "close"
	Refresh Action = "refresh"
	Rescind Action = "rescind_submission"
	Fold    Action = "fold"
	Confirm Action = "confirm"
	Cancel  Action = "cancel"
	Toggle  Action = "toggle"
	// ConfirmAlways is Confirm with the asking turned off: it answers the
	// dialog the same way and writes the action's own "never" setting, so the
	// next one of its kind is answered without a dialog.
	ConfirmAlways Action = "confirm_always"
	PageUp        Action = "page_up"
	PageDown      Action = "page_down"
	Top           Action = "top"
	Bottom        Action = "bottom"
	More          Action = "more"
	TickAll       Action = "tick_all"
	// ToggleChrome hides the footer and brings it back. It is the chrome
	// setting's "never" under a key, for an operator who wants the rows
	// for a moment rather than for good.
	ToggleChrome       Action = "toggle_chrome"
	ToggleConversation Action = "toggle_conversation"
	// ToggleRail hides the list beside the pane and brings it back. It is
	// the layout setting's "board" under a key, the columns answer to
	// ToggleChrome's rows.
	ToggleRail Action = "toggle_rail"
	// FoldRailDetails and FoldRailSystem collapse the two panels docked
	// under the rail's list -- the selected session's details and the
	// system meters -- to their header rows, giving the list the rows.
	FoldRailDetails Action = "fold_rail_details"
	FoldRailSystem  Action = "fold_rail_system"
	// FoldRailSessions and FoldRailReviews collapse the two queues the
	// rail shows side by side, with both shown, to their heading rows,
	// giving the other queue the rows. Folding changes no triage order.
	FoldRailSessions Action = "fold_rail_sessions"
	FoldRailReviews  Action = "fold_rail_reviews"
	// ExpandRecovery opens the focused pane's one-line recovery card into
	// its full facts, and folds it back.
	ExpandRecovery Action = "expand_recovery"
	// QuotaGraph pins the graph a route quota row opens on a hover, and
	// switches it between its two views.
	QuotaGraph Action = "quota_graph"
)

// yieldingKeys are default keys a build added after operators could already
// have bound them to something else. An override that claims one takes it
// from its default action instead of losing it (see yieldDefaults).
var yieldingKeys = map[Context]map[string]bool{
	ContextList: {"a": true, "y": true, "p": true, ";": true, ":": true, "i": true},
}

var Catalog = []Binding{
	// ---- the list ----
	// Every action key is a chord: ctrl, or ctrl+option where ctrl+<letter>
	// is taken, and option only for punctuation no terminal sends with ctrl.
	// A bare letter is a key the operator meant to type somewhere else, and a
	// chord reads the same here as in a focused session, where the same
	// action can answer it too. The cursor's j and k are one exception:
	// moving is not an act, and the arrows sit beside them. The other is a
	// few list-only letters beside the chords (a, y, p, ;, :, i and F): the
	// list takes no typing, so a letter there reaches no agent.
	// ctrl+c and ctrl+v are never bound: interrupt and paste stay the
	// terminal's.
	{ContextList, CursorUp, []string{"up", "k"}, "move the cursor up", true},
	{ContextList, CursorDown, []string{"down", "j"}, "move the cursor down", true},
	// Rarely-run actions ship unbound: they stay runnable from quick
	// actions (ctrl+k) and rebindable from the key map (ctrl+h), but they hold no
	// key by default. A key nobody presses often is a key hit by accident.
	{ContextList, CursorTop, []string{}, "jump to the top of the list", false},
	{ContextList, CursorBottom, []string{}, "jump to the bottom", false},
	{ContextList, Open, []string{"enter"}, "focus the session, or fold the group", true},
	{ContextList, StepIn, []string{"right"}, "step in: a session's work, then focus it", false},
	{ContextList, StepOut, []string{"left"}, "step out: fold the work, close the group", false},
	{ContextList, LastPane, []string{"ctrl+l"}, "back to the previous pane; again walks further back", false},
	{ContextList, JumpPane, []string{"ctrl+g"}, "find a pane by name and focus it", false},
	{ContextList, PreviousPane, []string{"ctrl+up", "ctrl+alt+up"}, "previous pane in list order, from any screen", false},
	{ContextList, NextPane, []string{"ctrl+down", "ctrl+alt+down"}, "next pane in list order, from any screen", false},
	{ContextList, Rescind, []string{"alt+z"}, "undo the latest submission while its turn is active", false},
	{ContextList, JumpAttention, []string{"tab"}, "enter the next session waiting on you", false},
	{ContextList, JumpWaiting, []string{";"}, "enter the next waiting session", false},
	{ContextList, JumpFinished, []string{}, "enter the next finished session", false},
	{ContextList, JumpErrored, []string{}, "enter the next errored or dead session", false},
	{ContextList, JumpIdle, []string{}, "enter the next idle session", false},
	{ContextList, JumpWorking, []string{}, "enter the next working session", false},
	{ContextList, Attach, []string{"ctrl+a"}, "attach: the pane takes the terminal", false},
	{ContextList, ReorderUp, []string{"shift+up"}, "reorder the row up", false},
	{ContextList, ReorderDown, []string{"shift+down"}, "reorder the row down", false},
	{ContextList, PreviewUp, []string{"alt+up"}, "scroll the preview up", false},
	{ContextList, PreviewDown, []string{"alt+down"}, "scroll the preview down", false},
	{ContextList, PreviewPageUp, []string{}, "scroll the preview a page up", false},
	{ContextList, PreviewPageDown, []string{}, "scroll the preview a page down", false},
	{ContextList, PreviewTop, []string{}, "scroll the preview to its oldest", false},
	{ContextList, PreviewBottom, []string{}, "scroll the preview back to live", false},

	// ctrl+n always asks, so the key most boards reach for first is never one
	// a setting turned into something else. ctrl+j is the quick key: it
	// follows new_session_agent and asks only when that setting says ask.
	{ContextList, NewSession, []string{"ctrl+j"}, "quick new session: follows the new session agent setting", false},
	{ContextList, NewSessionPick, []string{"ctrl+n"}, "new session: always asks which agent", false},
	{ContextList, NewSessionForm, []string{"ctrl+alt+n"}, "new session, asking name, CLI, directory, task", false},
	{ContextList, NewGroup, []string{"ctrl+alt+g"}, "new group", false},
	{ContextList, NewTerminal, []string{"ctrl+alt+t"}, "new terminal tab", false},
	{ContextList, Fork, []string{}, "fork the session into a new one", false},
	{ContextList, Migrate, []string{"ctrl+t"}, "migrate it to another CLI", false},

	{ContextList, Revive, []string{"ctrl+r"}, "revive it, or restart a live one on its own conversation", false},
	{ContextList, ReviveAll, []string{"ctrl+alt+v"}, "revive every dead session", false},
	{ContextList, WakeAll, []string{"ctrl+alt+w"}, "wake every hibernated session listed", false},
	{ContextList, IngestReviews, []string{"ctrl+alt+p"}, "fetch reviews asked of you on GitHub", false},
	{ContextList, RefillReviewBatch, []string{"ctrl+alt+f"}, "pull the next review batch from the backlog", false},
	{ContextList, ReviewsTab, []string{"ctrl+]"}, "switch between Sessions and Reviews", false},
	{ContextList, CombinedViews, []string{"ctrl+alt+]"}, "show Sessions and Reviews together", false},
	{ContextList, ApprovalsView, []string{"ctrl+alt+y"}, "approvals: every child waiting on an Approval question", false},
	{ContextList, SwitchAccount, []string{"alt+a", "a"}, "switch its account: restarts it on its own conversation", false},
	{ContextList, Restart, []string{}, "restart it on an empty context", false},
	{ContextList, RestartWith, []string{}, "restart it with extra flags…", false},
	{ContextList, Archive, []string{"ctrl+x"}, "kill it and file the row", false},
	{ContextList, ArchiveAll, []string{}, "kill every session listed", false},
	{ContextList, Restore, []string{"ctrl+u"}, "restore it out of the archive", false},
	{ContextList, RestoreAll, []string{"alt+d"}, "restore every dead session: revive the dead, bring the archived back", false},
	{ContextList, UndoArchive, []string{"alt+x"}, "bring back what the last kill filed away", false},
	{ContextList, Dismiss, []string{"alt+."}, "skip", false},
	{ContextList, HandOver, []string{"ctrl+.", "§", "alt+>"}, "hand over to the next session or pull request that needs you", false},
	{ContextList, Priority, []string{"ctrl+p"}, "cycle priority: high → low → none (tiers set in Settings)", false},
	{ContextList, Mute, []string{"ctrl+m"}, "mute / unmute: keep it out of triage until unmuted", false},
	{ContextList, Snooze, []string{"ctrl+alt+z"}, "snooze: mute it for 1h → 4h → 1d → off, or until it asks or errors", false},
	{ContextList, FollowUpNow, []string{"ctrl+alt+j"}, "run its scheduled follow-up now, waking it with its note", false},
	{ContextList, FollowUpStop, []string{"ctrl+alt+x"}, "cancel its scheduled follow-up", false},
	{ContextList, UnmuteAll, []string{"alt+m"}, "unmute every muted session listed", false},
	{ContextList, QuickInput, []string{"ctrl+z"}, "hotkey menu", false},
	{ContextList, RenameSelf, []string{"ctrl+alt+r"}, "rename it after its conversation", false},
	{ContextList, Rename, []string{}, "rename it yourself, and re-pick its tool", false},
	{ContextList, NameSweep, []string{}, "name sweep over idle adopted panes", false},
	{ContextList, TakeOver, []string{}, "take over the adopted panes now; busy ones once they go idle", false},
	// A pane started outside the board stays as it is until asked: ctrl+alt+a
	// brings the one under the cursor, or the ones a toast just named, in,
	// and ctrl+o leaves them off the board.
	{ContextList, BringIn, []string{"ctrl+alt+a"}, "bring an outside pane in: resume it as a board session once idle", false},
	{ContextList, LeaveOut, []string{"ctrl+o"}, "leave an outside pane off the board, still running", false},
	{ContextList, Move, []string{"ctrl+e"}, "move it to a group", false},
	{ContextList, OpenLastURL, []string{"ctrl+alt+o"}, "open the most recent link the session showed", false},
	{ContextList, PickReference, []string{"alt+#"}, "list the PRs and tickets the session mentioned, to open one", false},
	{ContextList, CopyJev, []string{"alt+'"}, "copy what JEV reads as left for you to copy", false},
	{ContextList, RunJev, []string{"alt+\""}, "run the next command JEV reads as left for you to run", false},

	{ContextList, ShowAllWork, []string{}, "show every pull request and ticket, not the first few", false},
	{ContextList, StatusFilter, []string{"ctrl+w"}, "filter to what needs attention", false},
	{ContextList, ToolFilter, []string{"ctrl+y"}, "filter to one CLI, or show all", false},
	{ContextList, Triage, []string{"ctrl+i", "alt+=", "i"}, "triage this group as one queue", false},
	{ContextList, TriageContent, []string{"alt+]"}, "cycle triage: sessions, reviews, or both", false},
	{ContextList, ToggleConversation, []string{"f3"}, "show full / shortened conversation", false},
	{ContextList, EmptyGroups, []string{}, "hide / show empty groups", false},
	{ContextList, RecentSort, []string{}, "sort by your last interaction / back to the previous order", false},
	// Shift-F is the whole tree in one press. A fan-out of eight is eight
	// rows between a parent and the next thing the operator was reading, and
	// the one key that clears that used to be reachable only from quick
	// actions. It folds every group, every session's work and every session's
	// children while anything is open, and unfolds them once all of it is
	// shut.
	{ContextList, FoldAll, []string{"F"}, "fold / unfold everything", false},
	// The archive is where killed rows wait out their 7-day retention. y
	// opens it from the list, as does quick actions, and Restore brings a
	// row back out of it.
	{ContextList, ArchivedView, []string{"y"}, "archived view", false},
	{ContextList, Search, []string{"ctrl+f"}, "fuzzy session search", false},
	// No key: esc closes the search field and keeps the filter; the text
	// itself is cleared by deleting it (ctrl+u wipes the field). A
	// filter with no visible field used to read as sessions gone missing.
	{ContextList, ClearSearch, []string{}, "clear the search", false},
	{ContextList, Resize, []string{}, "resize the split", false},
	{ContextList, Settings, []string{"ctrl+s"}, "settings", false},
	// No key: what is installed changes rarely, and quick actions finds it.
	{ContextList, RefreshCLIs, []string{}, "refresh installed CLIs: look on PATH again for each agent CLI", false},
	{ContextList, ToggleChrome, []string{}, "hide / show the key hints along the foot", false},
	{ContextList, ToggleRail, []string{"p"}, "hide / show the list beside the pane", false},
	{ContextList, FoldRailDetails, []string{"ctrl+alt+s"}, "collapse / expand the details panel under the list", false},
	{ContextList, FoldRailSystem, []string{"ctrl+alt+c"}, "collapse / expand the system panel under the list", false},
	{ContextList, FoldRailSessions, []string{"ctrl+alt+k"}, "collapse / expand the sessions queue with both shown", false},
	{ContextList, FoldRailReviews, []string{"ctrl+alt+b"}, "collapse / expand the reviews queue with both shown", false},
	{ContextList, ExpandRecovery, []string{"ctrl+alt+e"}, "expand / shrink the recovery card over the pane", false},
	{ContextList, QuotaGraph, []string{"ctrl+alt+u"}, "quota graph: pin spend per hour → stop-now → close", false},
	{ContextList, LegendPeek, []string{"ctrl+/"}, "peek at every available key", false},
	{ContextList, QuickActions, []string{"ctrl+k", ":"}, "quick actions: find any action by name, run it, see its key", false},
	{ContextList, RemoteSessions, []string{}, "browse remote sessions by host", false},
	{ContextList, Help, []string{"ctrl+h"}, "this key map", true},
	{ContextList, Quit, []string{"ctrl+q", "ctrl+alt+q"}, "quit (sessions keep running)", true},

	// ---- a focused session ----
	// Every key this screen does not claim is typed into the agent, so a
	// binding added here is a key taken away from the pane. That is the
	// reason the defaults are all chords.
	// The walk through a queue is the hand-over key, and leaving is the way
	// out of one: ctrl+q ends the drain rather than handing the next session
	// over, so a key hit to get out never moves the operator on. ctrl+. is
	// the hand-over -- the one-press alias § was, on a key every keyboard
	// has -- and it reads the same in triage and out of it, advancing when
	// there is a queue to walk and returning to the manager when there is
	// not. § keeps the key it has always answered on.
	{ContextFocus, Leave, []string{"ctrl+q"}, "back to the manager; in triage, stop the drain", true},
	{ContextFocus, HandOver, []string{"ctrl+.", "§", "alt+>"}, "hand over to the next session or pull request that needs you", false},
	{ContextFocus, LeaveHard, []string{`ctrl+\`}, "back to the manager, always stopping there", true},
	{ContextFocus, Rescind, []string{"alt+z"}, "undo the latest submission while its turn is active", false},
	// A chord for the same reason alt+, is one: a plain "." is a character
	// the agent was owed. It mirrors the list's own dismiss key.
	{ContextFocus, Dismiss, []string{"alt+."}, "skip", false},
	// The focused-view setting under a key, and the same list binding the
	// operator already has: a session kept on its conversation with the
	// setting toggles back to the terminal here. A plain letter is a
	// character the agent was owed, so it stays F3, the key the list uses.
	{ContextFocus, ToggleConversation, []string{"f3"}, "show the conversation or the terminal", false},
	// A chord, like every other key this screen claims: a plain comma is a
	// character the agent was owed.
	{ContextFocus, ToggleChrome, []string{"alt+,"}, "hide / show the key hints along the foot", false},
	{ContextFocus, ToggleRail, []string{`alt+\`}, "hide / show the list beside the pane", false},
	{ContextFocus, FoldRailDetails, []string{"ctrl+alt+s"}, "collapse / expand the details panel under the list", false},
	{ContextFocus, FoldRailSystem, []string{"ctrl+alt+c"}, "collapse / expand the system panel under the list", false},
	{ContextFocus, FoldRailSessions, []string{"ctrl+alt+k"}, "collapse / expand the sessions queue with both shown", false},
	{ContextFocus, FoldRailReviews, []string{"ctrl+alt+b"}, "collapse / expand the reviews queue with both shown", false},
	{ContextFocus, ExpandRecovery, []string{"ctrl+alt+e"}, "expand / shrink the recovery card over the pane", false},
	{ContextFocus, QuotaGraph, []string{"ctrl+alt+u"}, "quota graph: pin spend per hour → stop-now → close", false},
	{ContextFocus, Archive, []string{"ctrl+x"}, "kill it and file the row", false},
	// The list's ctrl+p, so the tier moves from wherever the operator is. It
	// takes the agent's ctrl+p, which every agent CLI also answers on the up
	// arrow.
	{ContextFocus, Priority, []string{"ctrl+p"}, "cycle priority: high → low → none (tiers set in Settings)", false},
	{ContextFocus, LowerPriority, []string{"ctrl+o"}, "lower session priority in triage", false},
	// The list's mute on the same chord. A terminal without an enhanced
	// keyboard protocol sends ctrl+m as enter, so there it stays a submit.
	{ContextFocus, Mute, []string{"ctrl+m"}, "mute / unmute: keep it out of triage until unmuted", false},
	// The list's snooze on the same chord, which no agent CLI binds; ctrl+alt
	// rather than option+letter, which belongs to snippet chords. The Timed
	// snooze experiment gates it: off, the chord reaches the agent.
	{ContextFocus, Snooze, []string{"ctrl+alt+z"}, "snooze: mute it for 1h → 4h → 1d → off, or until it asks or errors", false},
	// The list's mass chords, so a drain clears the board without leaving the
	// pane. Each takes an option+letter from the agent: alt+d is readline's
	// delete-word-forward, which ctrl+delete still sends.
	{ContextFocus, UnmuteAll, []string{"alt+m"}, "unmute every muted session listed", false},
	{ContextFocus, RestoreAll, []string{"alt+d"}, "restore every dead session listed", false},
	// A chord, like every other key this screen claims: ctrl+h would otherwise
	// reach the agent as readline's backward-delete, and backspace still sends
	// that edit under its own name.
	{ContextFocus, Help, []string{"ctrl+h"}, "this key map", false},
	{ContextFocus, QuickInput, []string{"ctrl+z"}, "hotkey menu: send a snippet without leaving the session", false},
	// Session controls reached from inside the pane: a drain that had to leave
	// the queue to spawn, copy an id or step back was not one queue. See the
	// ui package's focusactions.go. Option+letter belongs to snippet chords,
	// so these sit on ctrl or option+punctuation.
	{ContextFocus, NewSession, []string{"ctrl+j"}, "quick new session in this one's group, per new session agent", false},
	{ContextFocus, NewSessionPick, []string{"ctrl+n"}, "new session, always asking which agent", false},
	{ContextFocus, TriageContent, []string{"alt+]"}, "cycle triage: sessions, reviews, or both", false},
	{ContextFocus, ReviewsTab, []string{"ctrl+]"}, "switch between Sessions and Reviews", false},
	{ContextFocus, CombinedViews, []string{"ctrl+alt+]"}, "show Sessions and Reviews together", false},
	{ContextFocus, ApprovalsView, []string{"ctrl+alt+y"}, "approvals: every child waiting on an Approval question", false},
	{ContextFocus, CopySessionID, []string{"alt+/"}, "copy the agent's session id", false},
	// ctrl+alt rather than option+letter, which belongs to snippet chords.
	{ContextFocus, OpenLastURL, []string{"ctrl+alt+o"}, "open the most recent link the session showed", false},
	// Option+punctuation, like the JEV keys: option+letter belongs to snippet chords.
	{ContextFocus, PickReference, []string{"alt+#"}, "list the PRs and tickets the session mentioned, to open one", false},
	{ContextFocus, CopyJev, []string{"alt+'"}, "copy what JEV reads as left for you to copy", false},
	{ContextFocus, RunJev, []string{"alt+\""}, "run the next command JEV reads as left for you to run", false},
	{ContextFocus, LastPane, []string{"ctrl+l", "alt+;"}, "back to the previous pane; again walks further back", false},
	{ContextFocus, JumpPane, []string{"ctrl+g"}, "find a pane by name and focus it", false},
	{ContextFocus, BackAtPrompt, []string{"right", "left"}, "at a prompt edge, leave; in triage Right advances a finished one", false},
	{ContextFocus, PreviewUp, []string{"alt+up"}, "scroll the pane up", false},
	{ContextFocus, PreviewDown, []string{"alt+down"}, "scroll the pane down", false},
	{ContextFocus, PreviewPageUp, []string{"alt+pgup"}, "scroll a page up", false},
	{ContextFocus, PreviewPageDown, []string{"alt+pgdown"}, "scroll a page down", false},
	{ContextFocus, PreviewTop, []string{"alt+home"}, "oldest history", false},
	{ContextFocus, PreviewBottom, []string{"alt+end"}, "back to the live bottom", false},
	// The board's own chords, so a drain reaches the board without a trip
	// back to it: each leaves the pane and runs the list's action. Modified
	// keys leave ordinary typing to the agent. Chords the agent relies on
	// for interrupt, paste, history search and line editing stay with it.
	// See runBoardActionFromFocus.
	{ContextFocus, Triage, []string{"ctrl+i", "alt+="}, "triage this group as one queue", false},
	{ContextFocus, Search, []string{"ctrl+f"}, "fuzzy session search", false},
	{ContextFocus, QuickActions, []string{"ctrl+k"}, "quick actions: find any action by name, run it, see its key", false},
	{ContextFocus, Settings, []string{"ctrl+s"}, "settings", false},
	{ContextFocus, NewGroup, []string{"ctrl+alt+g"}, "new group", false},
	{ContextFocus, NewTerminal, []string{"ctrl+alt+t"}, "new terminal tab", false},
	{ContextFocus, ReviveAll, []string{"ctrl+alt+v"}, "revive every dead session", false},
	{ContextFocus, WakeAll, []string{"ctrl+alt+w"}, "wake every hibernated session listed", false},
	{ContextFocus, IngestReviews, []string{"ctrl+alt+p"}, "fetch reviews asked of you on GitHub", false},
	{ContextFocus, UndoArchive, []string{"alt+x"}, "bring back what the last kill filed away", false},
	{ContextFocus, RenameSelf, []string{"ctrl+alt+r"}, "rename it after its conversation", false},
	// The list's attach, so a focused pane takes the whole terminal without a
	// trip back to the list. It takes readline's line-start from the agent;
	// home still sends that.
	{ContextFocus, Attach, []string{"ctrl+a"}, "attach: the pane takes the terminal", false},

	// ---- the name sweep ----
	{ContextNameSweep, Cancel, []string{"esc", "n", "q"}, "cancel the sweep", true},
	{ContextNameSweep, CursorUp, []string{"up", "k"}, "move up", true},
	{ContextNameSweep, CursorDown, []string{"down", "j"}, "move down", true},
	{ContextNameSweep, PageUp, []string{"ctrl+u", "pgup"}, "a page up", false},
	{ContextNameSweep, PageDown, []string{"ctrl+d", "pgdown"}, "a page down", false},
	{ContextNameSweep, Confirm, []string{"y", "enter"}, "run the sweep", true},

	// ---- the welcome card ----
	{ContextWelcome, Close, []string{"enter", "esc", "q", " ", "space"}, "close the guide", true},
	{ContextWelcome, Help, []string{"h", "H", "?", "shift+h", "ctrl+h"}, "the key map", false},
	{ContextWelcome, CursorUp, []string{"up", "k"}, "move up", true},
	{ContextWelcome, CursorDown, []string{"down", "j"}, "move down", true},
	{ContextWelcome, PageUp, []string{"ctrl+u", "pgup"}, "a page up", false},
	{ContextWelcome, PageDown, []string{"ctrl+d", "pgdown"}, "a page down", false},
	{ContextWelcome, Top, []string{"g", "home"}, "the top", false},
	{ContextWelcome, Bottom, []string{"G", "end"}, "the bottom", false},

	// ---- a confirmation ----
	{ContextConfirm, Toggle, []string{" ", "space"}, "answer the tick", false},
	{ContextConfirm, Confirm, []string{"y", "enter"}, "go ahead", true},
	{ContextConfirm, ConfirmAlways, []string{"A", "shift+a"}, "go ahead and stop asking", false},
	{ContextLimitSwitch, SwitchAccount, []string{"a"}, "review another subscription", false},

	// ---- the review queue ----
	{ContextReviews, Close, []string{"esc"}, "back to the sessions", true},
	{ContextReviews, CursorUp, []string{"up", "k"}, "move up", true},
	{ContextReviews, CursorDown, []string{"down", "j"}, "move down", true},
	{ContextReviews, ReviewView, []string{"enter", "v"}, "open the review", false},
	{ContextReviews, ReviewAuthor, []string{"f"}, "ask the originating session", false},
	{ContextReviews, ReviewStart, []string{"s"}, "open the review chat", false},
	{ContextReviews, ReviewOpen, []string{"o"}, "open on GitHub", false},
	{ContextReviews, ReviewDismiss, []string{"x"}, "remove it from the queue", false},
	{ContextReviews, ReviewMerge, []string{"m"}, "merge the pull request", false},
	{ContextReviews, ReviewDraftToggle, []string{"t"}, "turn it into a draft, or mark it ready", false},
	{ContextReviews, ReviewExplain, []string{}, "ask for an explanation", false},
	{ContextReviews, ReviewAddressComments, []string{}, "ask to address the review comments", false},
	{ContextReviews, ReviewResolveConflicts, []string{}, "ask to resolve the conflicts", false},
	{ContextReviews, ReviewSplit, []string{}, "ask how to split it", false},
	{ContextReviews, ReviewCloseSuperseded, []string{}, "ask to close it as superseded", false},
	{ContextReviews, ReviewDifficulty, []string{"d"}, "set the difficulty", false},
	{ContextReviews, ReviewDifficultyFilter, []string{"D", "shift+d"}, "hand over only reviews up to a difficulty", false},
	{ContextReviews, Refresh, []string{"P", "shift+p"}, "fetch new reviews", false},

	// ---- a pull request's page ----
	{ContextReviewPage, Close, []string{"esc", "q"}, "back to the queue", true},
	{ContextReviewPage, ReviewNextTab, []string{"tab"}, "next tab", true},
	{ContextReviewPage, ReviewBrief, []string{"b"}, "review: why, brief and diff", false},
	{ContextReviewPage, ReviewConversation, []string{"1"}, "conversation", false},
	{ContextReviewPage, ReviewFiles, []string{"2"}, "files changed", false},
	{ContextReviewPage, ReviewChecks, []string{"3"}, "checks", false},
	{ContextReviewPage, CursorUp, []string{"up", "k"}, "scroll up", true},
	{ContextReviewPage, CursorDown, []string{"down", "j"}, "scroll down", true},
	{ContextReviewPage, PageUp, []string{"ctrl+u", "pgup"}, "a page up", false},
	{ContextReviewPage, PageDown, []string{"ctrl+d", "pgdown", " ", "space"}, "a page down", false},
	{ContextReviewPage, Top, []string{"g", "home"}, "the top", false},
	{ContextReviewPage, Bottom, []string{"G", "end"}, "the bottom", false},
	{ContextReviewPage, ReviewNextFile, []string{"n"}, "next file", false},
	{ContextReviewPage, ReviewPrevFile, []string{"p"}, "previous file", false},
	{ContextReviewPage, ReviewNextDraft, []string{"]"}, "next draft", false},
	{ContextReviewPage, ReviewPrevDraft, []string{"["}, "previous draft", false},
	{ContextReviewPage, ReviewComment, []string{"c"}, "comment on the marked line", false},
	{ContextReviewPage, ReviewEditDraft, []string{"e"}, "edit the draft", false},
	{ContextReviewPage, ReviewKeepDraft, []string{"y"}, "keep the draft", false},
	{ContextReviewPage, ReviewDropDraft, []string{"d"}, "drop the draft", false},
	{ContextReviewPage, ReviewApprove, []string{"a"}, "approve", false},
	{ContextReviewPage, ReviewRequestChanges, []string{"r"}, "request changes", false},
	{ContextReviewPage, ReviewCommentOnly, []string{"C", "shift+c"}, "submit as a comment", false},
	{ContextReviewPage, ReviewAsk, []string{"i"}, "ask the review session", false},
	{ContextReviewPage, ReviewAuthor, []string{"f"}, "ask the originating session", false},
	{ContextReviewPage, ReviewStart, []string{"s"}, "open the review chat", false},
	{ContextReviewPage, ReviewOpen, []string{"o"}, "open the diff on GitHub", false},
	{ContextReviewPage, ReviewDismiss, []string{"x"}, "remove it from the queue", false},
	{ContextReviewPage, ReviewMerge, []string{"m"}, "merge the pull request", false},
	{ContextReviewPage, ReviewDraftToggle, []string{"t"}, "turn it into a draft, or mark it ready", false},
	{ContextReviewPage, ReviewExplain, []string{}, "ask for an explanation", false},
	{ContextReviewPage, ReviewAddressComments, []string{}, "ask to address the review comments", false},
	{ContextReviewPage, ReviewResolveConflicts, []string{}, "ask to resolve the conflicts", false},
	{ContextReviewPage, ReviewSplit, []string{}, "ask how to split it", false},
	{ContextReviewPage, ReviewCloseSuperseded, []string{}, "ask to close it as superseded", false},
	{ContextReviewPage, Refresh, []string{"P", "shift+p"}, "fetch the pull request again", false},

	// ---- the Approvals view ----
	// a through e pick the option under that letter of the question under
	// the cursor, as they pick a held dialog's choices on the list; they are
	// the view's own, like the digits that name a group, so none is bound
	// here.
	{ContextApprovals, Close, []string{"esc", "q"}, "back to the sessions", true},
	{ContextApprovals, CursorUp, []string{"up", "k"}, "move up", true},
	{ContextApprovals, CursorDown, []string{"down", "j"}, "move down", true},
	{ContextApprovals, Toggle, []string{" ", "space"}, "select or unselect it", false},
	{ContextApprovals, ApprovalApprove, []string{"y"}, "approve the selected, each with its own approve option", false},
	{ContextApprovals, Confirm, []string{"enter"}, "go ahead with the approvals asked for", false},
	{ContextApprovals, ApprovalSkip, []string{"x"}, "skip it: hide it here without answering", false},
	{ContextApprovals, Open, []string{"o"}, "open its session to read the whole conversation", false},
	{ContextApprovals, Refresh, []string{"r"}, "read the panes again", false},
}
