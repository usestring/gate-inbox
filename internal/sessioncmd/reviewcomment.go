package sessioncmd

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// ReviewCommentInput is one inline comment an agent drafts on a pull request it was asked to review.
type ReviewCommentInput struct {
	Repo    string
	Number  int
	Path    string
	Line    int
	Side    string
	Body    string
	Kind    string
	Context string
}

// ReviewComment stores a proposed draft on an open review ask. Nothing reaches GitHub until the
// operator submits the review from the pull request's page.
func ReviewComment(configDir, sessionID string, in ReviewCommentInput, now time.Time) (string, error) {
	if err := validSession(sessionID); err != nil {
		return "", err
	}
	in.Side = strings.ToUpper(strings.TrimSpace(in.Side))
	if in.Side == "" {
		in.Side = "RIGHT"
	}
	if in.Kind == "" {
		in.Kind = "finding"
	}
	switch {
	case !strings.Contains(in.Repo, "/") || in.Number <= 0:
		return "", fmt.Errorf("name the pull request as repo owner/name and its number")
	case strings.TrimSpace(in.Path) == "" || in.Line <= 0:
		return "", fmt.Errorf("name the file path and a line number of the diff")
	case in.Side != "RIGHT" && in.Side != "LEFT":
		return "", fmt.Errorf("side %q is not RIGHT (the new file) or LEFT (the old one)", in.Side)
	case strings.TrimSpace(in.Body) == "":
		return "", fmt.Errorf("the comment body is empty")
	case in.Kind != "finding" && in.Kind != "question":
		return "", fmt.Errorf("kind %q is not finding or question", in.Kind)
	}
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		return "", err
	}
	defer st.Close()
	head, err := reviewAskHead(st, in.Repo, in.Number, sessionID, "draft")
	if err != nil {
		return "", err
	}

	draft, err := st.AddReviewDraft(store.ReviewDraft{
		Repo: in.Repo, Number: in.Number, HeadSHA: head, Path: in.Path, Line: in.Line, Side: in.Side,
		Body: in.Body, Kind: in.Kind, Context: in.Context, Author: store.DraftByAgent, SessionID: sessionID,
	}, now)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("drafted comment %d on %s:%d of %s#%d; the operator keeps, edits or drops it before the review is submitted",
		draft.ID, in.Path, in.Line, in.Repo, in.Number), nil
}

// reviewAskHead is the commit a review session's work on repo#number is about: the head its
// briefing started on, or the pull request's head when no session is attached. It refuses a
// pull request with no open ask, and one attached to another session, since a replaced
// briefing must not fall back to the current head. act names what the caller does there.
func reviewAskHead(st *store.Store, repo string, number int, sessionID, act string) (string, error) {
	asks, err := st.OpenReviewRequests()
	if err != nil {
		return "", err
	}
	var first, attached *store.ReviewRequest
	for i := range asks {
		ask := &asks[i]
		if ask.Repo != repo || ask.Number != number {
			continue
		}
		if first == nil {
			first = ask
		}
		if ask.SessionID != "" {
			attached = ask
			if ask.SessionID == sessionID {
				break
			}
		}
	}
	if first == nil {
		return "", fmt.Errorf("%s#%d has no open review ask on this board, so there is no review to %s", repo, number, act)
	}
	if attached == nil {
		return first.HeadSHA, nil
	}
	if attached.SessionID != sessionID {
		return "", fmt.Errorf("%s#%d is attached to another review session; %s from that session", repo, number, act)
	}
	if attached.SessionHead != "" {
		return attached.SessionHead, nil
	}
	return attached.HeadSHA, nil
}
