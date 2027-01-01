package followup

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// GitHubSource reads pull requests and Actions runs through the gh CLI,
// with whatever login the operator already has, as the rest of the board
// does. Pull requests go through forge's one batched GraphQL query.
type GitHubSource struct {
	GitHub *forge.GitHub
}

// NewGitHubSource is the board's source.
func NewGitHubSource() *GitHubSource { return &GitHubSource{GitHub: forge.NewGitHub()} }

// PullRequests implements Source.
func (g *GitHubSource) PullRequests(targets []string) (map[string]forge.PR, map[string]CheckError) {
	refs := make([]workspec.Ref, 0, len(targets))
	byKey := map[string]string{}
	for _, target := range targets {
		repo, n := splitPR(target)
		ref := workspec.Ref{Kind: workspec.KindPR, Repo: repo, Number: n}
		refs = append(refs, ref)
		byKey[ref.Key()] = target
	}
	resolved, health := g.GitHub.PRs(refs)
	found := map[string]forge.PR{}
	failed := map[string]CheckError{}
	for key, target := range byKey {
		if pr, ok := resolved[key]; ok {
			found[target] = pr
			continue
		}
		switch {
		case health.Answered[key]:
			failed[target] = CheckError{Reason: "GitHub has no such pull request, or this login cannot see it", Permanent: true}
		case health.Reason != "":
			failed[target] = CheckError{Reason: health.Reason}
		default:
			failed[target] = CheckError{Reason: "GitHub did not answer for this pull request"}
		}
	}
	return found, failed
}

// Run implements Source.
func (g *GitHubSource) Run(repo, id string) (RunState, *CheckError) {
	out, err := g.GitHub.Run("run", "view", id, "--repo", repo, "--json", "status,conclusion,name,url")
	if err != nil {
		reason := ghFailure(err)
		lower := strings.ToLower(reason)
		permanent := strings.Contains(lower, "not found") || strings.Contains(lower, "http 404") || strings.Contains(lower, "could not find")
		return RunState{}, &CheckError{Reason: reason, Permanent: permanent}
	}
	var run RunState
	if err := json.Unmarshal(out, &run); err != nil {
		return RunState{}, &CheckError{Reason: "could not read gh's answer about the run"}
	}
	return run, nil
}

// ghFailure is a failed gh call in one line: its stderr when it printed
// one, else the error.
func ghFailure(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
		return "gh: " + line
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "gh is not installed"
	}
	return "gh: " + err.Error()
}
