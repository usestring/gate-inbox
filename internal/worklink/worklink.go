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
	// Tickets maps a ticket team key, uppercased, to the address a ticket of that team lives
	// under, ending in the slash its identifier follows.
	Tickets map[string]string
}

// Span is one reference found in a text: the byte range it covers and the address it links to.
type Span struct {
	Start, End int
	URL        string
}

// issueURL is where a GitHub reference lives. GitHub's /issues/N redirects to /pull/N when N is
// a pull request, and the other way round, so one address serves a number of either kind.
func issueURL(repo string, number string) string {
	return "https://github.com/" + repo + "/issues/" + number
}

// Find returns every reference in text that ctx and text together place, in order.
//
// A full "owner/repo#12" is linked as written. Every one also teaches the rest of the text who
// owns repo, so "repo#13" further on links to the same owner -- unless the text names two owners
// for it, or the session's own names disagree, in which case the short form stays plain.
func Find(text string, ctx Context) []Span { return FindAcross(text, ctx, nil) }

// Seam is a line break in text that may have fallen inside a word: End is where the upper line's
// text stops and Start where the lower line's resumes. A terminal program that wraps its own
// output breaks a word longer than its width at that width, so the text on either side of such a
// break can be the two halves of one reference rather than two of their own.
type Seam struct{ End, Start int }

// FindAcross is Find for text whose lines a program wrapped. A reference that ends at a seam's
// End or starts at its Start may be cut short -- "#51" of "#5198", or "g/widgets#43" of
// "example-org/widgets#43" -- so it is neither linked nor taken as evidence of who owns a name.
func FindAcross(text string, ctx Context, seams []Seam) []Span {
	cut := func(start, end int) bool {
		for _, s := range seams {
			if end == s.End || start == s.Start {
				return true
			}
		}
		return false
	}
	var refs []ref
	if strings.IndexByte(text, '#') >= 0 {
		refs = scanRefs(text)
		if len(seams) > 0 {
			refs = slices.DeleteFunc(refs, func(r ref) bool { return cut(r.start, r.end) })
		}
	}
	var tickets []Span
	if len(ctx.Tickets) > 0 {
		tickets = scanTickets(text, ctx.Tickets)
		if len(seams) > 0 {
			tickets = slices.DeleteFunc(tickets, func(s Span) bool { return cut(s.Start, s.End) })
		}
	}
	if len(refs) == 0 {
		return tickets
	}

	stated := map[string]string{}
	for _, r := range refs {
		if r.owner == "" {
			continue
		}
		name := strings.ToLower(r.repo)
		full := r.owner + "/" + r.repo
		if prior, ok := stated[name]; ok && !strings.EqualFold(prior, full) {
			stated[name] = ""
			continue
		}
		if _, ok := stated[name]; !ok {
			stated[name] = full
		}
	}

	spans := make([]Span, 0, len(refs)+len(tickets))
	for _, r := range refs {
		repo := ""
		switch {
		case r.owner != "":
			repo = r.owner + "/" + r.repo
		case r.repo != "":
			repo = resolveName(strings.ToLower(r.repo), stated, ctx.Names)
		default:
			repo = ctx.Repo
		}
		if repo == "" {
			continue
		}
		spans = append(spans, Span{Start: r.start, End: r.end, URL: issueURL(repo, r.number)})
	}
	return mergeSpans(spans, tickets)
}

// resolveName is the one repository a short name means, or empty when the text and the session
// disagree or neither knows it.
func resolveName(name string, stated, names map[string]string) string {
	fromText, inText := stated[name]
	fromSession, inSession := names[name]
	switch {
	case inText && fromText == "":
		return ""
	case inText && inSession && !strings.EqualFold(fromText, fromSession):
		return ""
	case inText:
		return fromText
	case inSession:
		return fromSession
	}
	return ""
}

func mergeSpans(a, b []Span) []Span {
	if len(b) == 0 {
		return a
	}
	out := make([]Span, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		if j == len(b) || (i < len(a) && a[i].Start < b[j].Start) {
			out = append(out, a[i])
			i++
			continue
		}
		out = append(out, b[j])
		j++
	}
	return out
}

// ref is one "#N" with whatever named it: an owner and repository, a repository, or nothing.
type ref struct {
	start, end  int
	owner, repo string
	number      string
}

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
