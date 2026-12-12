package ui

import (
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestReviewAsksNameThePullRequest(t *testing.T) {
	m := buildModel(t)
	r := store.ReviewRequest{Repo: "example/api", Number: 7, URL: "https://github.com/example/api/pull/7"}
	for _, entry := range reviewAskEntries {
		quoted, text := m.reviewAsk(entry.action, r)
		if quoted == "" || !strings.Contains(text, r.URL) {
			t.Errorf("%s asks %q (%q), want a request that names %s", entry.action, text, quoted, r.URL)
		}
	}
	_, text := m.reviewAsk(keymap.ReviewResolveConflicts, r)
	if !strings.Contains(text, "Do not force-push") {
		t.Errorf("resolving conflicts asks %q, want it to rule out a force-push", text)
	}

	m.reviews = []store.ReviewRequest{{Repo: r.Repo, Number: r.Number, Brief: &store.PRBrief{
		Relevance: store.RelevanceSuperseded, Evidence: "the retry change landed the same fix",
	}}}
	if _, text := m.reviewAsk(keymap.ReviewCloseSuperseded, r); !strings.HasSuffix(text, "Its brief found: the retry change landed the same fix") {
		t.Errorf("closing as superseded asks %q, want the brief's evidence passed on", text)
	}
}

func TestCloseAsSupersededAsksFirst(t *testing.T) {
	for _, tc := range []struct {
		name      string
		relevance string
		warns     bool
	}{
		{"brief calls it superseded", store.RelevanceSuperseded, false},
		{"brief calls it live", store.RelevanceLive, true},
		{"no brief", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			r := store.ReviewRequest{Repo: "example/api", Number: 7, URL: "https://github.com/example/api/pull/7"}
			if tc.relevance != "" {
				r.Brief = &store.PRBrief{Relevance: tc.relevance}
			}
			m.reviewAction(r, keymap.ReviewCloseSuperseded)
			if m.mode != modeConfirmDelete || m.confirm.action != actionReviewSuperseded || m.confirm.review == nil {
				t.Fatalf("closing as superseded left mode %v and confirm %q, want the dialog", m.mode, m.confirm.action)
			}
			if !strings.Contains(m.confirm.label, "example/api#7") {
				t.Errorf("the dialog reads %q, want it to name the pull request", m.confirm.label)
			}
			if warns := strings.Contains(m.confirm.label, "does not call it superseded"); warns != tc.warns {
				t.Errorf("the dialog reads %q, want a warning %v", m.confirm.label, tc.warns)
			}
		})
	}
}

func TestCloseAsSupersededFromChatReturnsToChat(t *testing.T) {
	for _, answer := range []string{"esc", "n", "y"} {
		t.Run(answer, func(t *testing.T) {
			m := buildModel(t)
			review := prepareTestBriefing(t, m)
			m.handleKey(key("ctrl+alt+]"))
			m.handleKey(enterKey())
			if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
				t.Fatalf("Enter should focus the prepared chat, got mode %v", m.mode)
			}
			m.reviewAction(review, keymap.ReviewCloseSuperseded)
			if m.mode != modeConfirmDelete {
				t.Fatalf("closing as superseded left mode %v, want the dialog", m.mode)
			}
			m.handleKey(key(answer))
			if m.mode != modeFocus || m.reviewChatID != review.SessionID {
				t.Errorf("answering %q left mode %v on chat %q, want the chat %q focused", answer, m.mode, m.reviewChatID, review.SessionID)
			}
		})
	}
}

func TestReviewChatListsTheAsks(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	m.handleKey(key("ctrl+alt+]"))
	m.handleKey(enterKey())
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
		t.Fatalf("Enter should focus the prepared chat, got mode %v", m.mode)
	}
	m.actions.returnMode = modeFocus
	entries := m.quickActionEntries()
	for _, ask := range reviewAskEntries {
		if !slices.ContainsFunc(entries, func(entry quickActionEntry) bool { return entry.action == ask.action }) {
			t.Errorf("the review chat's palette leaves out %q", ask.label)
		}
	}

	m.mode = modeList
	if _, cmd := m.askAboutReview(review, keymap.ReviewExplain); cmd == nil {
		t.Fatalf("asking the review chat sent nothing: %q", m.errBar.text)
	}
	if !strings.Contains(m.errBar.text, "to explain it") || !m.errBar.worked() {
		t.Errorf("the status line reads %q, want the ask reported", m.errBar.text)
	}
}
