package sessioncmd

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func waitOnReceipt(t *testing.T, h *sessionHarness, id int64, until ...string) WaitResult {
	t.Helper()
	result, err := h.sessions.Wait(t.Context(), h.caller.ID, WaitOptions{
		MessageID: &id, Until: until, Timeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("wait on receipt %d: %v", id, err)
	}
	if result.Receipt == nil || result.Receipt.MessageID != id || result.Receipt.AdmittedAt == "" {
		t.Fatalf("missing receipt %d: %+v", id, result)
	}
	return result
}

func TestReceiptWaitOnlyAcceptsAnExplicitReplyToItsMessage(t *testing.T) {
	h := newSessionHarness(t)
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "resting", Name: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, worker.ID, "❯")
	send := func(body string) int64 {
		t.Helper()
		result, err := h.sessions.Send(h.caller.ID, worker.ID, body, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return result.MessageID
	}
	first, second := send("inspect the parser"), send("inspect the lexer")
	if result := waitOnReceipt(t, h, first, "admitted"); !result.Reached || result.Receipt.State != "queued" {
		t.Fatalf("admitted wait = %+v, receipt %+v", result, result.Receipt)
	}
	if _, err := h.sessions.SendReply(worker.ID, h.caller.ID, "too soon", "", false, first); !errors.Is(err, store.ErrInvalidReplyTo) {
		t.Fatalf("reply to a queued message: %v", err)
	}

	// Batch delivery stamps both receipts at the same instant.
	at := time.Now()
	for _, id := range []int64{first, second} {
		if err := h.store.MarkDelivered(id, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.sessions.Send(worker.ID, h.caller.ID, "I am at my desk", "", false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{first, second} {
		legacy, err := h.sessions.MessageStatus(h.caller.ID, id)
		if err != nil || legacy.State != "answered" {
			t.Fatalf("legacy status for %d = %+v, %v", id, legacy, err)
		}
		result := waitOnReceipt(t, h, id)
		if result.Reached || result.Outcome != WaitTimedOut || result.Receipt.State != "delivered" || result.Receipt.Reply != nil {
			t.Fatalf("unlinked send satisfied receipt %d: %+v, receipt %+v", id, result, result.Receipt)
		}
	}

	other, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "resting", Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{other.ID, h.caller.ID}, {worker.ID, other.ID}} {
		if _, err := h.sessions.SendReply(pair[0], pair[1], "invalid link", "", false, first); !errors.Is(err, store.ErrInvalidReplyTo) {
			t.Fatalf("reply with mismatched endpoints = %v", err)
		}
	}
	if _, err := h.sessions.Wait(t.Context(), worker.ID, WaitOptions{MessageID: &first}); err == nil {
		t.Fatal("recipient could wait on another session's receipt")
	}

	reply, err := h.sessions.SendReply(worker.ID, h.caller.ID, "parser checked", "", false, first)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := h.store.Message(reply.MessageID, worker.ID)
	if err != nil || stored.InReplyToMessageID != first || !stored.DeliveredAt.IsZero() {
		t.Fatalf("reply not durably linked while queued: %+v, %v", stored, err)
	}
	result := waitOnReceipt(t, h, first)
	if !result.Reached || result.Receipt.State != "replied" || result.Receipt.Reply == nil ||
		result.Receipt.Reply.MessageID != reply.MessageID || result.Receipt.Reply.Body != "parser checked" {
		t.Fatalf("linked receipt = %+v, receipt %+v", result, result.Receipt)
	}
	result = waitOnReceipt(t, h, second)
	if result.Reached || result.Outcome != WaitTimedOut || result.Receipt.Reply != nil {
		t.Fatalf("reply to first receipt satisfied second: %+v, receipt %+v", result, result.Receipt)
	}
	result = waitOnReceipt(t, h, second, "delivered")
	if !result.Reached || result.Receipt.DeliveredAt == "" {
		t.Fatalf("delivery wait = %+v, receipt %+v", result, result.Receipt)
	}
}

func TestReceiptWaitReturnsHoldReplacementAndRecipientEnd(t *testing.T) {
	h := newSessionHarness(t)
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "dialog", Name: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, worker.ID, "Enter to confirm")
	send := func(body string) int64 {
		t.Helper()
		result, err := h.sessions.Send(h.caller.ID, worker.ID, body, "parser", false)
		if err != nil {
			t.Fatal(err)
		}
		return result.MessageID
	}
	first := send("inspect the parser")
	result := waitOnReceipt(t, h, first)
	if result.Reached || result.Outcome != "held" || !strings.Contains(result.Receipt.Reason, "dialog") {
		t.Fatalf("dialog hold = %+v, receipt %+v", result, result.Receipt)
	}
	second := send("leave the parser alone")
	result = waitOnReceipt(t, h, first)
	if result.Reached || result.Outcome != "superseded" || result.Receipt.SupersededBy != second {
		t.Fatalf("supersession = %+v, receipt %+v", result, result.Receipt)
	}
	if err := h.store.UpdateStatus(worker.ID, status.Dead); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.ResolveEndedRecipient(worker.ID, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	result = waitOnReceipt(t, h, second)
	if result.Reached || result.Outcome != "dropped" || !strings.HasPrefix(result.Receipt.Reason, store.DropRecipientEnded) {
		t.Fatalf("recipient ended = %+v, receipt %+v", result, result.Receipt)
	}
}
