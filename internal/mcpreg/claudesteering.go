package mcpreg

// claudeSteering is all a claude launch appends to the system prompt. The
// delegation and child-dialog steering itself is the Gate Inbox plugin's
// delegate-with-gate-inbox skill (claudeplugin), read only when a session is
// about to delegate; this line is what makes it get read.
//
// Measured on claude 2.1.296 with a stub gate-inbox server and a prompt
// asking for a subagent, three runs per arm: the full appended steering sent
// opus 5.5 and sonnet 5.5 to create_session 6 of 6 times; the skill with
// nothing appended, 2 of 6 (sonnet took the Agent tool every time); the
// skill with this line, 6 of 6, at 578 fewer first-turn tokens than the full
// steering. Nothing at all: 0 of 6.
//
// Rule 2 is not repeated here: a claude child gets it from the SessionStart
// hook (sessioncmd.ChildApprovalNote), and only a child needs it.
const claudeSteering = "Gate Inbox manages this session. Before handing work to another agent " +
	"(Agent, Task or Workflow tool), load the gate-inbox:delegate-with-gate-inbox skill: " +
	"real work goes to create_session sessions on the user's board.\n"

// claudeSteeringFor is what a claude launch appends: claudeSteering, and
// reportStatusRule when reportStatus says the board reads the report.
func claudeSteeringFor(reportStatus bool) string {
	if reportStatus {
		return claudeSteering + reportStatusRule
	}
	return claudeSteering
}

// reportStatusRule is the status report a launch asks for when its board
// has the finish check on (store.FinishCheckSetting), claude's and pi's
// alike. It is what lets the check tell a finished session from one that
// only stopped, without guessing from its last few turns. That check is its
// only reader, so a board with it off is never asked for one: the rule, and
// the tool's schema that rides every call, cost about 580 tokens a call, and
// a report sent on a turn of its own a whole call at full context. Two
// measurements shape it.
//
// It used to say "End each turn with" the report, and models obeyed it as a
// step of its own: a model call, at full context, that did nothing else. A
// long-running coordinator spent about a tenth of its calls that way. Riding
// in the turn's last tool batch costs no call, and a repeat of the last report
// adds nothing, because the board keeps it (search.ReadStatusReport).
//
// And it asks for the report only where the board cannot tell for itself. Over
// three days of transcripts, 10,526 of 17,048 reports were "working", from
// turns that ended with a shell, task or child still running, which the board
// already shows as background or delegating. Each was a visible tool call in
// the session's window. working stays for the one case the board cannot see, a
// session that will wake itself later: the finish check reads any report other
// than done as "not finished" (ui.jevFinishVerdict.decide).
//
// The rule once allowed a report on its own when the turn had no other tool
// call, and models read that as license: 271 of 460 reports over 3.95 days
// were the only call in their message, each a full-context API call. It now
// says never, and at about 90 tokens is under half its old length.
const reportStatusRule = "gate-inbox report_status: send it only when the objective's state or note changes, in the same batch as the turn's last other tool call, never as a call of its own. " +
	"waiting or blocked while it is open; working only if you will resume on your own (a scheduled wake-up) with nothing you started still running; done only once the whole outcome is verified. " +
	"A report stands until replaced; new work clears a done.\n"
