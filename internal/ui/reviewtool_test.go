package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/store"
)

func reviewCascadeModel(t *testing.T, tools ...string) *Model {
	t.Helper()
	m := buildModel(t)
	m.cfg.Integrations.Reviews.Tools = tools
	if err := m.store.SetSetting(store.AccountRoutingSetting, accounts.Extension); err != nil {
		t.Fatal(err)
	}
	return m
}

// The first preferred CLI whose pool reports quota wins, and its own model
// comes with it.
func TestReviewToolCascadePicksTheFirstCLIWithQuota(t *testing.T) {
	m := reviewCascadeModel(t, "claude", "quietchat")
	m.cfg.Integrations.Reviews.Models = map[string]string{"quietchat": "cheap-model"}
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		if got := req.Candidates; len(got) != 1 || got[0].Name == "" {
			t.Fatalf("chooser asked about %+v, want one candidate", got)
		}
		if req.Candidates[0].Name == "claude" {
			return "", errors.New("pool spent")
		}
		return req.Candidates[0].Name, nil
	})

	tool, model, err := m.reviewTool()
	if err != nil {
		t.Fatal(err)
	}
	if tool != "quietchat" || model != "cheap-model" {
		t.Fatalf("reviewTool = %q %q, want quietchat cheap-model", tool, model)
	}
}

// A single named tool is a pin, not a cascade: the pool's opinion does not
// replace it.
func TestReviewToolPinIgnoresTheCascade(t *testing.T) {
	m := buildModel(t)
	m.cfg.Integrations.Reviews.Tool = "claude"
	useToolChooser(t, func(extension.ToolRequest) (string, error) {
		t.Fatal("a pinned tool should not ask the chooser")
		return "", nil
	})

	tool, _, err := m.reviewTool()
	if err != nil || tool != "claude" {
		t.Fatalf("reviewTool = %q %v, want claude", tool, err)
	}
}

// Without a build chooser, the first installed preferred CLI starts, and the
// account chooser still picks its account at launch.
func TestReviewToolCascadeUsesTheFirstInstalledWithoutAChooser(t *testing.T) {
	m := reviewCascadeModel(t, "quietchat", "claude")
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))

	tool, _, err := m.reviewTool()
	if err != nil || tool != "quietchat" {
		t.Fatalf("reviewTool = %q %v, want quietchat", tool, err)
	}
}

// Own-login mode has no pool reading to rank a candidate by, so the list is
// an order of preference, not a quota query.
func TestReviewToolCascadeUsesTheFirstInstalledInOwnLoginMode(t *testing.T) {
	m := buildModel(t)
	m.cfg.Integrations.Reviews.Tools = []string{"quietchat", "claude"}
	if err := m.store.SetSetting(store.AccountRoutingSetting, accounts.Own); err != nil {
		t.Fatal(err)
	}
	useToolChooser(t, func(extension.ToolRequest) (string, error) {
		t.Fatal("own-login mode has no pool quota to ask about")
		return "", nil
	})

	tool, _, err := m.reviewTool()
	if err != nil || tool != "quietchat" {
		t.Fatalf("reviewTool = %q %v, want quietchat", tool, err)
	}
}

func TestReviewToolCascadeReportsWhyNoCLIQualified(t *testing.T) {
	m := reviewCascadeModel(t, "claude", "quietchat")
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		return "", errors.New(req.Candidates[0].Name + " is spent")
	})

	_, _, err := m.reviewTool()
	if err == nil || !strings.Contains(err.Error(), "claude") || !strings.Contains(err.Error(), "quietchat") {
		t.Fatalf("reviewTool error = %v, want both candidates named", err)
	}
}
