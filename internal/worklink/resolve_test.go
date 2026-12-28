package worklink

import (
	"reflect"
	"strings"
	"testing"
)

// outcomeOf is the one reference in text whose written form is ref.
func outcomeOf(t *testing.T, text, ref string, ctx Context, seams []Seam) Reference {
	t.Helper()
	for _, r := range Resolve(text, ctx, seams) {
		if text[r.Start:r.End] == ref {
			return r
		}
	}
	t.Fatalf("%q: no reference %q", text, ref)
	return Reference{}
}

func TestResolveShortForm(t *testing.T) {
	names := map[string]string{"widgets": "example-org/widgets"}
	one := map[string][]string{"widgets": {"example-org/widgets"}}
	two := map[string][]string{"widgets": {"example-org/widgets", "fork-org/widgets"}}
	other := map[string][]string{"widgets": {"other-org/widgets"}}
	for _, tc := range []struct {
		name       string
		text       string
		ctx        Context
		outcome    Outcome
		source     Source
		repo       string
		candidates []string
	}{
		// Rule 1: the screen and the checkout, as before the catalog.
		{"screen alone", "example-org/widgets#1 widgets#3", Context{}, Linked, SourceScreen, "example-org/widgets", nil},
		{"checkout alone", "widgets#3", Context{Names: names}, Linked, SourceCheckout, "example-org/widgets", nil},
		{"screen and checkout agree", "Example-Org/widgets#1 widgets#3", Context{Names: names}, Linked, SourceCheckout, "example-org/widgets", nil},
		{"screen and checkout disagree", "other-org/widgets#1 widgets#3", Context{Names: names}, Contradicted, SourceNone, "widgets",
			[]string{"example-org/widgets", "other-org/widgets"}},
		{"screen names two owners", "example-org/widgets#1 other-org/widgets#2 widgets#3", Context{}, Ambiguous, SourceNone, "widgets",
			[]string{"example-org/widgets", "other-org/widgets"}},

		// Rule 2: the catalog fills silence only.
		{"catalog one", "widgets#3", Context{Known: one}, Linked, SourceCatalog, "example-org/widgets", nil},
		{"catalog several", "widgets#3", Context{Known: two}, Ambiguous, SourceNone, "widgets",
			[]string{"example-org/widgets", "fork-org/widgets"}},
		{"catalog none", "widgets#3", Context{Known: map[string][]string{"gadgets": {"example-org/gadgets"}}}, Unknown, SourceNone, "widgets", nil},
		{"no catalog", "widgets#3", Context{}, Unknown, SourceNone, "widgets", nil},
		{"catalog case and repeats", "Widgets#3", Context{Known: map[string][]string{"widgets": {"example-org/widgets", "EXAMPLE-ORG/widgets"}}},
			Linked, SourceCatalog, "example-org/widgets", nil},
		{"catalog entry unfit for an address dropped", "widgets#3",
			Context{Known: map[string][]string{"widgets": {"example-org/widgets", "bad org/widgets?x", "no-slash"}}},
			Linked, SourceCatalog, "example-org/widgets", nil},

		// Rule 3: the catalog against the screen and the checkout.
		{"catalog contradicts the screen", "other-org/widgets#1 widgets#3", Context{Known: one}, Contradicted, SourceNone, "widgets",
			[]string{"example-org/widgets", "other-org/widgets"}},
		{"screen settles between catalogued owners", "fork-org/widgets#1 widgets#3", Context{Known: two}, Linked, SourceScreen, "fork-org/widgets", nil},
		{"catalog silent on the name, screen stands", "other-org/widgets#1 widgets#3", Context{Known: map[string][]string{"gadgets": {"example-org/gadgets"}}},
			Linked, SourceScreen, "other-org/widgets", nil},
		{"checkout outranks the catalog", "widgets#3", Context{Names: names, Known: other}, Linked, SourceCheckout, "example-org/widgets", nil},
		{"checkout outranks the catalog with the screen agreeing", "example-org/widgets#1 widgets#3", Context{Names: names, Known: other},
			Linked, SourceCheckout, "example-org/widgets", nil},
		{"checkout outranks several catalogued", "widgets#3", Context{Names: names, Known: two}, Linked, SourceCheckout, "example-org/widgets", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := outcomeOf(t, tc.text, strings.Fields(tc.text)[len(strings.Fields(tc.text))-1], tc.ctx, nil)
			if r.Outcome != tc.outcome || r.Source != tc.source || !strings.EqualFold(r.Repo, tc.repo) || !reflect.DeepEqual(r.Candidates, tc.candidates) {
				t.Fatalf("got %v/%v repo %q candidates %q, want %v/%v repo %q candidates %q",
					r.Outcome, r.Source, r.Repo, r.Candidates, tc.outcome, tc.source, tc.repo, tc.candidates)
			}
			if (r.Outcome == Linked) != (r.URL != "") {
				t.Fatalf("outcome %v with URL %q", r.Outcome, r.URL)
			}
			if r.Outcome == Linked && !strings.EqualFold(r.URL, "https://github.com/"+tc.repo+"/issues/3") {
				t.Fatalf("URL %q", r.URL)
			}
		})
	}
}

// Rule 4: nothing breaks a tie between catalogued owners, whatever else is on the screen.
func TestResolveCatalogNeverBreaksATie(t *testing.T) {
	ctx := Context{
		Known: map[string][]string{"widgets": {"fork-org/widgets", "example-org/widgets"}},
		Names: map[string]string{"gadgets": "example-org/gadgets"},
		Repo:  "example-org/gadgets",
	}
	// The most recent owner written, another repository of the same owner, a title: none of it
	// chooses.
	text := "example-org/gadgets#9 (Fix widgets) and #4, then widgets#3 and widgets#3"
	for _, r := range Resolve(text, ctx, nil) {
		if r.Repo == "widgets" && r.Outcome != Ambiguous {
			t.Fatalf("%q: got %v, want Ambiguous", text[r.Start:r.End], r.Outcome)
		}
	}
}

// Rule 5: a bare number means the session's repository and never the catalog, and a reference
// at a seam is Broken.
func TestResolveBareNumberAndSeams(t *testing.T) {
	ctx := Context{Known: map[string][]string{"": {"example-org/widgets"}, "widgets": {"example-org/widgets"}}}
	if r := outcomeOf(t, "see #12", "#12", ctx, nil); r.Outcome != Unknown || r.URL != "" {
		t.Fatalf("bare number without Repo: %+v", r)
	}
	ctx.Repo = "example-org/gadgets"
	if r := outcomeOf(t, "see #12", "#12", ctx, nil); r.Outcome != Linked || r.Source != SourceCheckout ||
		r.URL != "https://github.com/example-org/gadgets/issues/12" {
		t.Fatalf("bare number: %+v", r)
	}

	text := "example-org/widgets#4\n3 then #5\n1 and ABC-1\n2"
	ctx.Tickets = map[string]string{"ABC": "https://tracker.example/issue/"}
	var seams []Seam
	for i := range len(text) {
		if text[i] == '\n' {
			seams = append(seams, Seam{End: i, Start: i + 1})
		}
	}
	for _, ref := range []string{"example-org/widgets#4", "#5", "ABC-1"} {
		r := outcomeOf(t, text, ref, ctx, seams)
		if r.Outcome != Broken || r.URL != "" || r.Source != SourceNone {
			t.Errorf("%q at a seam: %+v", ref, r)
		}
	}
}

func TestResolveFullAndTicketReferences(t *testing.T) {
	ctx := Context{
		Known:   map[string][]string{"widgets": {"example-org/widgets"}},
		Tickets: map[string]string{"ABC": "https://tracker.example/issue/"},
	}
	got := Resolve("other-org/widgets#4 ABC-12", ctx, nil)
	want := []Reference{
		{Span: Span{0, 19, "https://github.com/other-org/widgets/issues/4"}, Repo: "other-org/widgets", Number: "4", Source: SourceWritten, Outcome: Linked},
		{Span: Span{20, 26, "https://tracker.example/issue/ABC-12"}, Ticket: "ABC-12", Source: SourceTicket, Outcome: Linked},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	// A ticket key running straight into a reference is the reference's name, not a ticket.
	for _, text := range []string{"ABC-12#3", "ABC-1.0#3", "ABC-1.-#3"} {
		if got := Resolve(text, ctx, nil); len(got) != 1 || got[0].Ticket != "" {
			t.Fatalf("%q: got %+v", text, got)
		}
	}
}

func TestOutcomeAndSourceNames(t *testing.T) {
	if Contradicted.String() != "contradicted" || SourceCatalog.String() != "catalog" || Outcome(99).String() != "outcome(99)" {
		t.Fatal("names")
	}
}

// fuzzContext builds a context from a few bytes, with names drawn from a small set so the fuzzer
// lands on references the context speaks for.
var fuzzNames = []string{"widgets", "gadgets", "gizmos"}
var fuzzOwners = []string{"example-org", "fork-org", "other-org"}

func fuzzContext(seed uint64) Context {
	ctx := Context{}
	if seed&1 != 0 {
		ctx.Repo = "example-org/widgets"
	}
	seed >>= 1
	for _, name := range fuzzNames {
		if seed&1 != 0 {
			if ctx.Names == nil {
				ctx.Names = map[string]string{}
			}
			ctx.Names[name] = fuzzOwners[(seed>>1)%3] + "/" + name
		}
		seed >>= 3
		if seed&1 != 0 {
			if ctx.Known == nil {
				ctx.Known = map[string][]string{}
			}
			ctx.Known[name] = []string{fuzzOwners[(seed>>1)%3] + "/" + name}
		}
		seed >>= 3
	}
	if seed&1 != 0 {
		ctx.Tickets = map[string]string{"ABC": "https://tracker.example/issue/"}
	}
	return ctx
}

// FuzzResolveSecondOwnerNeverAddsALink checks that adding a second owner for a name in the
// catalog never adds or retargets a link.
//
// Narrowed: a short form the screen alone names, which the one catalogued owner contradicted,
// links once the catalog also holds the screen's owner. That is rule 3 working, not the catalog
// choosing: the address is the one the text wrote itself.
func FuzzResolveSecondOwnerNeverAddsALink(f *testing.F) {
	for _, s := range []string{
		"widgets#3", "fork-org/widgets#1 widgets#3", "example-org/widgets#1 widgets#3 gadgets#4",
		"#12 and gizmos#7 then ABC-3", "other-org/gadgets#9, gadgets#10 (widgets#2)",
	} {
		f.Add(s, uint64(0x5a5a5), uint8(0), uint8(1))
		f.Add(s, uint64(0xfffff), uint8(1), uint8(2))
	}
	f.Fuzz(func(t *testing.T, text string, seed uint64, nameAt, ownerAt uint8) {
		ctx := fuzzContext(seed)
		name := fuzzNames[int(nameAt)%len(fuzzNames)]
		if len(ctx.Known[name]) == 0 {
			if ctx.Known == nil {
				ctx.Known = map[string][]string{}
			}
			ctx.Known[name] = []string{fuzzOwners[0] + "/" + name}
		}
		added := fuzzOwners[int(ownerAt)%len(fuzzOwners)] + "/" + name
		more := ctx
		more.Known = map[string][]string{}
		for k, v := range ctx.Known {
			more.Known[k] = v
		}
		more.Known[name] = append(append([]string(nil), ctx.Known[name]...), added)

		before := Resolve(text, ctx, nil)
		after := Resolve(text, more, nil)
		if len(before) != len(after) {
			t.Fatalf("%q: %d references became %d", text, len(before), len(after))
		}
		for i, a := range after {
			b := before[i]
			if a.Start != b.Start || a.End != b.End {
				t.Fatalf("%q: reference %d moved", text, i)
			}
			if a.Outcome != Linked {
				continue
			}
			if b.Outcome == Linked {
				if a.URL != b.URL {
					t.Fatalf("%q: %q retargeted from %s to %s", text, text[a.Start:a.End], b.URL, a.URL)
				}
				continue
			}
			if a.Source == SourceScreen && strings.EqualFold(a.Repo, added) && b.Outcome == Contradicted {
				continue
			}
			t.Fatalf("%q: %q linked to %s only after adding %s (was %v)", text, text[a.Start:a.End], a.URL, added, b.Outcome)
		}
	})
}

// FuzzResolveInvariants checks what holds of every reference: only a Linked one has an address,
// candidates only where there is a choice, spans in order inside the text.
func FuzzResolveInvariants(f *testing.F) {
	for _, s := range []string{"widgets#3", "a/widgets#1 b/widgets#2 widgets#3 #4 ABC-5", "x\n#12\n3"} {
		f.Add(s, uint64(0xfffff), uint16(3))
	}
	f.Fuzz(func(t *testing.T, text string, seed uint64, seamAt uint16) {
		var seams []Seam
		if at := int(seamAt); at > 0 && at < len(text) {
			seams = []Seam{{End: at, Start: at}}
		}
		prev := 0
		for _, r := range Resolve(text, fuzzContext(seed), seams) {
			if r.Start < prev || r.End <= r.Start || r.End > len(text) {
				t.Fatalf("%q: span %d-%d after %d", text, r.Start, r.End, prev)
			}
			prev = r.End
			if (r.Outcome == Linked) != (r.URL != "") || (r.Outcome == Linked) != (r.Source != SourceNone) {
				t.Fatalf("%q: %+v", text, r)
			}
			if len(r.Candidates) > 0 && r.Outcome != Ambiguous && r.Outcome != Contradicted {
				t.Fatalf("%q: candidates on %+v", text, r)
			}
			if strings.ContainsAny(r.URL, " \t\n\x1b\a") {
				t.Fatalf("%q: address %q", text, r.URL)
			}
		}
	})
}

// A name the seam cut off from its number, or cut in two, is read back across the seam, so the
// owner written before it still contradicts the checkout.
func TestResolveReadsANameBackAcrossSeams(t *testing.T) {
	ctx := Context{Names: map[string]string{"widgets": "fork-org/widgets"}}
	for _, text := range []string{
		"example-org/widgets\n#43 then widgets#3",
		"example-org/widg\nets#43 then widgets#3",
		"example-org/wi\ndg\nets#43 then widgets#3",
	} {
		var seams []Seam
		for i := range len(text) {
			if text[i] == '\n' {
				seams = append(seams, Seam{End: i, Start: i + 1})
			}
		}
		if got := linkedAcross(text, ctx, seams); got != nil {
			t.Errorf("%q: linked %q", text, got)
		}
		if got := linked(strings.ReplaceAll(text, "\n", ""), ctx); got[len(got)-1][0] == "widgets#3" {
			t.Errorf("%q unwrapped links widgets#3", text)
		}
	}
}

// A reference that stops short of a seam inside its word is cut too: "widgets#1-" before a seam
// may be "widgets#1-b" whole, which is no reference.
func TestResolveWordRunningIntoASeamIsBroken(t *testing.T) {
	ctx := Context{Names: map[string]string{"widgets": "example-org/widgets"}}
	text := "widgets#1-\nb (widgets#2.\nx widgets#3 \nend"
	var seams []Seam
	for i := range len(text) {
		if text[i] == '\n' {
			seams = append(seams, Seam{End: i, Start: i + 1})
		}
	}
	got := linkedAcross(text, ctx, seams)
	if len(got) != 1 || got[0][0] != "widgets#3" {
		t.Fatalf("got %q, want only widgets#3, whose word ends before the seam", got)
	}
}

func TestReferenceFormIsHowItWasWritten(t *testing.T) {
	ctx := Context{Repo: "example-org/widgets", Names: map[string]string{"widgets": "example-org/widgets"},
		Tickets: map[string]string{"ABC": "https://tickets.example/ABC-"}}
	text := "example-org/widgets#1 widgets#2 #3 ABC-4 gizmos#5"
	want := []Form{FormFull, FormShort, FormBare, FormTicket, FormShort}
	refs := Resolve(text, ctx, nil)
	if len(refs) != len(want) {
		t.Fatalf("%d references, want %d: %+v", len(refs), len(want), refs)
	}
	for i, ref := range refs {
		if got := ref.Form(text); got != want[i] {
			t.Errorf("%q is %s, want %s", text[ref.Start:ref.End], got, want[i])
		}
	}
}
