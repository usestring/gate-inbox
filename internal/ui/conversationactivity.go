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

func readConversationActivity(st *store.Store, sessID string, target search.Target, database string) (
	messages []search.Message, activity map[int]string, retry bool, err error,
) {
	var deliveries map[string]store.ConversationDelivery
	now := time.Now()
	err = search.ReadConversationMessages(target, database, func(message search.Message, at time.Time) {
		index := len(messages)
		messages = append(messages, message)
		if message.Role != "user" || at.IsZero() || st == nil {
			return
		}
		digest := conversationPromptDigest(message.Text)
		if digest == "" {
			return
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
			return
		}
		// Match only the submission window and use each delivery once. Old
		// envelopes, copies in a later prompt and unfinished submits stay open.
		if record.ClaimedAt.IsZero() || at.Before(record.ClaimedAt) ||
			at.After(record.DeliveredAt.Add(2*time.Second)) {
			return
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
	})
	return messages, activity, retry, err
}
