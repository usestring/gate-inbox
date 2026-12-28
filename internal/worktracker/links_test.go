package worktracker

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/worklink"
)

func TestLinkContextFromSuperprojectNamesAndMentions(t *testing.T) {
	git := fakeGit{
		remote:     "https://github.com/example-org/super.git",
		submodules: true,
		names: map[string]string{
			"super":         "example-org/super",
			"gadgets":       "example-org/gadgets",
			"tools/widgets": "example-org/widgets",
		},
	}
	tr := New(git, nil, nil)
	tr.Discover(Session{ID: "s1", Dir: "/repo", Text: "opened https://github.com/other-org/sprockets/pull/9"})

	ctx := tr.LinkContext("s1")
	if ctx == nil {
		t.Fatal("no link context after Discover")
	}
	if ctx.Repo != "" {
		t.Fatalf("a superproject root must not claim bare numbers, got repo %q", ctx.Repo)
	}
	for name, want := range map[string]string{
		"gadgets":   "example-org/gadgets",
		"widgets":   "example-org/widgets",
		"sprockets": "other-org/sprockets",
		"super":     "example-org/super",
	} {
		if got := ctx.Names[name]; got != want {
			t.Errorf("Names[%q] = %q, want %q", name, got, want)
		}
	}
	got := worklink.Find("widgets#3 sprockets#4", *ctx)
	if len(got) != 2 || got[0].URL != "https://github.com/example-org/widgets/issues/3" || got[1].URL != "https://github.com/other-org/sprockets/issues/4" {
		t.Fatalf("got %+v", got)
	}

	// The same answer keeps the same pointer, so the board's memo holds.
	tr.Discover(Session{ID: "s1", Dir: "/repo", Text: "opened https://github.com/other-org/sprockets/pull/9"})
	if tr.LinkContext("s1") != ctx {
		t.Fatal("an unchanged context was replaced")
	}

	tr.forget(nil)
	if tr.LinkContext("s1") != nil {
		t.Fatal("a forgotten session kept its link context")
	}
}

func TestLinkContextDropsAConflictedName(t *testing.T) {
	git := fakeGit{remote: "https://github.com/example-org/widgets.git", names: map[string]string{"widgets": "example-org/widgets"}}
	tr := New(git, nil, nil)
	tr.Discover(Session{ID: "s1", Dir: "/repo", Text: "see https://github.com/fork-org/widgets/pull/2"})
	ctx := tr.LinkContext("s1")
	if ctx.Repo != "example-org/widgets" {
		t.Fatalf("repo = %q", ctx.Repo)
	}
	if _, ok := ctx.Names["widgets"]; ok {
		t.Fatalf("a name two owners claim must be dropped, got %q", ctx.Names["widgets"])
	}
}

func TestLinkContextCarriesResolvedTicketTeams(t *testing.T) {
	tr := New(fakeGit{}, nil, nil)
	tr.tickets["ticket:ABC-1"] = forge.Ticket{Identifier: "ABC-1", URL: "https://tracker.example/team/issue/ABC-1/title"}
	tr.Discover(Session{ID: "s1", Dir: "/repo"})
	ctx := tr.LinkContext("s1")
	if got := ctx.Tickets["ABC"]; got != "https://tracker.example/team/issue/" {
		t.Fatalf("Tickets[ABC] = %q", got)
	}
}
