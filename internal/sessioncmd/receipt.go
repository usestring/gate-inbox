package sessioncmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type MessageReceipt struct {
	MessageID    int64         `json:"message_id"`
	SessionID    string        `json:"session_id" jsonschema:"session the message was addressed to"`
	State        string        `json:"state" jsonschema:"queued, held, delivered, dropped, superseded or replied"`
	AdmittedAt   string        `json:"admitted_at" jsonschema:"RFC3339 time the queue accepted this message"`
	DeliveredAt  string        `json:"delivered_at,omitempty" jsonschema:"RFC3339 time the message reached the prompt"`
	Reason       string        `json:"reason,omitempty" jsonschema:"why delivery was held, dropped or superseded"`
	SupersededBy int64         `json:"superseded_by,omitempty" jsonschema:"message id of the replacement"`
	Reply        *MessageReply `json:"reply,omitempty" jsonschema:"first active reply explicitly linked to this message, available as soon as it is queued"`
}

type MessageReply struct {
	MessageID int64  `json:"message_id"`
	Body      string `json:"body" jsonschema:"the other agent's words"`
}

func (s *Sessions) waitReceipt(ctx context.Context, sessionID string, opts WaitOptions) (WaitResult, error) {
	if len(opts.SessionIDs) != 0 || opts.Children {
		return WaitResult{}, errors.New("message_id cannot be combined with session_id, session_ids or children")
	}
	id := *opts.MessageID
	if id <= 0 {
		return WaitResult{}, errors.New("message_id must be a positive receipt id from send_session")
	}
	until := "replied"
	if len(opts.Until) == 1 {
		until = strings.ToLower(strings.TrimSpace(opts.Until[0]))
	}
	if len(opts.Until) > 1 || (until != "admitted" && until != "delivered" && until != "replied") {
		return WaitResult{}, errors.New("with message_id, until takes one milestone: admitted, delivered or replied")
	}
	timeout, err := normalizeWaitTimeout(opts.Timeout)
	if err != nil {
		return WaitResult{}, err
	}
	r, err := s.open()
	if err != nil {
		return WaitResult{}, err
	}
	defer r.store.Close()
	caller, err := r.caller(sessionID)
	if err != nil {
		return WaitResult{}, err
	}

	started := time.Now()
	deadline := started.Add(timeout)
	// A reply is queued by the other agent's own call and a delivery
	// lands on the board's pass, neither on this call's clock.
	ticker := time.NewTicker(waitPoll)
	defer ticker.Stop()
	expiry := time.NewTimer(time.Until(deadline))
	defer expiry.Stop()
	// A queued message's hold read forks tmux twice, so it keeps the board's
	// pace while the store reads take the faster one.
	holds := pacedHolds(r.heldReason, max(r.cfg.PollInterval.Duration, minWaitPoll))
	for {
		if err := ctx.Err(); err != nil {
			return WaitResult{}, err
		}
		receipt, err := r.messageReceipt(caller.ID, id, holds)
		if err != nil {
			return WaitResult{}, err
		}
		outcome := WaitTimedOut
		switch {
		case until == "admitted":
			outcome = WaitReached
		case receipt.State == "held" || receipt.State == "dropped" || receipt.State == "superseded":
			outcome = receipt.State
		case receipt.Reply != nil || (until == "delivered" && receipt.DeliveredAt != ""):
			outcome = WaitReached
		}
		if outcome != WaitTimedOut || !time.Now().Before(deadline) {
			awake, err := r.managerAwake(time.Now())
			if err != nil {
				return WaitResult{}, err
			}
			return WaitResult{
				Receipt:      &receipt,
				Reached:      outcome == WaitReached,
				Outcome:      outcome,
				Waited:       time.Since(started).Round(time.Second).String(),
				ManagerAwake: awake,
			}, nil
		}
		select {
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		case <-ticker.C:
		case <-expiry.C:
		}
	}
}

func (r *runtime) messageReceipt(senderID string, id int64, held func(string) (string, error)) (MessageReceipt, error) {
	msg, err := r.store.Message(id, senderID)
	// A spawner can inspect a child's incoming delivery via message_status.
	// Following that delivery's reply would expose the child's outgoing mail.
	if errors.Is(err, sql.ErrNoRows) || (err == nil && msg.SenderID != senderID) {
		return MessageReceipt{}, fmt.Errorf("message %d was not sent by this session or has aged out of the log", id)
	}
	if err != nil {
		return MessageReceipt{}, err
	}
	state, err := r.messageState(msg, senderID, held)
	if err != nil {
		return MessageReceipt{}, err
	}
	receipt := MessageReceipt{
		MessageID:    msg.ID,
		SessionID:    msg.SessionID,
		State:        state.State,
		AdmittedAt:   msg.SentAt.Format(time.RFC3339),
		DeliveredAt:  state.DeliveredAt,
		Reason:       state.Reason,
		SupersededBy: msg.SupersededBy,
	}
	if state.State == "delivered" {
		reply, found, err := r.store.ExplicitReply(msg)
		if err != nil {
			return MessageReceipt{}, err
		}
		if found {
			receipt.State = "replied"
			receipt.Reply = &MessageReply{MessageID: reply.ID, Body: reply.Body}
		}
	}
	return receipt, nil
}
