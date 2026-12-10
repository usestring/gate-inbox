package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/store"
)

const batchLeadPrefix = "[Gate Inbox: message "

// Leave free-form requests visible too. The send API has no field for
// whether a note needs an operator's decision, so err on the side of showing
// any question or explicit request alongside the structured dialogs.
var activityNeedsAttention = regexp.MustCompile(`(?i)\?|\b(please|approv\w*|permissions?|trust|confirm\w*|decid\w*|decisions?|blocked|urgent|action[- ]required|needs? (your )?(input|action)|requires? (your )?(input|action|attention))\b`)

func routineConversationMessage(sess store.Session, msg store.InboxMessage) bool {
	return !msg.Interrupt && msg.SenderID != snippetSenderID && !store.SpeaksAsOperator(msg.SenderID) &&
		!store.FromSystem(msg.SenderID) && store.TrackerOf(sess) != msg.SenderID &&
		!store.RemoteParentSender(msg.SenderID) &&
		msg.Subject != childDialogSubject && !strings.HasPrefix(msg.Subject, childDialogClearedSubject) &&
		!activityNeedsAttention.MatchString(msg.Body)
}

// conversationPromptDigest matches the whole submitted prompt. Any prose
// around a paste, even another part of the same turn, must leave it visible.
func conversationPromptDigest(text string) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	text = parentseal.UnwrapPaste(text)
	if !band.Has(text) && !strings.HasPrefix(text, batchLeadPrefix) {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// readConversationActivity reads the conversation target holds and works out
// which of its prompts the board delivered. The reader is shared with every
// other read of the same row, so the second call on an unchanged file costs
// one stat rather than a parse of the transcript.
func readConversationActivity(transcripts *search.TranscriptReader, st *store.Store, sessID string, target search.Target, database string) (
	conv search.Transcript, activity map[int]string, retry bool, err error,
) {
	conv, err = transcripts.Read(target, database)
	messages, times := conv.Messages, conv.Times
	// Every tool but Claude Code and Codex has always shown only the exchange
	// with the operator, with the board's own notices and chores dropped, and
	// only those two timestamp a turn finely enough to match a delivery. The
	// shortened list therefore has no stamps to carry.
	if target.Tool != search.ToolClaude && target.Tool != search.ToolCodex {
		messages, times = search.OperatorMessages(messages), nil
	}
	var deliveries map[string]store.ConversationDelivery
	now := time.Now()
	for index, message := range messages {
		if message.Role != "user" || st == nil || index >= len(times) || times[index].IsZero() {
			continue
		}
		at := times[index]
		digest := conversationPromptDigest(message.Text)
		if digest == "" {
			continue
		}
		if deliveries == nil {
			deliveries = make(map[string]store.ConversationDelivery)
			records, _ := st.ConversationDeliveries(sessID)
			for _, record := range records {
				deliveries[record.Digest] = record
			}
		}
		record, found := deliveries[digest]
		if !found {
			// The transcript can show Enter before the board records the
			// submit. Re-read a recent candidate on the next tick.
			retry = retry || now.Sub(at) < 2*time.Second
			continue
		}
		// Match only the submission window and use each delivery once. Old
		// envelopes, copies in a later prompt and unfinished submits stay open.
		if record.ClaimedAt.IsZero() || at.Before(record.ClaimedAt) ||
			at.After(record.DeliveredAt.Add(2*time.Second)) {
			continue
		}
		delete(deliveries, digest)
		if activity == nil {
			activity = make(map[int]string)
		}
		name := textfmt.OneLine(record.SenderName)
		body := textfmt.OneLine(record.Body)
		if name != "" {
			body = name + " · " + body
		}
		activity[index] = body
	}
	return conv, activity, retry, err
}
