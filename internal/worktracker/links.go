package worktracker

import (
	"hash/maphash"
	"maps"
	"path"
	"reflect"
	"strings"

	"github.com/usestring/gate-inbox/internal/worklink"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// LinkContext is what the board knows about where a session's references live, for drawing
// them as links: its own repository, the short names its checkout can see, the repositories of
// pull requests it has mentioned, and the address of every ticket team the board has resolved a
// ticket of. Nil until the session has been discovered once.
//
// Discover builds it off the render path, so reading it costs a map lookup. The pointer stays
// the same while what it holds does, which lets a caller memoise on it.
func (t *Tracker) LinkContext(sessionID string) *worklink.Context {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.links[sessionID]
}

// linkContext gathers the repository names a session's text can mean.
//
// names is Git.Names: the checkout's own repository, its superproject and each submodule path.
// To it are added the bare repository name of each of those and of every pull request the
// session named in full, so "widgets#3" means the one repository called widgets the session has
// anything to do with. A name two of them claim for different owners is dropped, because a
// short form that could mean either must stay plain.
func linkContext(repo string, names map[string]string, refs []workspec.Ref) worklink.Context {
	merged := map[string]string{}
	ambiguous := map[string]bool{}
	add := func(name, full string) {
		name = strings.ToLower(name)
		if name == "" || full == "" || ambiguous[name] {
			return
		}
		if prior, ok := merged[name]; ok && !strings.EqualFold(prior, full) {
			delete(merged, name)
			ambiguous[name] = true
			return
		}
		merged[name] = full
	}
	for name, full := range names {
		add(name, full)
		add(path.Base(full), full)
	}
	for _, ref := range refs {
		if ref.Kind != workspec.KindPR || ref.Inferred || ref.Repo == "" {
			continue
		}
		add(path.Base(ref.Repo), ref.Repo)
	}
	if repo != "" {
		add(path.Base(repo), repo)
	}
	ctx := worklink.Context{Repo: repo}
	if len(merged) > 0 {
		ctx.Names = merged
	}
	return ctx
}

// storeLinksLocked records a session's link context with the ticket teams the tracker has
// resolved, keeping the stored pointer when nothing changed. Called with t.mu held.
func (t *Tracker) storeLinksLocked(sessionID string, ctx worklink.Context) {
	for _, ticket := range t.tickets {
		team, base, ok := worklink.TicketBase(ticket.Identifier, ticket.URL)
		if !ok {
			continue
		}
		if ctx.Tickets == nil {
			ctx.Tickets = map[string]string{}
		}
		if prior, seen := ctx.Tickets[team]; seen && prior != base {
			// Two addresses for one team: neither is the team's for certain.
			ctx.Tickets[team] = ""
			continue
		}
		ctx.Tickets[team] = base
	}
	maps.DeleteFunc(ctx.Tickets, func(_, base string) bool { return base == "" })
	if len(ctx.Tickets) == 0 {
		ctx.Tickets = nil
	}
	ctx.Known = t.known
	if prior := t.links[sessionID]; prior != nil && sameLinks(*prior, ctx) {
		return
	}
	if t.links == nil {
		t.links = map[string]*worklink.Context{}
	}
	t.links[sessionID] = &ctx
}

// sameLinks compares Known by identity: the tracker replaces its catalog snapshot whole and
// never edits one in place, so the same map is the same catalog, and comparing four hundred
// names on every discovery would buy nothing.
func sameLinks(a, b worklink.Context) bool {
	return a.Repo == b.Repo && maps.Equal(a.Names, b.Names) && maps.Equal(a.Tickets, b.Tickets) &&
		sameKnown(a.Known, b.Known)
}

func sameKnown(a, b map[string][]string) bool {
	return reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
}

// publishKnown replaces the catalog snapshot every link context carries, giving each context a
// new pointer so a caller memoising on it redraws.
func (t *Tracker) publishKnown(known map[string][]string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if sameKnown(t.known, known) {
		return
	}
	t.known = known
	for id, prior := range t.links {
		ctx := *prior
		ctx.Known = known
		t.links[id] = &ctx
	}
}

// unknownScan is what a session's text was last resolved against.
type unknownScan struct {
	text uint64
	size int
	ctx  *worklink.Context
}

// unknownNames is the short names in a session's text that resolve as Unknown against its link
// context: names neither the checkout, the screen nor the catalog holds. They go to the
// catalog's early-refresh rule, which bounds what they can cost. The same pass counts every
// reference for LinkStats. Resolved again only when the text or the context changes, so a
// session that is merely repainted costs a hash.
func (t *Tracker) unknownNames(id, text string, ctx *worklink.Context) []string {
	if ctx == nil {
		return nil
	}
	sum := maphash.String(scanSeed, text)
	t.mu.RLock()
	hasCatalog := t.catalog != nil
	kept, ok := t.unknowns[id]
	t.mu.RUnlock()
	if ok && kept.text == sum && kept.size == len(text) && kept.ctx == ctx {
		return nil
	}
	refs := worklink.Resolve(text, *ctx, nil)

	t.mu.Lock()
	if t.unknowns == nil {
		t.unknowns = map[string]unknownScan{}
	}
	t.unknowns[id] = unknownScan{text: sum, size: len(text), ctx: ctx}
	t.countRefsLocked(id, text, refs)
	t.mu.Unlock()

	if !hasCatalog {
		return nil
	}
	var names []string
	for _, ref := range refs {
		if ref.Outcome != worklink.Unknown || ref.Repo == "" || strings.Contains(ref.Repo, "/") {
			continue
		}
		names = append(names, ref.Repo)
	}
	return names
}
