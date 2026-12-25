package sessioncmd

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// PRBriefInput is the structured brief a review session records on a pull request.
type PRBriefInput struct {
	Repo      string
	Number    int
	Intent    string
	Summary   string
	Relevance string
	Evidence  string
	Risks     string
	Conflicts string
	Split     string
	Status    string
	NextStep  string
}

// PRBrief records the brief on a pull request with an open review ask, replacing any earlier
// one, so the queue and the pull request's page can show it.
func PRBrief(configDir, sessionID string, in PRBriefInput, now time.Time) (string, error) {
	if err := validSession(sessionID); err != nil {
		return "", err
	}
	in.Relevance = strings.ToLower(strings.TrimSpace(in.Relevance))
	switch {
	case !strings.Contains(in.Repo, "/") || in.Number <= 0:
		return "", fmt.Errorf("name the pull request as repo owner/name and its number")
	case strings.TrimSpace(in.Summary) == "":
		return "", fmt.Errorf("the summary is empty")
	case strings.TrimSpace(in.NextStep) == "":
		return "", fmt.Errorf("the next step is empty")
	case !slices.Contains(store.Relevances, in.Relevance):
		return "", fmt.Errorf("relevance %q is not one of %s", in.Relevance, strings.Join(store.Relevances, ", "))
	}
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		return "", err
	}
	defer st.Close()
	head, err := reviewAskHead(st, in.Repo, in.Number, sessionID, "brief")
	if err != nil {
		return "", err
	}
	err = st.SetPRBrief(store.PRBrief{
		Repo: in.Repo, Number: in.Number, HeadSHA: head, SessionID: sessionID,
		Intent: in.Intent, Summary: in.Summary, Relevance: in.Relevance, Evidence: in.Evidence, Risks: in.Risks,
		Conflicts: in.Conflicts, Split: in.Split, Status: in.Status, NextStep: in.NextStep,
	}, now)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("recorded the brief on %s#%d; the review queue and the pull request's page show it", in.Repo, in.Number), nil
}
