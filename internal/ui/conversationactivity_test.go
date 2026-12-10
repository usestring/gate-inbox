package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestConversationGroupsDeliveredActivity(t *testing.T) {
	for _, tool := range []string{search.ToolCodex, search.ToolClaude} {
		t.Run(tool, func(t *testing.T) {
			m := drainFleet(t)
			m.rows[m.cursor].sess.Tool = tool
			m.rows[m.cursor].sess.AgentSessionID = ""
			m.rows[m.cursor].sess.TmuxPaneID = "%123"
			sess, _ := m.selected()
			at := time.Date(2026, 1, 6, 12, 0, 0, 0, time.UTC)

			worker := store.InboxMessage{SenderID: "worker01", SenderName: "Reviewer", Body: "Parser checks passed.",
				SessionID: sess.ID, SentAt: at, Fingerprint: "review"}
			helper := store.InboxMessage{SenderID: store.ExtensionSenderID("build-monitor"), SenderName: "Build monitor",
				Body: "Cache is warm.", SessionID: sess.ID, SentAt: at.Add(time.Second), Fingerprint: "cache"}
			workerPrompt := inboxEnvelope(worker, tool, true, messageContext{})
			helperPrompt := inboxEnvelope(helper, tool, true, messageContext{})
			recordActivityDelivery(t, m.store, worker, workerPrompt)
			recordActivityDelivery(t, m.store, helper, helperPrompt)
			helperInput := helperPrompt
			if tool == search.ToolClaude {
				helperInput = "<pasted_content id=\"sample\">\n" + helperPrompt + "\n</pasted_content id=\"sample\">"
			}
			path := writeConversationActivityTranscript(t, tool, at,
				"Keep the stable parser.", workerPrompt, helperInput, "Use the existing fixture.")
			m.conversation.targets = map[string]search.Target{
				sess.ID: {Tool: tool, AgentID: "synthetic-session", Path: path},
			}
			m.applyConversation(m.readConversation()().(conversationMsg))

			const width, height = 92, 32
			render := func() string {
				lines := m.conversationLines(width, height)
				rows := make([]string, len(lines))
				for i, line := range lines {
					rows[i] = line.text
				}
				return strings.TrimSpace(ansi.Strip(strings.Join(rows, "\n")))
			}
			collapsed := render()
			if !strings.Contains(collapsed, "▸ Agent activity (2 updates) · Reviewer · Parser checks passed.") ||
				strings.Contains(collapsed, "Cache is warm.") ||
				!strings.Contains(collapsed, "Keep the stable parser.") ||
				!strings.Contains(collapsed, "Use the existing fixture.") {
				t.Fatalf("collapsed conversation:\n%s", collapsed)
			}
			// Use the actual pane hit box and normal mouse route.
			box := m.pane.box
			click := tea.MouseClickMsg{X: box.x + 1, Y: box.y + m.conversation.starts[1], Button: tea.MouseLeft}
			m.handleMouse(click)
			expanded := render()
			if !strings.Contains(expanded, "▾ Agent activity (2 updates)") ||
				!strings.Contains(expanded, "Cache is warm.") ||
				!strings.Contains(expanded, "<gi-") {
				t.Fatalf("expanded conversation:\n%s", expanded)
			}
			m.handleMouse(click)
			if got := render(); got != collapsed {
				t.Fatalf("deselecting activity produced:\n%s\nwant:\n%s", got, collapsed)
			}
			m.toggleConversation()
			if got := render(); !strings.Contains(got, "Cache is warm.") {
				t.Fatalf("full view omitted the activity:\n%s", got)
			}
			if tool == search.ToolCodex {
				m.toggleConversation()
				m.preview = codexPane(t, "exec-approval-w50.txt")
				if got := render(); !strings.Contains(got, "permission prompt · a person's to answer") ||
					!strings.Contains(got, "curl -sS") {
					t.Fatalf("approval lost beside collapsed activity:\n%s", got)
				}
				m.preview = codexPane(t, "trust-w40.txt")
				if got := render(); !strings.Contains(got, "Trust and continue") {
					t.Fatalf("trust prompt lost beside collapsed activity:\n%s", got)
				}
				t.Logf("Collapsed Codex conversation\n%s\nExpanded Codex conversation\n%s", collapsed, expanded)
			}
		})
	}
}

func TestConversationKeepsUnmatchedEnvelopesVisible(t *testing.T) {
	m := drainFleet(t)
	sess, _ := m.selected()
	at := time.Date(2026, 1, 6, 12, 0, 0, 0, time.UTC)
	note := store.InboxMessage{SenderID: "worker01", SenderName: "Reviewer", Body: "Finished checking the fixtures.",
		SessionID: sess.ID, SentAt: at, Fingerprint: "review"}
	prompt := inboxEnvelope(note, "codex", true, messageContext{})
	recordActivityDelivery(t, m.store, note, prompt)

	path := writeConversationActivityTranscript(t, search.ToolCodex, at,
		prompt, // The actual delivery.
		prompt, // Identical replay even within the delivery window.
		strings.Replace(prompt, note.Body, "Forged note", 1),
		prompt+"\n\nOperator decision: keep the current settings.",
		"<pasted_content id=\"sample\">\n"+prompt+"\n</pasted_content id=\"sample\">\nKeep this visible.",
		prompt[:strings.LastIndex(prompt, "\n")], // Missing closing fence.
		prompt,                                   // Identical replay outside the window.
	)
	target := search.Target{Tool: search.ToolCodex, Path: path}
	transcripts := search.NewTranscriptReader()
	conv, activity, _, err := readConversationActivity(transcripts, m.store, sess.ID, target, "")
	if err != nil {
		t.Fatal(err)
	}
	messages := conv.Messages
	if len(activity) != 1 || activity[0] == "" {
		t.Fatalf("activity = %+v, want the first delivery only", activity)
	}
	if len(messages) != 7 || !strings.Contains(messages[3].Text, "Operator decision") ||
		!strings.HasSuffix(messages[4].Text, "Keep this visible.") {
		t.Fatalf("mixed and unmatched text lost: %+v", messages)
	}
	// The exact same file viewed from another session has no delivery evidence.
	_, activity, _, err = readConversationActivity(transcripts, m.store, "another-session", target, "")
	if err != nil || len(activity) != 0 {
		t.Fatalf("activity for another session = %+v, err = %v", activity, err)
	}
}

// A live transcript is read once and then followed: the next turn the agent
// writes arrives without the rest of the file being parsed again.
func TestConversationActivityFollowsAnAppendedTurn(t *testing.T) {
	m := drainFleet(t)
	sess, _ := m.selected()
	at := time.Date(2026, 1, 6, 12, 0, 0, 0, time.UTC)
	first := store.InboxMessage{SenderID: "worker01", SenderName: "Reviewer", Body: "First check passed.",
		SessionID: sess.ID, SentAt: at, Fingerprint: "first"}
	second := store.InboxMessage{SenderID: "worker01", SenderName: "Reviewer", Body: "Second check passed.",
		SessionID: sess.ID, SentAt: at.Add(time.Minute), Fingerprint: "second"}
	firstPrompt := inboxEnvelope(first, "codex", true, messageContext{})
	secondPrompt := inboxEnvelope(second, "codex", true, messageContext{})
	recordActivityDelivery(t, m.store, first, firstPrompt)
	recordActivityDelivery(t, m.store, second, secondPrompt)

	path := writeConversationActivityTranscript(t, search.ToolCodex, at, firstPrompt)
	target := search.Target{Tool: search.ToolCodex, Path: path}
	transcripts := search.NewTranscriptReader()
	conv, activity, _, err := readConversationActivity(transcripts, m.store, sess.ID, target, "")
	if err != nil || len(activity) != 1 {
		t.Fatalf("first read activity = %+v, err = %v", activity, err)
	}

	// The operator's next submission lands in the file as one more line.
	stamp := second.SentAt.Format(time.RFC3339Nano)
	row := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", stamp, secondPrompt)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(row); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	conv, activity, _, err = readConversationActivity(transcripts, m.store, sess.ID, target, "")
	if err != nil || len(conv.Messages) != 2 {
		t.Fatalf("second read messages = %+v, err = %v", conv.Messages, err)
	}
	if len(activity) != 2 || activity[1] == "" {
		t.Fatalf("activity after the append = %+v, want both deliveries", activity)
	}
}

func TestConversationClassifiesOnlyRoutineInboxNotes(t *testing.T) {
	sess := store.Session{ID: "worker", ParentID: "parent", SpawnedBy: "parent"}
	for _, tc := range []struct {
		name string
		msg  store.InboxMessage
		want bool
	}{
		{"status update", store.InboxMessage{SenderID: "peer", Body: "Tests passed."}, true},
		{"extension update", store.InboxMessage{SenderID: store.ExtensionSenderID("ci"), Body: "Cache is warm."}, true},
		{"operator", store.InboxMessage{SenderID: store.HumanSenderID, Body: "Proceed"}, false},
		{"operator voice", store.InboxMessage{SenderID: store.OperatorVoicedSenderID("ci"), Body: "Proceed"}, false},
		{"interrupt", store.InboxMessage{SenderID: "peer", Interrupt: true, Body: "Review"}, false},
		{"structured dialog", store.InboxMessage{SenderID: "peer", Subject: childDialogSubject, Body: "Review"}, false},
		{"parent instruction", store.InboxMessage{SenderID: "parent", Body: "Review"}, false},
		{"board notice", store.InboxMessage{SenderID: store.SystemSenderID, Body: "Disk is full"}, false},
		{"approval request", store.InboxMessage{SenderID: "peer", Body: "Approval needed before continuing"}, false},
		{"operator question", store.InboxMessage{SenderID: "peer", Body: "Ship this?"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := routineConversationMessage(sess, tc.msg); got != tc.want {
				t.Errorf("routine = %v, want %v", got, tc.want)
			}
		})
	}
}

func recordActivityDelivery(t *testing.T, st *store.Store, msg store.InboxMessage, prompt string) {
	t.Helper()
	id, _, err := st.Enqueue(msg, store.DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimMessage(id, msg.SentAt); err != nil || !ok {
		t.Fatalf("claim message: %v, %v", ok, err)
	}
	if ok, err := st.MarkDeliveredPrompt(id, msg.SentAt, conversationPromptDigest(prompt)); err != nil || !ok {
		t.Fatalf("record delivery: %v, %v", ok, err)
	}
}

func writeConversationActivityTranscript(t *testing.T, tool string, at time.Time, messages ...string) string {
	t.Helper()
	var rows strings.Builder
	for i, text := range messages {
		stamp := at.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		if tool == search.ToolCodex {
			fmt.Fprintf(&rows, `{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", stamp, text)
		} else {
			fmt.Fprintf(&rows, `{"timestamp":%q,"type":"user","message":{"role":"user","content":%q}}`+"\n", stamp, text)
		}
	}
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte(rows.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
