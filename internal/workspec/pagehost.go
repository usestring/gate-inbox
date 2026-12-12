package workspec

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

// PageHost is a place pages are published to that the operator named in their config: a
// self-hosted artifact server, say, published to from a shell. The board reads such a page out of
// a session's transcript the way it reads a Claude artifact: a shell call whose command matches
// Publish, paired with its own result, and every address in that result URL matches. A page
// merely linked, or printed by any other command, is not the session's.
type PageHost struct {
	Name string
	// Publish matches the command of a shell call that publishes a page.
	Publish *regexp.Regexp
	// URL matches a page's address in the publishing call's result. A group named id, when it
	// has one, is the page's identity, so the addresses of a page's successive versions are
	// the one page; without it the address is.
	URL *regexp.Regexp
	// Title, when set, matches the page's title in the same result, in its first group.
	Title *regexp.Regexp
	// ID, when set, matches the page's identity in the same result, in its first group, and
	// takes the place of URL's id group. It is for a host whose page address carries nothing
	// stable, such as a per-version content link, while the result names the page elsewhere.
	// A result it does not match falls back to URL's id group, then to the address.
	ID *regexp.Regexp

	// PublishMark and URLMark are literal text every match of Publish and URL contains, found
	// in the raw transcript line before anything is decoded, so a transcript with no publish
	// costs the indexer a byte search per host.
	PublishMark []byte
	URLMark     []byte

	idGroup int
}

// minMarkBytes is the shortest literal a pattern must carry to serve as its pre-check.
const minMarkBytes = 3

// NewPageHost compiles a configured page host. The error names the field at fault.
func NewPageHost(name, publish, address, title, id string) (PageHost, error) {
	host := PageHost{Name: name}
	if strings.TrimSpace(name) == "" {
		return host, errors.New("name: give the host a name")
	}
	var err error
	if host.Publish, host.PublishMark, err = compileMarked(publish); err != nil {
		return host, fmt.Errorf("publish: %w", err)
	}
	if host.URL, host.URLMark, err = compileMarked(address); err != nil {
		return host, fmt.Errorf("url: %w", err)
	}
	host.idGroup = host.URL.SubexpIndex("id")
	if title != "" {
		if host.Title, err = regexp.Compile(title); err != nil {
			return host, fmt.Errorf("title: %w", err)
		}
		if host.Title.NumSubexp() < 1 {
			return host, errors.New("title: capture the title in a group, e.g. \"title\":\\s*\"([^\"]+)\"")
		}
	}
	if id != "" {
		if host.ID, err = regexp.Compile(id); err != nil {
			return host, fmt.Errorf("id: %w", err)
		}
		if host.ID.NumSubexp() < 1 {
			return host, errors.New("id: capture the identity in a group, e.g. artifact=([A-Za-z0-9_]+)")
		}
	}
	return host, nil
}

// compileMarked compiles a pattern and finds the literal text every match of it contains.
func compileMarked(expr string) (*regexp.Regexp, []byte, error) {
	if expr == "" {
		return nil, nil, errors.New("set a regular expression")
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return nil, nil, err
	}
	needle := rawSafe(requiredLiteral(parsed.Simplify()))
	if len(needle) < minMarkBytes {
		return nil, nil, fmt.Errorf("%q needs at least %d characters of plain, case-sensitive text that every match contains, such as a host or command name", expr, minMarkBytes)
	}
	return re, []byte(needle), nil
}

// requiredLiteral is the longest literal text every match of re contains, or "" when it finds
// none. It looks only where that is certain: a literal, a group, a concatenation, and a repeat
// that runs at least once.
func requiredLiteral(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			return ""
		}
		return string(re.Rune)
	case syntax.OpCapture, syntax.OpPlus:
		return requiredLiteral(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return requiredLiteral(re.Sub[0])
		}
	case syntax.OpConcat:
		best := ""
		for _, sub := range re.Sub {
			if lit := requiredLiteral(sub); len(lit) > len(best) {
				best = lit
			}
		}
		return best
	}
	return ""
}

// rawSafe is the longest run of s a transcript writes as is. A quote, a backslash, a control
// character, HTML's specials or anything beyond ASCII can come out escaped in the JSON line, so a
// needle holding one could miss the very line it is there to find.
func rawSafe(s string) string {
	best, start := "", 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] >= 0x20 && s[i] < utf8.RuneSelf && !strings.ContainsRune(`"\<>&`, rune(s[i])) {
			continue
		}
		if i-start > len(best) {
			best = s[start:i]
		}
		start = i + 1
	}
	return best
}

// HostPage is one page a configured host's publish result printed.
type HostPage struct {
	// Key is the page's identity: the host's name and its id, or its address.
	Key   string
	URL   string
	Title string
}

// Pages is every page a publish call's result printed, in order, each key once and carrying the
// last address printed for it. Each takes the title the result gave, else one from its address.
func (h PageHost) Pages(result string) []HostPage {
	title := ""
	if h.Title != nil {
		if m := h.Title.FindStringSubmatch(result); m != nil {
			title = strings.TrimSpace(m[1])
		}
	}
	resultID := ""
	if h.ID != nil {
		if m := h.ID.FindStringSubmatch(result); m != nil {
			resultID = m[1]
		}
	}
	var pages []HostPage
	at := map[string]int{}
	for _, m := range h.URL.FindAllStringSubmatch(result, -1) {
		page := HostPage{Key: m[0], URL: m[0], Title: title}
		id := resultID
		if id == "" && h.idGroup > 0 {
			id = m[h.idGroup]
		}
		if id != "" {
			page.Key = "host:" + h.Name + ":" + id
		}
		if page.Title == "" {
			page.Title = addressTitle(m[0], id)
		}
		if i, seen := at[page.Key]; seen {
			pages[i] = page
			continue
		}
		at[page.Key] = len(pages)
		pages = append(pages, page)
	}
	return pages
}

// addressTitle names a page that came back without a title: by its id, else by the last part of
// its path, else by its host.
func addressTitle(address, id string) string {
	if id != "" {
		return id
	}
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	if base := path.Base(strings.TrimRight(u.Path, "/")); base != "." && base != "/" && base != "" {
		return base
	}
	return u.Host
}

// HostRef is a page a configured host published, as the work reference the board draws.
func HostRef(key, url, title string) Ref {
	return Ref{Kind: KindArtifact, Identifier: key, URL: url, Title: title, Provenance: FromCreation}
}
