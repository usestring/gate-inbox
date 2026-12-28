// Package worklink finds the work references a person writes in prose -- "owner/repo#12",
// "repo#12", "#12", a ticket key -- and says where each one lives, so the board can draw it as a
// link.
//
// It never asks the network. A reference is linked only when the text and what the board already
// knows about the session name one place for it; anything that could point at two places, or at
// a place nobody named, stays plain text. A missing link costs a reader a search; a link to the
// wrong pull request looks exactly like a right one.
package worklink

import (
	"slices"
	"strconv"
	"strings"
)

// Context is what a session's surroundings say about the references in its text.
type Context struct {
	// Repo is the session's own repository as "owner/name", which is what a bare "#12" means.
	// Empty when that is unclear, as at a superproject root whose work is in its submodules.
	Repo string
	// Names maps a short name, lowercased, to the "owner/name" it means: the session's
	// repository, its superproject and each submodule, and repositories the board already
	// tracks pull requests in. Callers leave out a name that means two repositories.
	Names map[string]string
	// Known maps a lowercased short name to every "owner/name" the catalog holds for it, a fork's
	// parent included. Nil unless a complete listing backs it.
	Known map[string][]string
	// Tickets maps a ticket team key, uppercased, to the address a ticket of that team lives
	// under, ending in the slash its identifier follows.
	Tickets map[string]string
}

// Span is one reference found in a text: the byte range it covers and the address it links to.
type Span struct {
	Start, End int
	URL        string
}

// Outcome is what Resolve made of a reference.
type Outcome uint8

const (
	// Linked: one place, which URL holds.
	Linked Outcome = iota
	// Ambiguous: the evidence names more than one place, listed in Candidates.
	Ambiguous
	// Unknown: nothing names a place for it.
	Unknown
	// Broken: it touches a seam, so it may be half of a longer reference.
	Broken
	// Contradicted: the screen names one owner and the checkout or the catalog another; both
	// are in Candidates.
	Contradicted
)

var outcomeNames = [...]string{"linked", "ambiguous", "unknown", "broken", "contradicted"}

func (o Outcome) String() string {
	if int(o) < len(outcomeNames) {
		return outcomeNames[o]
	}
	return "outcome(" + strconv.Itoa(int(o)) + ")"
}

// Source is the evidence that placed a linked reference. It is SourceNone unless the reference is
// Linked.
type Source uint8

const (
	SourceNone Source = iota
	// SourceWritten: the reference names its owner itself, "owner/repo#12".
	SourceWritten
	// SourceScreen: a full reference elsewhere in the text names the short form's owner.
	SourceScreen
	// SourceCheckout: the session's own repository, submodules or tracked pull requests.
	SourceCheckout
	// SourceCatalog: the only repository of that name the catalog holds.
	SourceCatalog
	// SourceTicket: a ticket key of a team whose address the board knows.
	SourceTicket
)

var sourceNames = [...]string{"none", "written", "screen", "checkout", "catalog", "ticket"}

func (s Source) String() string {
	if int(s) < len(sourceNames) {
		return sourceNames[s]
	}
	return "source(" + strconv.Itoa(int(s)) + ")"
}

// Form is how a reference was written.
type Form uint8

const (
	// FormFull: "owner/repo#12".
	FormFull Form = iota
	// FormShort: "repo#12".
	FormShort
	// FormBare: "#12".
	FormBare
	// FormTicket: "ABC-12".
	FormTicket
)

var formNames = [...]string{"full", "short", "bare", "ticket"}

func (f Form) String() string {
	if int(f) < len(formNames) {
		return formNames[f]
	}
	return "form(" + strconv.Itoa(int(f)) + ")"
}

// Form is how r was written in text, the text Resolve returned it from.
func (r Reference) Form(text string) Form {
	if r.Ticket != "" {
		return FormTicket
	}
	written := ""
	if 0 <= r.Start && r.Start <= r.End && r.End <= len(text) {
		written = text[r.Start:r.End]
	}
	hash := strings.IndexByte(written, '#')
	switch {
	case hash == 0:
		return FormBare
	case hash > 0 && strings.IndexByte(written[:hash], '/') >= 0:
		return FormFull
	default:
		return FormShort
	}
}

// Reference is one reference found in a text and what became of it.
type Reference struct {
	Span // URL empty unless Outcome is Linked
	// Repo is "owner/name" when Linked, else the name as written; Number the digits after '#'.
	Repo, Number string
	// Ticket is the key, "ABC-12", of a ticket reference.
	Ticket string
	// Candidates are the sorted "owner/name" choices when Ambiguous or Contradicted.
	Candidates []string
	Source     Source
	Outcome    Outcome
}

// issueURL is where a GitHub reference lives. GitHub's /issues/N redirects to /pull/N when N is
// a pull request, and the other way round, so one address serves a number of either kind.
func issueURL(repo string, number string) string {
	return "https://github.com/" + repo + "/issues/" + number
}

// Seam is a line break in text that may have fallen inside a word: End is where the upper line's
// text stops and Start where the lower line's resumes. A terminal program that wraps its own
// output breaks a word longer than its width at that width, so the text on either side of such a
// break can be the two halves of one reference rather than two of their own.
type Seam struct{ End, Start int }

// Resolve returns every reference in text, in order, with what ctx and the text together say
// about it. Only a Linked reference carries a URL.
//
// A full "owner/repo#12" is linked as written. A short "repo#12" is placed by, in order:
//
//   - the screen and the checkout: a full reference elsewhere in the text, and ctx.Names. Either
//     alone links; the two disagreeing, or the text naming two owners, leaves it plain.
//   - the catalog, ctx.Known, only where neither of those names it: one repository of that name
//     links, several is Ambiguous, none is Unknown. Where only the screen names an owner, the
//     catalog can contradict it, holding the name for other owners only, but never chooses
//     between owners on its own.
//
// A bare "#12" means ctx.Repo and nothing else. Nothing breaks a tie: not recency, not whether
// the number exists, not a title.
//
// A reference whose word runs to a seam's End or from its Start may be cut short -- "#51" of
// "#5198", or "g/widgets#43" of "example-org/widgets#43" -- so it is Broken: never linked, and
// never evidence of who owns a name. Where it, or the word a seam cut, names an owner nobody can
// read whole, the screen's word on that name is unreadable, so its other short forms stay plain.
func Resolve(text string, ctx Context, seams []Seam) []Reference {
	// cut is whether the word holding start:end runs into a seam: "B#1-" before one is "B#1-B"
	// unwrapped, which is no reference at all.
	cut := func(start, end int) bool {
		if len(seams) == 0 {
			return false
		}
		wordStart, wordEnd := start, end
		for wordStart > 0 && !isSpace(text[wordStart-1]) {
			wordStart--
		}
		for wordEnd < len(text) && !isSpace(text[wordEnd]) {
			wordEnd++
		}
		for _, s := range seams {
			if end <= s.End && s.End <= wordEnd || wordStart <= s.Start && s.Start <= start {
				return true
			}
		}
		return false
	}
	var refs []ref
	if strings.IndexByte(text, '#') >= 0 {
		refs = scanRefs(text)
	}
	var tickets []Span
	if len(ctx.Tickets) > 0 {
		tickets = scanTickets(text, ctx.Tickets)
	}
	if len(refs) == 0 && len(tickets) == 0 {
		return nil
	}
	if len(refs) > 0 && len(tickets) > 0 {
		// A key at the head of a name, "ABC-1.0#1", is part of that name, not a ticket.
		tickets = slices.DeleteFunc(tickets, func(t Span) bool {
			return slices.ContainsFunc(refs, func(r ref) bool { return r.start < t.End && t.Start < r.end })
		})
	}

	// screen is what the text's own full references say about each short name.
	var screen map[string]*claim
	at := func(repo string) *claim {
		if screen == nil {
			screen = map[string]*claim{}
		}
		name := strings.ToLower(repo)
		c := screen[name]
		if c == nil {
			c = &claim{}
			screen[name] = c
		}
		return c
	}
	for _, r := range refs {
		switch {
		case r.owner == "":
		case cut(r.start, r.end):
			at(r.repo).unreadable = true
		default:
			c := at(r.repo)
			c.owners = addFold(c.owners, r.full(text))
		}
	}
	// A seam can also hide an owner no reference in text shows: "#43" whose name and owner
	// ended the row above, or "ets#43" whose "example-org/widg" did. Read the word across each
	// seam whole, as the unwrapped text has it, and let any owner there make its name unreadable.
	// Only a seam with a '#' beside it can cut a reference; where a word spans several seams,
	// the one next to its '#' reads all of it.
	for _, s := range seams {
		if !hashBeside(text, s) {
			continue
		}
		for _, r := range scanRefs(wordAcross(text, seams, s)) {
			if r.owner != "" {
				at(r.repo).unreadable = true
			}
		}
	}

	out := make([]Reference, 0, len(refs)+len(tickets))
	ti := 0
	flushTickets := func(before int) {
		for ; ti < len(tickets) && tickets[ti].Start < before; ti++ {
			s := tickets[ti]
			ref := Reference{Span: s, Ticket: text[s.Start:s.End], Source: SourceTicket, Outcome: Linked}
			if cut(s.Start, s.End) {
				ref.URL, ref.Source, ref.Outcome = "", SourceNone, Broken
			}
			out = append(out, ref)
		}
	}
	for _, r := range refs {
		flushTickets(r.start)
		ref := Reference{Span: Span{Start: r.start, End: r.end}, Repo: r.repo, Number: r.number}
		if r.owner != "" {
			ref.Repo = r.full(text)
		}
		switch {
		case cut(r.start, r.end):
			ref.Outcome = Broken
		case r.owner != "":
			ref.Outcome, ref.Source = Linked, SourceWritten
		case r.repo != "":
			name := strings.ToLower(r.repo)
			ref.Outcome, ref.Source, ref.Candidates = resolveName(screen[name], ctx.Names[name], ctx.Known[name])
			if ref.Outcome == Linked {
				ref.Repo = ref.Candidates[0]
				ref.Candidates = nil
			}
		case ctx.Repo != "":
			ref.Repo, ref.Outcome, ref.Source = ctx.Repo, Linked, SourceCheckout
		default:
			ref.Outcome = Unknown
		}
		if ref.Outcome == Linked {
			ref.URL = issueURL(ref.Repo, r.number)
		}
		out = append(out, ref)
	}
	flushTickets(len(text) + 1)
	return out
}

// Find is the span of every reference Resolve links in text, in order.
func Find(text string, ctx Context) []Span {
	var spans []Span
	for _, r := range Resolve(text, ctx, nil) {
		if r.Outcome == Linked {
			spans = append(spans, r.Span)
		}
	}
	return spans
}

// wordAcross is the word that seam s may have cut, its pieces on either side joined, through
// further seams where the word runs on into one. A seam out of order with text gives "".
func wordAcross(text string, seams []Seam, s Seam) string {
	if s.End < 0 || s.End > s.Start || s.Start > len(text) {
		return ""
	}
	seamAt := func(start bool, pos int) (Seam, bool) {
		for _, o := range seams {
			if o.End >= 0 && o.End <= o.Start && o.Start <= len(text) && (start && o.Start == pos || !start && o.End == pos) {
				return o, true
			}
		}
		return Seam{}, false
	}
	var pieces []string
	for end, hops := s.End, 0; hops <= len(seams); hops++ {
		i := end
		for i > 0 && !isSpace(text[i-1]) {
			i--
		}
		pieces = append(pieces, text[i:end])
		prev, ok := seamAt(true, i)
		if !ok || prev.End >= i {
			break
		}
		end = prev.End
	}
	slices.Reverse(pieces)
	for start, hops := s.Start, 0; hops <= len(seams); hops++ {
		j := start
		for j < len(text) && !isSpace(text[j]) {
			j++
		}
		pieces = append(pieces, text[start:j])
		next, ok := seamAt(false, j)
		if !ok || next.Start <= j {
			break
		}
		start = next.Start
	}
	return strings.Join(pieces, "")
}

// hashBeside is whether the word ending at s.End or the one starting at s.Start holds a '#'.
func hashBeside(text string, s Seam) bool {
	if s.End < 0 || s.End > s.Start || s.Start > len(text) {
		return false
	}
	for i := s.End; i > 0 && !isSpace(text[i-1]); i-- {
		if text[i-1] == '#' {
			return true
		}
	}
	for j := s.Start; j < len(text) && !isSpace(text[j]); j++ {
		if text[j] == '#' {
			return true
		}
	}
	return false
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// claim is what the screen says about one short name: the owners its full references give it,
// and whether a reference cut at a seam gave it one that cannot be read.
type claim struct {
	owners     []string
	unreadable bool
}

// resolveName places a short name from the screen's claim, the checkout's repository and the
// catalog's. When Linked, the repository is the one candidate returned.
func resolveName(screen *claim, checkout string, known []string) (Outcome, Source, []string) {
	switch {
	case screen != nil && (screen.unreadable || len(screen.owners) != 1):
		return Ambiguous, SourceNone, choices(screen.owners, checkout)
	case screen != nil && checkout != "":
		if strings.EqualFold(screen.owners[0], checkout) {
			return Linked, SourceCheckout, []string{checkout}
		}
		return Contradicted, SourceNone, choices(screen.owners, checkout)
	case screen != nil:
		known = catalogued(known)
		if len(known) == 0 || containsFold(known, screen.owners[0]) {
			return Linked, SourceScreen, screen.owners
		}
		return Contradicted, SourceNone, choices(known, screen.owners[0])
	case checkout != "":
		return Linked, SourceCheckout, []string{checkout}
	}
	known = catalogued(known)
	switch len(known) {
	case 0:
		return Unknown, SourceNone, nil
	case 1:
		return Linked, SourceCatalog, known
	}
	return Ambiguous, SourceNone, choices(known, "")
}

// catalogued is the catalog's distinct well-formed "owner/name" entries for one name. It
// allocates only when it has to drop one.
func catalogued(known []string) []string {
	clean := true
	for i, full := range known {
		if !validFull(full) || containsFold(known[:i], full) {
			clean = false
			break
		}
	}
	if clean {
		return known
	}
	var out []string
	for _, full := range known {
		if validFull(full) {
			out = addFold(out, full)
		}
	}
	return out
}

// validFull is whether full is one "owner/name" safe to put in an address.
func validFull(full string) bool {
	owner, name, ok := strings.Cut(full, "/")
	if !ok || !validOwner(owner) || !validRepo(name) {
		return false
	}
	for i := 0; i < len(owner); i++ {
		if !isOwnerByte(owner[i]) {
			return false
		}
	}
	for i := 0; i < len(name); i++ {
		if !isRepoByte(name[i]) {
			return false
		}
	}
	return true
}

// choices is list and extra, distinct regardless of case and sorted, as a new slice.
func choices(list []string, extra string) []string {
	out := make([]string, 0, len(list)+1)
	for _, full := range list {
		out = addFold(out, full)
	}
	if extra != "" {
		out = addFold(out, extra)
	}
	slices.SortFunc(out, func(a, b string) int {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	return out
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

func addFold(list []string, s string) []string {
	if containsFold(list, s) {
		return list
	}
	return append(list, s)
}

// ref is one "#N" with whatever named it: an owner and repository, a repository, or nothing.
type ref struct {
	start, end  int
	owner, repo string
	number      string
}

// full is the "owner/repo" a full reference names, as written in text.
func (r ref) full(text string) string { return text[r.start : r.end-len(r.number)-1] }

// maxDigits bounds the number. Seven digits covers every repository there is; a longer run is a
// hash, an id or a colour rather than an issue.
const maxDigits = 7

// scanRefs finds every "#N" that reads as a reference, with the name written before it.
//
// What it refuses matters more than what it takes. "#fff" and "#0a0" are colours, "&#38;" is an
// entity, "page#12" inside a URL is a fragment, "v1.2#3" and "a/b/c#4" are paths, "#12abc" is a
// word: none is linked. A reference must start the text or follow a space or bracket-like
// punctuation, and the number must end at something that is not part of a word.
func scanRefs(text string) []ref {
	var refs []ref
	for i := 0; i < len(text); i++ {
		if text[i] != '#' {
			continue
		}
		digits := i + 1
		end := digits
		for end < len(text) && end-digits <= maxDigits && isDigit(text[end]) {
			end++
		}
		if end == digits || end-digits > maxDigits || text[digits] == '0' || !endsReference(text, end) {
			continue
		}
		r := ref{end: end, number: text[digits:end]}
		start := i
		for start > 0 && isRepoByte(text[start-1]) {
			start--
		}
		r.repo = text[start:i]
		if r.repo == "" && end < len(text) && text[end] == ';' {
			// "color: #333333;" is a declaration, and a colour can be all digits. A bare
			// number ending a statement is code far more often than prose.
			continue
		}
		if start > 0 && text[start-1] == '/' && r.repo != "" {
			ownerEnd := start - 1
			ownerStart := ownerEnd
			for ownerStart > 0 && isOwnerByte(text[ownerStart-1]) {
				ownerStart--
			}
			r.owner = text[ownerStart:ownerEnd]
			start = ownerStart
			if !validOwner(r.owner) {
				continue
			}
		}
		if r.repo != "" && !validRepo(r.repo) {
			continue
		}
		if !startsReference(text, start) {
			continue
		}
		r.start = start
		refs = append(refs, r)
		i = end - 1
	}
	return refs
}

// startsReference is whether a reference may begin at start: at the start of the text, or after
// a space or punctuation that cannot be part of a path, an address or a word.
func startsReference(text string, start int) bool {
	if start == 0 {
		return true
	}
	switch c := text[start-1]; c {
	case ' ', '\t', '\n', '(', '[', '{', '<', '"', '\'', '`', ',', ';', '*', '_', '|', '>', '=':
		return true
	default:
		// A non-ASCII byte before the reference is a rune such as a bullet, a box edge or a
		// curly quote, none of which runs on into a name.
		return c >= 0x80
	}
}

// endsReference is whether the number may stop at end: the text ends, or the next byte is not
// part of a word and not a decimal point.
func endsReference(text string, end int) bool {
	if end == len(text) {
		return true
	}
	c := text[end]
	if isWordByte(c) || c == '#' || c == '/' || c == '@' {
		return false
	}
	if (c == '.' || c == '-' || c == ':') && end+1 < len(text) && isWordByte(text[end+1]) {
		return false
	}
	return true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordByte(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

// isRepoByte is a byte GitHub allows in a repository name.
func isRepoByte(c byte) bool { return isWordByte(c) || c == '-' || c == '.' }

// isOwnerByte is a byte GitHub allows in a user or organisation name.
func isOwnerByte(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-'
}

func validOwner(owner string) bool {
	return owner != "" && len(owner) <= 39 && owner[0] != '-' && owner[len(owner)-1] != '-'
}

// validRepo turns away names no repository has, and the dotted tails of sentences and file
// names: "end.#3" or "config.go#4" are prose and paths, not repositories.
func validRepo(repo string) bool {
	if repo == "." || repo == ".." || len(repo) > 100 {
		return false
	}
	first, last := repo[0], repo[len(repo)-1]
	if first == '.' || first == '-' || last == '.' {
		return false
	}
	// A letter must appear: "12#3" is arithmetic or a list, not a repository.
	for i := 0; i < len(repo); i++ {
		if (repo[i] >= 'a' && repo[i] <= 'z') || (repo[i] >= 'A' && repo[i] <= 'Z') {
			return true
		}
	}
	return false
}

// scanTickets finds ticket keys of a team the board already knows the address of. A key of any
// other team stays plain: "UTF-8" and "SHA-256" have the shape of a ticket and are not one.
func scanTickets(text string, teams map[string]string) []Span {
	var spans []Span
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c < 'A' || c > 'Z' || (i > 0 && (isWordByte(text[i-1]) || text[i-1] == '-' || text[i-1] == '/' || text[i-1] == '#')) {
			continue
		}
		j := i + 1
		for j < len(text) && j-i <= 10 && ((text[j] >= 'A' && text[j] <= 'Z') || isDigit(text[j])) {
			j++
		}
		if j >= len(text) || text[j] != '-' || j-i > 10 {
			i = j
			continue
		}
		base, ok := teams[text[i:j]]
		if !ok {
			i = j
			continue
		}
		k := j + 1
		for k < len(text) && isDigit(text[k]) {
			k++
		}
		if k == j+1 || text[j+1] == '0' || (k < len(text) && (isWordByte(text[k]) || text[k] == '-')) {
			i = k - 1
			continue
		}
		spans = append(spans, Span{Start: i, End: k, URL: base + text[i:k]})
		i = k - 1
	}
	return spans
}

// TicketBase splits a ticket's address into its team key and the address its team's tickets
// live under: ".../issue/ABC-12/some-title" gives "ABC" and ".../issue/". It reports false for an
// address that does not carry the identifier as a path segment.
func TicketBase(identifier, url string) (team, base string, ok bool) {
	team, _, found := strings.Cut(identifier, "-")
	if !found || team == "" {
		return "", "", false
	}
	at := strings.Index(url, "/"+identifier)
	if at < 0 || !strings.HasPrefix(url, "https://") {
		return "", "", false
	}
	tail := url[at+1+len(identifier):]
	if tail != "" && tail[0] != '/' && tail[0] != '?' && tail[0] != '#' {
		return "", "", false
	}
	return strings.ToUpper(team), url[:at+1], true
}
