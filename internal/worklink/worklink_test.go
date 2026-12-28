package worklink

import (
	"reflect"
	"testing"
)

// linked is each reference Resolve links as the text it covers and its address, which reads
// better in a failure than byte offsets.
func linked(text string, ctx Context) [][2]string { return linkedAcross(text, ctx, nil) }

func linkedAcross(text string, ctx Context, seams []Seam) [][2]string {
	var out [][2]string
	for _, r := range Resolve(text, ctx, seams) {
		if r.Outcome == Linked {
			out = append(out, [2]string{text[r.Start:r.End], r.URL})
		}
	}
	return out
}

func TestFindFullReferenceLinksAsWritten(t *testing.T) {
	got := linked("Merge example-org/widgets#43 and example-org/gadgets#5198?", Context{})
	want := [][2]string{
		{"example-org/widgets#43", "https://github.com/example-org/widgets/issues/43"},
		{"example-org/gadgets#5198", "https://github.com/example-org/gadgets/issues/5198"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFindShortFormTakesOwnerFromFullReferenceInText(t *testing.T) {
	text := "example-org/widgets#43 supersedes widgets#74; gadgets#5198 is separate"
	got := linked(text, Context{})
	want := [][2]string{
		{"example-org/widgets#43", "https://github.com/example-org/widgets/issues/43"},
		{"widgets#74", "https://github.com/example-org/widgets/issues/74"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFindShortFormTakesOwnerFromSessionNames(t *testing.T) {
	ctx := Context{Names: map[string]string{"gadgets": "example-org/gadgets"}}
	got := linked("see gadgets#5198, Gadgets#12", ctx)
	want := [][2]string{
		{"gadgets#5198", "https://github.com/example-org/gadgets/issues/5198"},
		{"Gadgets#12", "https://github.com/example-org/gadgets/issues/12"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFindLeavesAmbiguousShortFormPlain(t *testing.T) {
	// Two owners stated in the text for one name.
	text := "one-org/widgets#1 and two-org/widgets#2, then widgets#3"
	got := linked(text, Context{})
	if len(got) != 2 || got[0][0] != "one-org/widgets#1" || got[1][0] != "two-org/widgets#2" {
		t.Fatalf("got %q, want only the two full references", got)
	}
	// The text and the session disagree.
	ctx := Context{Names: map[string]string{"widgets": "two-org/widgets"}}
	got = linked("one-org/widgets#1 then widgets#3", ctx)
	if len(got) != 1 {
		t.Fatalf("got %q, want widgets#3 left plain", got)
	}
	// Nobody named it.
	if got := linked("unknown#3", Context{}); got != nil {
		t.Fatalf("got %q, want nothing", got)
	}
}

func TestFindBareNumberNeedsTheSessionRepo(t *testing.T) {
	if got := linked("fixed in #12", Context{}); got != nil {
		t.Fatalf("got %q without a repo", got)
	}
	got := linked("fixed in #12 (#13)", Context{Repo: "example-org/widgets"})
	want := [][2]string{
		{"#12", "https://github.com/example-org/widgets/issues/12"},
		{"#13", "https://github.com/example-org/widgets/issues/13"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFindRefusesLookalikes(t *testing.T) {
	ctx := Context{Repo: "example-org/widgets", Names: map[string]string{"widgets": "example-org/widgets", "page": "example-org/page"}}
	for _, text := range []string{
		"color: #fff;",
		"color: #333333;",
		"color: #0a0a0a",
		"#000",
		"&#38;",
		"https://example.com/page#12",
		"https://github.com/example-org/widgets/pull/5#issuecomment-1",
		"see a/b/widgets#4",
		"config.go#4",
		"v1.2#3",
		"#12abc",
		"#1.5",
		"12#3",
		"x#3y",
		"#12345678",
		"widgets##3",
		"user@widgets#3",
		"path/#3",
	} {
		if got := linked(text, ctx); got != nil {
			t.Errorf("%q: linked %q", text, got)
		}
	}
}

func TestFindAcceptsPunctuationAround(t *testing.T) {
	ctx := Context{Names: map[string]string{"widgets": "example-org/widgets"}}
	for _, text := range []string{
		"(widgets#3)", "`widgets#3`", "**widgets#3**", "widgets#3.", "widgets#3,", "\"widgets#3\"", "· widgets#3",
	} {
		got := linked(text, ctx)
		if len(got) != 1 || got[0][0] != "widgets#3" {
			t.Errorf("%q: got %q", text, got)
		}
	}
}

func TestFindTicketsOnlyForKnownTeams(t *testing.T) {
	ctx := Context{Tickets: map[string]string{"ABC": "https://tracker.example/team/issue/"}}
	got := linked("ABC-12 and UTF-8, SHA-256, XABC-3, ABC-0", ctx)
	want := [][2]string{{"ABC-12", "https://tracker.example/team/issue/ABC-12"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	got = linked("#4 then ABC-7 then widgets#5", Context{
		Repo:    "example-org/widgets",
		Names:   map[string]string{"widgets": "example-org/widgets"},
		Tickets: ctx.Tickets,
	})
	if len(got) != 3 || got[0][0] != "#4" || got[1][0] != "ABC-7" || got[2][0] != "widgets#5" {
		t.Fatalf("got %q, want three spans in order", got)
	}
}

func TestTicketBase(t *testing.T) {
	team, base, ok := TicketBase("ABC-12", "https://tracker.example/team/issue/ABC-12/some-title")
	if !ok || team != "ABC" || base != "https://tracker.example/team/issue/" {
		t.Fatalf("got %q %q %v", team, base, ok)
	}
	if _, _, ok := TicketBase("ABC-12", "https://tracker.example/team/issue/ABC-123"); ok {
		t.Fatal("a longer identifier is not this one")
	}
	if _, _, ok := TicketBase("ABC-12", "http://tracker.example/ABC-12"); ok {
		t.Fatal("only https addresses are trusted")
	}
}

func TestResolveDropsReferencesAtASeamAndLearnsNothingFromThem(t *testing.T) {
	text := "example-organization-x\ny/widgets#43, then widgets#7 and widgets#51\n98"
	upper := len("example-organization-x")
	seams := []Seam{
		{End: upper, Start: upper + 1},
		{End: len(text) - 3, Start: len(text) - 2},
	}
	if got := linkedAcross(text, Context{}, seams); len(got) != 0 {
		t.Fatalf("got %+v, want nothing: the cut halves place nothing and teach nothing", got)
	}
	// "y/widgets#43" is the tail of an owner nobody can read. Unwrapped it may name another
	// owner than the checkout's, so the checkout no longer settles widgets#7 either.
	ctx := Context{Names: map[string]string{"widgets": "example-org/widgets"}}
	if got := linkedAcross(text, ctx, seams); len(got) != 0 {
		t.Fatalf("got %q, want nothing: a cut owner makes the name unreadable", got)
	}
	// A short form cut only at its end has no owner to lose, so it teaches nothing either way.
	text = "widgets#7 and widgets#51\n98"
	seams = []Seam{{End: len(text) - 3, Start: len(text) - 2}}
	got := linkedAcross(text, ctx, seams)
	if len(got) != 1 || got[0][0] != "widgets#7" {
		t.Fatalf("got %q, want only widgets#7", got)
	}
}
