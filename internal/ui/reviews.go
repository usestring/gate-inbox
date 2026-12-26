package ui

// The review queue holds GitHub review asks and ready pull requests opened
// by sessions. Authored work keeps its source link so review questions can
// return to the conversation that produced it.
//
// An ask is not a session: it has no pane, no status and no group, and the
// actions concern the PR and its linked conversations. It gets a list of
// its own rather than a row among the sessions, and a key that
// acts on a session is refused on the tab rather than taught what a pull
// request is.

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/usestring/gate-inbox/extension/textfmt"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/workspec"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

// reviewsMsg reports the result of a review fetch to the board, with the
// queue as it stands once the fetch is stored.
type reviewsMsg struct {
	auto    bool // a FetchEvery fetch, not the key
	err     error
	added   int
	found   int
	health  forge.Health
	ackErr  error
	reviews reviewsLoad
}

// ingestReviews asks GitHub for the reviews asked of the operator, stores the
// new asks and acknowledges them. Everything it reads from the model is read
// here, on the loop; the command itself touches only what it was handed.
func (m *Model) ingestReviews() tea.Cmd {
	cfg := m.cfg.Integrations.Reviews
	if !m.reviewQueue {
		m.errBar.text = "the review queue is experimental: turn it on in Settings → Experimental features"
		return nil
	}
	if !cfg.On() {
		m.errBar.text = "the review queue is switched off: [integrations.reviews] enabled = false"
		return nil
	}
	if m.reviewsFetching {
		return nil
	}
	m.reportDone("fetching reviews from GitHub…")
	return m.fetchReviews(false)
}

// reviewsPollInterval is how often the board checks whether a FetchEvery fetch is due.
const reviewsPollInterval = time.Minute

type reviewsPollMsg struct{}

func reviewsPollTick() tea.Cmd {
	return tea.Tick(reviewsPollInterval, func(time.Time) tea.Msg { return reviewsPollMsg{} })
}

// pollReviews fetches once FetchEvery has passed since the last fetch, by key or by poll. Checking
// each minute rather than ticking at FetchEvery picks up a changed setting without a restart.
func (m *Model) pollReviews() tea.Cmd {
	cfg := m.cfg.Integrations.Reviews
	every := cfg.FetchEvery.Duration
	if every <= 0 || !m.reviewQueue || !cfg.On() || m.reviewsFetching || time.Since(m.reviewsFetchedAt) < every {
		return nil
	}
	return m.fetchReviews(true)
}

// fetchReviews runs one fetch. auto marks a FetchEvery fetch, which reports only what needs the
// operator: new reviews, briefings started, or a failure.
func (m *Model) fetchReviews(auto bool) tea.Cmd {
	cfg := m.cfg.Integrations.Reviews
	m.reviewsFetching = true
	// Stamped at the start, so a failing fetch is retried a FetchEvery later, not every minute.
	m.reviewsFetchedAt = time.Now()
	st, clock := m.store, m.reviewsClockOf()
	search := forge.ReviewSearch{
		Label:      cfg.LabelOrDefault(),
		Command:    cfg.CommandOrDefault(),
		Orgs:       cfg.Orgs,
		Commenters: cfg.Commenters,
	}
	for _, trigger := range cfg.TriggerList() {
		search.Triggers = append(search.Triggers, forge.Trigger(trigger))
	}
	ack := cfg.Acks()
	return func() tea.Msg {
		gh := forge.NewGitHub()
		found, health := gh.ReviewRequests(search)
		msg := reviewsMsg{auto: auto, found: len(found), health: health}
		if !health.OK {
			return msg
		}
		rows := make([]store.ReviewRequest, 0, len(found))
		var mine []store.ReviewRequest
		subjects := map[string]string{}
		for _, r := range found {
			rows = append(rows, storedReview(r))
			subjects[r.Key()] = r.AckSubject
			if r.Trigger == forge.TriggerMine {
				mine = append(mine, storedReview(r))
			}
		}
		now := time.Now()
		added, err := st.UpsertReviewRequests(rows, now)
		if err != nil {
			msg.err = err
			return msg
		}
		if slices.Contains(search.Triggers, forge.TriggerMine) && len(mine) < forge.MineLimit {
			// The list is complete, so whatever is missing from it merged or closed.
			if err := st.RetireMineReviews(mine, now); err != nil {
				msg.err = err
				return msg
			}
		}
		msg.added = len(added)
		msg.reviews = readReviews(st, clock, true)
		if ack && len(added) > 0 {
			acks := make([]string, 0, len(added))
			for _, r := range added {
				acks = append(acks, subjects[reviewKey(r)])
			}
			msg.ackErr = gh.Acknowledge(acks)
		}
		return msg
	}
}

func storedReview(r forge.ReviewRequest) store.ReviewRequest {
	return store.ReviewRequest{
		Repo: r.Repo, Number: r.Number, Trigger: string(r.Trigger), TriggerID: r.TriggerID,
		Title: r.Title, Author: r.Author, URL: r.URL, HeadSHA: r.HeadSHA, Draft: r.Draft,
		Additions: r.Additions, Deletions: r.Deletions, ChangedFiles: r.ChangedFiles,
		Checks: string(r.Checks), BaseRef: r.BaseRef, Conflicting: r.Conflicting,
		TriggeredAt: r.TriggeredAt, OriginHints: r.OriginHints,
	}
}

// reviewKey is forge.ReviewRequest.Key for a stored ask.
func reviewKey(r store.ReviewRequest) string {
	return fmt.Sprintf("%s#%d/%s/%s", r.Repo, r.Number, r.Trigger, r.TriggerID)
}

// finishReviews takes in what a fetch found.
func (m *Model) finishReviews(msg reviewsMsg) (tea.Model, tea.Cmd) {
	m.reviewsFetching = false
	var reread, reload tea.Cmd
	if msg.health.OK && msg.err == nil {
		reread, msg.err = m.takeReviews(msg.reviews)
	}
	if msg.health.OK && msg.err == nil {
		reload = m.keepReviewsAhead()
	}
	switch {
	case !msg.health.OK:
		reason := msg.health.Reason
		if reason == "" {
			reason = "GitHub did not answer"
		}
		m.errBar.text = "reviews not fetched: " + reason
	case msg.err != nil:
		m.errBar.text = "review queue: " + msg.err.Error()
	case msg.ackErr != nil:
		m.errBar.text = fmt.Sprintf("%s queued, but the eyes reaction did not land: %v", countOf(msg.added, "new review"), msg.ackErr)
	case msg.auto && msg.added == 0:
		// A background fetch that found nothing new stays quiet.
	default:
		m.reportDone(fmt.Sprintf("%s · %d already queued", countOf(msg.added, "new review"), msg.found-msg.added))
	}
	m.rebuildRows()
	// An explicit fetch can start a fresh pass after leaving triage to browse.
	if msg.health.OK && msg.err == nil && msg.added > 0 && m.triage && !m.triageStartupEnter && m.clearedYields() && !m.reviewPageOpen() {
		switch {
		case m.reviewTriageReady():
			m.triageResume = true
		case m.batch.checking:
			// The new asks enter the batch only once GitHub has answered for
			// them, so the pass starts then.
			m.reviewsResumeOnLook = true
		}
	}
	return m, tea.Batch(reread, reload, m.triagePickupCmd())
}

// topUpReviews keeps the review batch ready after the queue moves: the operator
// opened, dismissed or finished a pull request.
func (m *Model) topUpReviews() tea.Cmd {
	return m.keepReviewsAhead()
}

// reviewSession returns the live session and the head it was started on.
// Another ask on the same pull request may be the one holding the link.
func (m *Model) reviewSession(r store.ReviewRequest) (*store.Session, string) {
	for _, ask := range m.reviews {
		if ask.Repo != r.Repo || ask.Number != r.Number || ask.SessionID == "" {
			continue
		}
		for i := range m.sessions {
			if m.sessions[i].ID == ask.SessionID && !m.sessions[i].Archived && m.sessions[i].Status != status.Dead {
				return &m.sessions[i], ask.SessionHead
			}
		}
	}
	return nil, ""
}

// reviewHead returns the latest head in the queue, even for a PR page that
// was opened before the queue was refreshed.
func (m *Model) reviewHead(r store.ReviewRequest) string {
	for _, ask := range m.reviews {
		if ask.Repo == r.Repo && ask.Number == r.Number && ask.HeadSHA != "" {
			return ask.HeadSHA
		}
	}
	return r.HeadSHA
}

func briefingStale(sessionHead, head string) bool {
	return sessionHead != "" && head != "" && sessionHead != head
}

const staleBriefingLabel = "briefing stale"

// reviewSessionLabel reports whether a briefing still describes this head
// before reporting the session's progress.
func (m *Model) reviewSessionLabel(r store.ReviewRequest) (string, Tone) {
	sess, head := m.reviewSession(r)
	if sess != nil && briefingStale(head, m.reviewHead(r)) {
		return staleBriefingLabel, ToneWarn
	}
	if r.State == store.ReviewStarted {
		return "review started", ToneWarn
	}
	if sess == nil {
		return "", ToneMuted
	}
	if m.briefingPending(*sess) {
		return "preparing briefing", ToneMuted
	}
	// The page reads the same brief, so the row never calls ready what the
	// page calls failed.
	if b := m.reviewBrief(r); b != nil && !b.OutdatedFor(m.reviewHead(r)) {
		return "briefing ready", ToneGood
	}
	if sess.Status == status.Waiting {
		return "briefing waiting", ToneWarn
	}
	return "briefing failed", ToneBad
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// onReviewsTab reports which queue owns the detail pane and keyboard.
func (m *Model) onReviewsTab() bool { return m.reviewQueue && m.reviewsTab }

// reviewsPR is the pull request's page opened from the Reviews tab, made the
// first time it is asked for and kept while the board runs, so a pull request
// fetched once is not fetched again on the next visit.
func (m *Model) reviewsPR() *reviewsView {
	if m.reviewsPage == nil {
		m.reviewsPage = &reviewsView{m: m}
	}
	return m.reviewsPage
}

// reviewsView is the one pull request opened from the Reviews tab, and every
// pull request fetched while the board runs. See reviewpage.go.
type reviewsView struct {
	m     *Model
	page  *prPage
	cache prCache
}

// reviewPageOpen is whether the content column shows a pull request's page
// rather than the selected ask.
func (m *Model) reviewPageOpen() bool {
	return m.onReviewsTab() && m.reviewChatID == "" && m.reviewPage() != nil
}

func (m *Model) reviewChatIDs() map[string]bool {
	if !m.reviewQueue || m.showArchived {
		return nil
	}
	ids := make(map[string]bool)
	for _, r := range m.reviews {
		if r.SessionID != "" {
			ids[r.SessionID] = true
		}
	}
	return ids
}

// selectedReview is the ask under the tab's cursor. The cursor only rests on
// a listed ask, so one that leaves the list moves it to the next one down.
func (m *Model) selectedReview() (store.ReviewRequest, bool) {
	if len(m.reviews) == 0 {
		return store.ReviewRequest{}, false
	}
	m.reviewsCursor = min(max(m.reviewsCursor, 0), len(m.reviews)-1)
	i := m.listedReviewFrom(m.reviewsCursor, 1)
	if i < 0 {
		i = m.listedReviewFrom(m.reviewsCursor, -1)
	}
	if i < 0 {
		return store.ReviewRequest{}, false
	}
	m.reviewsCursor = i
	return m.reviews[i], true
}

// reviewListed is whether the Reviews list shows r: a pull request in the
// active batch, or one the operator raised that the last live look kept out
// of it, listed with why so the tier does not look ignored. The rest of the
// queue is the backlog, which the list counts but does not show.
func (m *Model) reviewListed(r store.ReviewRequest) bool {
	return m.inReviewBatch(r) || m.reviewHeldRaised(r)
}

// reviewHeldRaised is whether r is a raised pull request kept out of the
// batch. Its tier is read only once it is known to be held, since that read
// walks the sessions and the list asks on every frame.
func (m *Model) reviewHeldRaised(r store.ReviewRequest) bool {
	return r.Open() && !m.inReviewBatch(r) && m.reviewHeldReason(r) != "" && m.reviewPriority(r).Level() > 0
}

// listedReviewFrom is the first listed ask from index i on, walking by step,
// or -1.
func (m *Model) listedReviewFrom(i, step int) int {
	for ; i >= 0 && i < len(m.reviews); i += step {
		if m.reviewListed(m.reviews[i]) {
			return i
		}
	}
	return -1
}

// reviewsCountLabel is the Reviews heading's count: the pull requests in the
// batch, then the backlog behind it.
func (m *Model) reviewsCountLabel(long bool) string {
	batch, backlog := m.reviewBatchCounts()
	switch {
	case batch == 0 && backlog == 0:
		return ""
	case long:
		return strconv.Itoa(batch) + " in batch · " + strconv.Itoa(backlog) + " in backlog"
	case backlog == 0:
		return strconv.Itoa(batch)
	}
	return strconv.Itoa(batch) + " · " + strconv.Itoa(backlog) + " backlog"
}

// reviewBacklogOffer is the line that offers the next batch once the one on
// hand is done, or "" when nothing waits behind it. The board never pulls one
// in by itself there: the operator says when.
func (m *Model) reviewBacklogOffer() string {
	if m.batch.checking {
		return mutedStyle.Render("checking the next review batch with GitHub…")
	}
	_, backlog := m.reviewBatchCounts()
	if backlog == 0 {
		return ""
	}
	return mutedStyle.Render(countOf(backlog, "pull request")+" in the review backlog · ") +
		m.keyHint(keymap.ContextList, keymap.RefillReviewBatch, "pulls in the next batch")
}

// clearedReviewOffer is inbox zero's review line: the backlog offer, or with
// no backlog the key that asks GitHub for new reviews, so the pane never
// leaves the operator without a way to look for more.
func (m *Model) clearedReviewOffer() string {
	if offer := m.reviewBacklogOffer(); offer != "" {
		return offer
	}
	if !m.cfg.Integrations.Reviews.On() {
		return ""
	}
	if m.reviewsFetching {
		return mutedStyle.Render("checking GitHub for new reviews…")
	}
	return mutedStyle.Render("no reviews waiting · ") +
		m.keyHint(keymap.ContextList, keymap.IngestReviews, "checks GitHub for new ones")
}

// reviewsTabBar heads the rail while the experiment is on, naming the list
// under it and the count waiting on the other one.
func (m *Model) reviewsTabBar(width int) string {
	tab := func(label string, on bool) string {
		if on {
			return selectedLabelStyle.Render(label)
		}
		return mutedStyle.Render(label)
	}
	labels := []string{"Reviews"}
	if count := m.reviewsCountLabel(false); count != "" {
		labels[0] += " (" + count + ")"
	}
	if m.reviewCeiling != "" {
		// The filter hides reviews, so naming it outranks the count and the
		// triage hint when the rail is narrow.
		labels = []string{labels[0] + " · max " + m.reviewCeiling, "Reviews · max " + m.reviewCeiling}
	}
	hint := ""
	if key := m.tightCap(keymap.ContextList, keymap.CombinedViews); key != "" {
		hint = keyCapQuiet(key, m.combinedViewsLabel())
	}
	available := width - railGutter
	render := func(reviews string) string {
		return spaces(railInset) + tab("Sessions", !m.reviewsTab) + subtleText(" │ ") + tab(reviews, m.reviewsTab)
	}
	bar := render(labels[0])
	if m.reviewCeiling != "" {
		for _, label := range labels {
			if bar = render(label); textfmt.Width(bar)+2 <= available {
				break
			}
		}
	}
	if textfmt.Width(bar)+textfmt.Width(hint)+2 > available {
		hint = ""
	}
	if key := m.tightCap(keymap.ContextList, keymap.ReviewsTab); key != "" {
		swap := keyCapQuiet(key, "switch")
		if textfmt.Width(bar)+textfmt.Width(swap)+textfmt.Width(hint)+4 <= available {
			hint = strings.TrimSpace(swap + "  " + hint)
		}
	}
	return paint(rowColumns(bar, hint, available), width, panelHex())
}

func (m *Model) workspaceRailLines(width, height int) []contentLine {
	rows := []contentLine{{text: m.reviewsTabBar(width)}}
	if !m.showsBoth() || height < 5 {
		if m.onReviewsTab() {
			return append(rows, m.reviewTabLines(width, height-len(rows))...)
		}
		return m.sessionRailLines(rows, width, height)
	}
	// Each queue heads its rows with a heading that folds it (see
	// railfold.go), and a folded queue gives the other its rows. Each
	// heading stays where the eye last found it: Sessions under the tab bar,
	// Reviews at the rail's foot once Sessions takes the height. Both folded
	// is railLines' to draw, since the rail then docks its panels again.
	rows = append(rows, m.queueHead(railFoldSessions, width))
	reviews := m.queueHead(railFoldReviews, width)
	if m.railFolds[railFoldSessions] {
		rows = append(rows, reviews)
		return append(rows, m.reviewTabLines(width, height-len(rows))...)
	}
	// Open, each queue keeps its own scroll budget so moving in one cannot
	// push the other out of view.
	reviewsStart := (height-3)/2 + 2
	if m.railFolds[railFoldReviews] {
		reviewsStart = height - 1
	}
	rows = m.sessionRailLines(rows, width, reviewsStart)
	if len(rows) > reviewsStart {
		rows = rows[:reviewsStart]
	}
	for len(rows) < reviewsStart {
		rows = append(rows, contentLine{})
	}
	rows = append(rows, reviews)
	if m.railFolds[railFoldReviews] {
		return rows
	}
	return append(rows, m.reviewTabLines(width, height-len(rows))...)
}

// queueHead is one queue's heading in the combined view: the disclosure
// triangle, the queue's name, bright while it is the one the cursor works in,
// its highest tier, its count, and the key that folds it at the right edge.
// A click on it folds the queue too.
func (m *Model) queueHead(section string, width int) contentLine {
	name, active, tier, counts := "Sessions", !m.onReviewsTab(), m.sessionsTopTier(), []string{m.sessionsCountLabel()}
	if section == railFoldReviews {
		name, active, tier = "Reviews", m.onReviewsTab(), m.reviewsTopTier()
		counts = []string{m.reviewsCountLabel(true), m.reviewsCountLabel(false)}
	}
	glyph := "▾ "
	if m.railFolds[section] {
		glyph = "▸ "
	}
	label := mutedStyle.Render(name)
	if active {
		label = selectedLabelStyle.Render(name)
	}
	lead := spaces(railInset) + subtleStyle.Render(glyph) + label
	if badge := priorityBadge(tier); badge != "" {
		lead += " " + badge
	}
	context := keymap.ContextList
	if m.mode == modeFocus {
		context = keymap.ContextFocus
	}
	key := ""
	if k := m.cap(context, railFoldAction(section)); k != "" {
		key = subtleStyle.Render(k)
	}
	// The count shortens to keep the key at the edge, as on the docked
	// panels' headings; a rail too narrow for both keeps the count, since a
	// folded queue says what it hides through it.
	avail := max(width-2, 1)
	short := ""
	for _, count := range counts {
		if count == "" {
			continue
		}
		short = mutedStyle.Render("  " + count)
		if textfmt.Width(lead+short)+2+textfmt.Width(key) <= avail {
			return contentLine{text: rowColumns(lead+short, key, avail), fold: section, bg: blockHex()}
		}
	}
	if short != "" {
		key = ""
	}
	return contentLine{text: rowColumns(lead+short, key, avail), fold: section, bg: blockHex()}
}

// sessionsCountLabel is the Sessions heading's count: the sessions the list
// shows, then how many of them wait on a person. It reads listedSessions so a
// folded heading never counts review chats or filtered rows the open list
// leaves out.
func (m *Model) sessionsCountLabel() string {
	listed := m.listedSessions()
	waiting := 0
	for _, sess := range listed {
		if m.needsPerson(sess) {
			waiting++
		}
	}
	switch {
	case len(listed) == 0:
		return ""
	case waiting == 0:
		return strconv.Itoa(len(listed))
	}
	return strconv.Itoa(len(listed)) + " · " + strconv.Itoa(waiting) + " need you"
}

// sessionsTopTier and reviewsTopTier are the highest tier in each queue, so a
// folded heading still says whether it hides something the operator raised.
// Unset draws no badge.
func (m *Model) sessionsTopTier() priority.Tier {
	var tiers []priority.Tier
	for _, sess := range m.listedSessions() {
		tiers = append(tiers, m.tierOf(sess))
	}
	return topTier(tiers)
}

func (m *Model) reviewsTopTier() priority.Tier {
	var tiers []priority.Tier
	for _, r := range m.reviews {
		if m.reviewListed(r) {
			tiers = append(tiers, m.reviewPriority(r))
		}
	}
	return topTier(tiers)
}

func topTier(tiers []priority.Tier) priority.Tier {
	if len(tiers) == 0 {
		return priority.Unset
	}
	top := tiers[0]
	for _, tier := range tiers[1:] {
		if tier.Rank() < top.Rank() {
			top = tier
		}
	}
	return top
}

func (m *Model) reviewChatHeader(width, height int) []string {
	count := m.reviewChatHeaderHeight(height)
	if count == 0 {
		return nil
	}
	label := "Review chat"
	r, ok := m.focusedReview()
	if ok {
		label += " · " + r.Repo + "#" + strconv.Itoa(r.Number)
	}
	lines := []string{selectedLabelStyle.Render(truncateTail(cleanText(label), width))}
	if count == 2 {
		lines = append(lines, valueStyle.Render(truncateTail(cleanText(r.Title), width)))
	}
	return lines
}

func (m *Model) reviewChatHeaderHeight(height int) int {
	if m.reviewChatID == "" {
		return 0
	}
	return min(2, max(height-3, 0))
}

// reviewLines is how many rail lines one ask takes.
const reviewLines = 2

// reviewTabLines is the Reviews tab's list: each listed ask (see
// reviewListed) as its pull request and title, then who asked and what it
// changes.
func (m *Model) reviewTabLines(width, height int) []contentLine {
	var listed []int
	for i, r := range m.reviews {
		if m.reviewListed(r) {
			listed = append(listed, i)
		}
	}
	if len(listed) == 0 {
		var lines []contentLine
		for _, line := range m.emptyReviewsLines(width, height) {
			lines = append(lines, contentLine{text: line})
		}
		return lines
	}
	m.selectedReview()
	styles := viewStyles()
	inner := max(width-railGutter, 1)
	render := func(spans []Span) string {
		var b strings.Builder
		for _, span := range spans {
			b.WriteString(styles[viewStyleKey{span.Tone, span.Bold}].Render(cleanText(span.Text)))
		}
		return textfmt.TruncateWidth(b.String(), inner, "…")
	}
	first := max(0, slices.Index(listed, m.reviewsCursor)-max(height/reviewLines, 1)+1)
	marked := false
	var lines []contentLine
	for _, i := range listed[first:] {
		if len(lines) >= height {
			break
		}
		selected := m.onReviewsTab() && i == m.reviewsCursor
		bg := panelHex()
		if selected {
			bg = selectedHex()
		}
		r := m.reviews[i]
		head, meta := reviewSpans(r, selected)
		if tier := m.reviewPriority(r); tier != priority.Unset {
			tone := ToneGood
			if tier.Deferred() {
				tone = ToneBad
			}
			head = slices.Insert(head, 1, Span{Text: tier.Glyph() + " ", Tone: tone})
		}
		if origin := m.reviewOrigin(r); origin != nil {
			meta = append(meta, Span{Text: " · " + m.displayName(*origin), Tone: ToneAccent})
		}
		// The marker goes on the pull request's first ask: the drain hands
		// the pull request over once.
		if key := prKey(r); key == m.triageNext.review && !marked {
			marked = true
			meta = append([]Span{meta[0], {Text: triageNextLabel, Tone: ToneAccent, Bold: true}, {Text: " · ", Tone: ToneMuted}}, meta[1:]...)
		}
		label, tone := m.reviewSessionLabel(m.reviews[i])
		if why := m.reviewHeldReason(r); why != "" && !m.inReviewBatch(r) {
			// A raised pull request kept out of the batch is listed for this
			// line alone, so it leads.
			meta = append([]Span{{Text: "  "}, {Text: "held back: " + why, Tone: ToneWarn}, {Text: " · ", Tone: ToneMuted}}, meta[1:]...)
		} else if label == staleBriefingLabel {
			// Put the warning before the metadata so a narrow rail keeps it.
			meta = append([]Span{{Text: "  "}, {Text: label, Tone: tone}, {Text: " · ", Tone: ToneMuted}}, meta[1:]...)
		} else if label != "" && m.reviews[i].State != store.ReviewStarted {
			meta = append(meta, Span{Text: " · ", Tone: ToneMuted}, Span{Text: label, Tone: tone})
		}
		lines = append(lines,
			contentLine{text: spaces(railInset) + render(head), tone: bg, bg: bg, reviewKey: reviewKey(r)},
			contentLine{text: spaces(railInset) + render(meta), tone: bg, bg: bg, reviewKey: reviewKey(r)})
	}
	return lines[:min(len(lines), height)]
}

func (m *Model) emptyReviewsLines(width, height int) []string {
	title := centerLine(lipgloss.NewStyle().Bold(true).Foreground(colorBright).Render("nothing to review"), width)
	block := []string{title, "", centerLine(m.keyHint(keymap.ContextReviews, keymap.Refresh, "fetches from GitHub"), width)}
	if offer := m.reviewBacklogOffer(); offer != "" {
		title = centerLine(lipgloss.NewStyle().Bold(true).Foreground(colorBright).Render("review batch done"), width)
		block = []string{title, "", centerLine(offer, width)}
	}
	if height < len(block) {
		return block[:max(height, 0)]
	}
	out := make([]string, height)
	copy(out[(height-len(block))/2:], block)
	return out
}

// reviewSpans is one ask's two lines: the pull request and its title, then
// who asked, when, and what the change weighs.
func reviewSpans(r store.ReviewRequest, selected bool) (head, meta []Span) {
	marker := "  "
	if selected {
		marker = "❯ "
	}
	head = []Span{
		{Text: marker, Tone: ToneAccent, Bold: true},
		{Text: r.Repo + "#" + strconv.Itoa(r.Number) + " ", Tone: ToneAccent},
		{Text: r.Title, Bold: selected},
	}
	meta = []Span{{Text: "  "}}
	add := func(text string, tone Tone) {
		if len(meta) > 1 {
			meta = append(meta, Span{Text: " · ", Tone: ToneMuted})
		}
		meta = append(meta, Span{Text: text, Tone: tone})
	}
	if r.Author != "" {
		add("by "+r.Author, ToneMuted)
	}
	add(reviewAge(time.Since(r.TriggeredAt)), ToneMuted)
	if tier := difficultySpan(r); tier.Text != "" {
		add(tier.Text, tier.Tone)
	}
	if r.Trigger != "session" {
		meta = append(meta, Span{Text: " · ", Tone: ToneMuted},
			Span{Text: "+" + strconv.Itoa(r.Additions), Tone: ToneGood},
			Span{Text: " -" + strconv.Itoa(r.Deletions), Tone: ToneBad})
	}
	if glyph := checksGlyph(forge.ChecksState(r.Checks)); glyph != "" {
		add(glyph, checksTone(forge.ChecksState(r.Checks)))
	}
	if r.Draft {
		add("draft", ToneMuted)
	}
	if r.Conflicting {
		add("conflicts", ToneBad)
	}
	if r.State == store.ReviewStarted {
		add("started", ToneWarn)
	}
	if b := r.Brief; b != nil {
		add(b.Relevance, relevanceTone(b.Relevance))
		if b.OutdatedFor(r.HeadSHA) {
			add(outdatedBriefLabel, ToneWarn)
		}
		add("→ "+cleanText(b.NextStep), ToneAccent)
	}
	return head, meta
}

// outdatedBriefLabel marks a brief that read an earlier commit than the pull request's head.
const outdatedBriefLabel = "brief outdated"

// relevanceTone colours a brief's relevance: green to keep, amber to refresh, red to drop.
func relevanceTone(relevance string) Tone {
	switch relevance {
	case store.RelevanceLive:
		return ToneGood
	case store.RelevanceStale:
		return ToneWarn
	case store.RelevanceSuperseded, store.RelevanceObsolete:
		return ToneBad
	}
	return ToneMuted
}

// briefLines is a recorded brief as the detail column shows it, each field wrapped to width and
// the empty ones left out.
func briefLines(r store.ReviewRequest, width int, line func(string, Tone, bool) string) []string {
	b := r.Brief
	if b == nil {
		return nil
	}
	title := "Brief"
	if b.OutdatedFor(r.HeadSHA) {
		title += " (" + outdatedBriefLabel + ")"
	}
	out := []string{"", line(title, ToneAccent, true)}
	for _, e := range briefEntries(b) {
		for _, part := range textfmt.Wrap(e.text, width) {
			out = append(out, line(part, e.tone, e.bold))
		}
	}
	return out
}

// briefEntry is one field of a brief as the queue and the Brief tab draw it.
type briefEntry struct {
	text string
	tone Tone
	bold bool
}

// briefEntries is a brief's fields in reading order, empty ones left out.
func briefEntries(b *store.PRBrief) []briefEntry {
	out := []briefEntry{{text: cleanText(b.Summary), tone: ToneMuted}}
	relevance := "Relevance: " + b.Relevance
	if b.Evidence != "" {
		relevance += " (" + b.Evidence + ")"
	}
	out = append(out, briefEntry{text: cleanText(relevance), tone: relevanceTone(b.Relevance)})
	for _, field := range [][2]string{
		{"Reviewer's risks", b.Risks}, {"Conflicts", b.Conflicts}, {"Split", b.Split}, {"Status", b.Status},
	} {
		if field[1] != "" {
			out = append(out, briefEntry{text: cleanText(field[0] + ": " + field[1]), tone: ToneMuted})
		}
	}
	return append(out, briefEntry{text: cleanText("Next: " + b.NextStep), tone: ToneGood, bold: true})
}

// reviewDetailLines is the content column on the Reviews tab: the selected
// ask in full, with the keys that act on it.
func (m *Model) reviewDetailLines(width int) []string {
	r, ok := m.selectedReview()
	if !ok {
		return []string{"", mutedStyle.Render("Nothing is waiting for your review.")}
	}
	styles := viewStyles()
	line := func(text string, tone Tone, bold bool) string {
		return textfmt.TruncateWidth(styles[viewStyleKey{tone, bold}].Render(cleanText(text)), width, "…")
	}
	out := []string{"",
		line(r.Repo+"#"+strconv.Itoa(r.Number), ToneAccent, true),
		textfmt.TruncateWidth(lipgloss.NewStyle().Bold(true).Foreground(colorBright).Render(cleanText(r.Title)), width, "…"),
		"",
	}
	if r.Author != "" {
		out = append(out, line("by "+r.Author, ToneMuted, false))
	}
	out = append(out, line(triggerLabel(r.Trigger)+" "+reviewAge(time.Since(r.TriggeredAt)), ToneMuted, false))
	change := ""
	if r.Trigger != "session" {
		change = fmt.Sprintf("+%d -%d · %s", r.Additions, r.Deletions, countOf(r.ChangedFiles, "file"))
	}
	if glyph := checksGlyph(forge.ChecksState(r.Checks)); glyph != "" {
		if change != "" {
			change += " · "
		}
		change += glyph + " checks"
	}
	if r.Draft {
		change += " · draft"
	}
	out = append(out, line(change, ToneMuted, false))
	if label, tone := m.reviewSessionLabel(r); label != "" {
		out = append(out, line(label, tone, false))
	}
	out = append(out, briefLines(r, width, line)...)
	if origin := m.reviewOrigin(r); origin != nil {
		out = append(out, "", line("Session: "+m.displayName(*origin), ToneAccent, false))
	}
	if tier := m.reviewPriority(r); tier != priority.Unset {
		out = append(out, line("Priority: "+tier.Label(), ToneGood, false))
	}
	if tier := difficultySpan(r); tier.Text != "" {
		how := "guessed from its size"
		if r.Difficulty != "" {
			how = "set by hand"
		}
		out = append(out, line("Difficulty: "+r.EffectiveDifficulty()+" ("+how+")", tier.Tone, false))
	}
	if r.URL != "" {
		out = append(out, "", line(r.URL, ToneMuted, false))
	}
	return out
}

// reviewActionRows is the docked bar's height budget. The pane above it is
// where a review is read, so the bar names what it can fit and cuts the rest
// rather than taking the room the diff needs.
const reviewActionRows = 2

// reviewActionBar is the always-on line of keys at the foot of the review
// pane, the way the snippets tier is always on in the footer. It follows the
// screen: the queue entry, an open pull request, or the summary being typed.
func (m *Model) reviewActionBar(width int) []string {
	pairs := m.reviewActionPairs()
	if len(pairs) == 0 {
		return nil
	}
	lines := splitLines(legendInline(pairs, width))
	if len(lines) > reviewActionRows {
		lines = lines[:reviewActionRows]
		lines[reviewActionRows-1] = textfmt.TruncateWidth(lines[reviewActionRows-1], max(width-2, 1), "") + " …"
	}
	return lines
}

// reviewActionPairs is what the bar names, in the order a narrow pane keeps:
// the acts that finish the review first, the ways around it after.
func (m *Model) reviewActionPairs() [][2]string {
	page := m.reviewPage()
	if page == nil {
		r, ok := m.selectedReview()
		if !ok {
			return nil
		}
		var pairs [][2]string
		add := func(action keymap.Action, text string) {
			if key := m.tightCap(keymap.ContextReviews, action); key != "" {
				pairs = append(pairs, [2]string{key, text})
			}
		}
		draft := "draft"
		if r.Draft {
			draft = "ready"
		}
		add(keymap.ReviewMerge, "merge")
		add(keymap.ReviewDraftToggle, draft)
		add(keymap.ReviewDismiss, "remove")
		add(keymap.ReviewView, "open")
		add(keymap.ReviewStart, "chat")
		add(keymap.ReviewOpen, "GitHub")
		add(keymap.Refresh, "fetch")
		add(keymap.ReviewDifficulty, "difficulty")
		add(keymap.Close, "sessions")
		return pairs
	}
	if page.compose != nil {
		submit := "submit"
		if page.compose.event == "" {
			submit = "save"
		}
		return [][2]string{{"enter", submit}, {"alt+↵", "new line"}, {"esc", "cancel"}}
	}
	var pairs [][2]string
	add := func(action keymap.Action, text string) {
		if key := m.tightCap(keymap.ContextReviewPage, action); key != "" {
			pairs = append(pairs, [2]string{key, text})
		}
	}
	draft := page.review.Draft
	if detail := m.reviewsPR().cache.details[page.key()]; detail != nil {
		draft = detail.Draft
	}
	draftLabel := "draft"
	if draft {
		draftLabel = "ready"
	}
	add(keymap.ReviewMerge, "merge")
	add(keymap.ReviewDraftToggle, draftLabel)
	add(keymap.ReviewDismiss, "remove")
	add(keymap.ReviewApprove, "approve")
	add(keymap.ReviewRequestChanges, "changes")
	add(keymap.ReviewCommentOnly, "comment")
	add(keymap.ReviewAsk, "ask")
	if page.tab == tabFiles || page.tab == tabBrief {
		add(keymap.ReviewComment, "comment line")
		if _, ok := page.selectedDraft(); ok {
			add(keymap.ReviewKeepDraft, "keep")
			add(keymap.ReviewDropDraft, "drop")
			add(keymap.ReviewEditDraft, "edit")
		}
	}
	add(keymap.ReviewStart, "chat")
	add(keymap.ReviewOpen, "GitHub")
	add(keymap.Refresh, "refresh")
	add(keymap.Close, "back")
	return pairs
}

func checksTone(state forge.ChecksState) Tone {
	switch state {
	case forge.ChecksPassing:
		return ToneGood
	case forge.ChecksFailing:
		return ToneBad
	case forge.ChecksPending:
		return ToneWarn
	}
	return ToneMuted
}

// ownDraft is whether r is one of the operator's own pull requests and still a draft.
func ownDraft(r store.ReviewRequest) bool {
	return r.Draft && (r.Trigger == store.TriggerMine || r.Trigger == "session")
}

func triggerLabel(trigger string) string {
	switch forge.Trigger(trigger) {
	case "session":
		return "opened by a session"
	case forge.TriggerMine:
		return "yours"
	case forge.TriggerLabel:
		return "labelled"
	case forge.TriggerComment:
		return "asked in a comment"
	}
	return "requested"
}

// reviewAge is how long ago an ask was made, in the one unit that reads.
func reviewAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h ago"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d ago"
}

func (m *Model) toggleReviewsTab() tea.Cmd {
	if !m.reviewQueue {
		m.errBar.text = "Turn on Reviews in Settings → Experimental features"
		return nil
	}
	m.triageStartupEnter = false
	// Showing one queue, the tab is the view and so what triage walks.
	if !m.showsBoth() {
		next := triageContentReviews
		if m.reviewsTab {
			next = triageContentSessions
		}
		if err := m.saveTriageContent(next); err != nil {
			m.errBar.text = "saving triage content: " + err.Error()
		}
		m.triageContent = next
	}
	if !m.reviewsTab {
		return tea.Batch(m.returnToReviewQueue(), m.resizeSessions(), m.keepReviewsAhead())
	}
	m.triageResume = false
	var leave tea.Cmd
	if m.reviewChatID != "" {
		leave = m.leaveFocus()
	}
	return tea.Batch(leave, m.leaveReviewsTab(false), m.resizeSessions(), m.schedulePreview())
}

func (m *Model) combinedViewsLabel() string {
	if m.showsBoth() {
		return "show one"
	}
	return "show both"
}

func (m *Model) toggleCombinedViews() tea.Cmd {
	if !m.reviewQueue {
		m.errBar.text = "Turn on Reviews in Settings → Experimental features"
		return nil
	}
	// Showing one keeps the tab in front, and triage walks what stays shown.
	next := triageContentBoth
	if m.showsBoth() {
		next = triageContentSessions
		if m.reviewsTab {
			next = triageContentReviews
		}
	}
	if err := m.saveTriageContent(next); err != nil {
		m.errBar.text = "saving triage content: " + err.Error()
		return nil
	}
	m.triageContent = next
	return tea.Batch(m.resizeSessions(), m.keepReviewsAhead())
}

// leaveReviewsTab puts the sessions back on the rail, and in a triage walk
// moves on to the next item that needs a person, passing over the review in
// front: leaving is not acting on it, so it comes back later in the pass.
func (m *Model) leaveReviewsTab(advance bool) tea.Cmd {
	if !advance || !m.advancesOnLeave() {
		m.reviewsTab = false
		m.reviewHandedKey = ""
		return nil
	}
	return m.passOverReview()
}

// reviewsTabAllows are the list actions the Reviews tab passes through: none
// of them acts on the row under the cursor.
var reviewsTabAllows = map[keymap.Action]bool{
	keymap.Quit: true, keymap.Settings: true, keymap.Help: true,
	keymap.QuickActions: true, keymap.Triage: true, keymap.ReviewsTab: true,
	keymap.IngestReviews: true, keymap.RefillReviewBatch: true, keymap.TriageContent: true, keymap.LegendPeek: true,
	keymap.CombinedViews: true, keymap.NewSession: true, keymap.NewSessionForm: true,
	keymap.NewSessionPick: true, keymap.FoldRailSystem: true, keymap.FoldRailDetails: true,
	keymap.FoldRailSessions: true, keymap.FoldRailReviews: true, keymap.QuotaGraph: true,
	keymap.ApprovalsView: true,
}

// reviewsTabKey answers a key while the Reviews tab is up. Its own keys come
// first; a list key that acts on a session is refused rather than aimed at
// whatever row the hidden sessions list left the cursor on.
func (m *Model) reviewsTabKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if !m.onReviewsTab() {
		return m, nil, false
	}
	if m.reviewPageOpen() {
		return m.reviewPageKey(msg)
	}
	if action, bound := m.action(keymap.ContextReviews, msg); bound {
		model, cmd := m.reviewsTabAction(action)
		return model, cmd, true
	}
	action, bound := m.action(keymap.ContextList, msg)
	if !bound {
		return m, nil, true
	}
	return m.reviewsTabListAction(action)
}

// reviewPageKey answers a key while a pull request's page is open on the
// Reviews tab: a summary or comment being written takes every key, then the
// page's own keys, then the list keys the tab passes through.
func (m *Model) reviewPageKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if m.reviewPage().compose != nil {
		model, cmd := m.handleComposeKey(msg)
		return model, cmd, true
	}
	if action, bound := m.action(keymap.ContextReviewPage, msg); bound {
		model, cmd := m.handleReviewPageKey(action, bound)
		return model, cmd, true
	}
	action, bound := m.action(keymap.ContextList, msg)
	if bound && action == keymap.HandOver {
		model, cmd := m.reviewsTabAction(action)
		return model, cmd, true
	}
	if bound && reviewsTabAllows[action] {
		return m, nil, false
	}
	return m, nil, true
}

// reviewPageLines is the content column while a pull request's page is open:
// its title, then the page.
func (m *Model) reviewPageLines(width, height int) []string {
	view := m.reviewsPR()
	styles := viewStyles()
	var out []string
	if height >= 11 {
		out = append(out, "", styles[viewStyleKey{ToneMuted, true}].Render(textfmt.TruncateWidth(cleanText(view.pageTitle()), width, "…")), "")
	}
	for _, row := range view.renderPage(width, height-len(out)) {
		var b strings.Builder
		for _, span := range row {
			b.WriteString(hyperlink(span.link, styles[viewStyleKey{span.Tone, span.Bold}].Render(cleanText(span.Text))))
		}
		out = append(out, textfmt.TruncateWidth(b.String(), width, "…"))
	}
	return out
}

// reviewsTabListAction is what a list action does on the Reviews tab: it
// runs if it does not act on a session, and is refused if it does.
func (m *Model) reviewsTabListAction(action keymap.Action) (tea.Model, tea.Cmd, bool) {
	if !m.onReviewsTab() {
		return m, nil, false
	}
	if reviewsTabAllows[action] {
		return m, nil, false
	}
	if model, cmd := m.reviewsTabAction(action); model != nil {
		return model, cmd, true
	}
	m.errBar.text = "that key acts on a session — " + m.tightCap(keymap.ContextList, keymap.ReviewsTab) + " goes back to Sessions"
	return m, nil, true
}

// reviewsTabAction answers one of the Reviews tab's own actions. A nil model
// is an action the tab does not have.
func (m *Model) reviewsTabAction(action keymap.Action) (tea.Model, tea.Cmd) {
	switch action {
	case ActionClose:
		return m, m.leaveReviewsTab(true)
	case keymap.HandOver:
		// Handing over from a review is passing it over, as it is from a
		// session; without a queue to walk the key does nothing here either.
		if !m.advancesOnLeave() {
			return m, nil
		}
		return m, m.passOverReview()
	case keymap.CursorUp, keymap.CursorDown:
		step := 1
		if action == keymap.CursorUp {
			step = -1
		}
		if _, ok := m.selectedReview(); ok {
			if i := m.listedReviewFrom(m.reviewsCursor+step, step); i >= 0 {
				m.reviewsCursor = i
			}
		}
		return m, nil
	case keymap.Refresh:
		return m, m.ingestReviews()
	case keymap.ReviewDifficultyFilter:
		return m, m.cycleReviewCeiling()
	case keymap.Priority, keymap.ReviewDifficulty, keymap.ReviewOpen, keymap.ReviewDismiss, keymap.ReviewStart, keymap.ReviewView, keymap.ReviewAuthor,
		keymap.ReviewMerge, keymap.ReviewDraftToggle, keymap.ReviewExplain, keymap.ReviewAddressComments,
		keymap.ReviewResolveConflicts, keymap.ReviewSplit, keymap.ReviewCloseSuperseded:
	default:
		return nil, nil
	}
	r, ok := m.selectedReview()
	if !ok {
		return m, nil
	}
	return m.reviewAction(r, action)
}

func (m *Model) reviewAction(r store.ReviewRequest, action keymap.Action) (tea.Model, tea.Cmd) {
	switch action {
	case keymap.Priority:
		return m.cycleReviewPriority(r)
	case keymap.ReviewDifficulty:
		return m, m.cycleReviewDifficulty(r)
	case keymap.ReviewAuthor:
		return m.openReviewAuthor(r)
	case keymap.ReviewOpen:
		return m, openLink(r.URL)
	case keymap.ReviewDismiss:
		ok, reload := m.setReviewState(r, store.ReviewDismissed, "")
		if !ok {
			return m, nil
		}
		m.closePullRequest()
		m.reportDone("dismissed " + r.Repo + "#" + strconv.Itoa(r.Number))
		if m.mode == modeFocus {
			return m, tea.Batch(reload, m.returnToReviewQueue())
		}
		return m, reload
	case keymap.ReviewMerge:
		return m.confirmMergeReview(r)
	case keymap.ReviewDraftToggle:
		return m, m.toggleReviewDraft(r)
	case keymap.ReviewView:
		leave := m.returnToReviewQueue()
		if page := m.reviewPage(); page != nil && reviewKey(page.review) == reviewKey(r) {
			return m, leave
		}
		return m, tea.Batch(leave, m.openReview(r))
	case keymap.ReviewStart:
		return m.startReview(r)
	case keymap.ReviewExplain, keymap.ReviewAddressComments, keymap.ReviewResolveConflicts, keymap.ReviewSplit:
		return m.askAboutReview(r, action)
	case keymap.ReviewCloseSuperseded:
		return m.confirmCloseSuperseded(r)
	}
	return m, nil
}

// reloadReviewRequests reads the queue where it stands. It waits on the
// store, so only New calls it, before the event loop runs; on the loop the
// queue is read by loadReviews.
func (m *Model) reloadReviewRequests() error {
	open, err := m.store.OpenReviewRequests()
	if err == nil {
		m.replaceReviews(open)
	}
	return err
}

// setReviewState moves every open ask on the pull request. The row and the
// page follow at once, and reload reads the queue again to confirm.
func (m *Model) setReviewState(r store.ReviewRequest, state, sessionID string) (ok bool, reload tea.Cmd) {
	if err := m.store.SetPullRequestReviewState(r.Repo, r.Number, state, sessionID, r.HeadSHA, time.Now()); err != nil {
		m.errBar.text = "review queue: " + err.Error()
		return false, nil
	}
	reload = m.patchReviews(r.Repo, r.Number, reviewStateEdit(state, sessionID, r.HeadSHA))
	m.rebuildRows()
	// Opening, dismissing or finishing a pull request moves the queue up.
	return true, tea.Batch(reload, m.topUpReviews())
}

func (m *Model) focusedReview() (store.ReviewRequest, bool) {
	if !m.reviewQueue {
		return store.ReviewRequest{}, false
	}
	id := m.cursorSessionID()
	for _, r := range m.reviews {
		if r.SessionID != "" && r.SessionID == id {
			return r, true
		}
	}
	return store.ReviewRequest{}, false
}

func (m *Model) reviewChatActions() []quickActionEntry {
	r, ok := m.focusedReview()
	if !ok {
		return nil
	}
	actions := []quickActionEntry{
		{action: keymap.ReviewView, label: "View pull request details"},
		{action: keymap.ReviewOpen, label: "Open on GitHub"},
		{action: keymap.ReviewDifficulty, label: "Set review difficulty"},
		{action: keymap.ReviewDismiss, label: "Dismiss review"},
	}
	if m.reviewOrigin(r) != nil {
		actions = append(actions, quickActionEntry{action: keymap.ReviewAuthor, label: "Ask the originating session"})
	}
	if briefingStale(r.SessionHead, m.reviewHead(r)) {
		actions = append(actions, quickActionEntry{action: keymap.ReviewStart, label: "Refresh briefing"})
	}
	return append(actions, reviewAskEntries...)
}

func (m *Model) returnToReviewQueue() tea.Cmd {
	var leave tea.Cmd
	if m.mode == modeFocus {
		if r, ok := m.focusedReview(); ok {
			for i, ask := range m.reviews {
				if reviewKey(ask) == reviewKey(r) {
					m.reviewsCursor = i
					break
				}
			}
		}
		leave = m.leaveFocus()
	}
	m.reviewsTab = true
	m.triageResume = false
	m.searching = false
	m.quick.active = false
	return leave
}

// confirmMergeReview asks before landing a pull request. The question names
// the base branch and the head it pins, so the operator reads what GitHub is
// about to merge rather than just which row they were on.
func (m *Model) confirmMergeReview(r store.ReviewRequest) (tea.Model, tea.Cmd) {
	name := r.Repo + "#" + strconv.Itoa(r.Number)
	base, draft := "", r.Draft
	checks := forge.ChecksState(r.Checks)
	head := m.reviewHead(r)
	if page := m.reviewPage(); page != nil && page.review.Repo == r.Repo && page.review.Number == r.Number {
		if detail := m.reviewsPR().cache.details[page.key()]; detail != nil {
			base, draft, checks, head = detail.BaseRef, detail.Draft, detail.Checks, detail.HeadSHA
		}
	}
	if draft {
		ctx := keymap.ContextReviews
		if m.reviewPageOpen() {
			ctx = keymap.ContextReviewPage
		}
		m.errBar.text = name + " is a draft — " + m.pressTo(ctx, keymap.ReviewDraftToggle, "mark it ready first")
		return m, nil
	}
	short := head
	if len(short) > 7 {
		short = short[:7]
	}
	question := "Merge " + name
	if base != "" {
		question += " into " + base
	}
	question += "?"
	consequence := "GitHub merges the head you are looking at"
	if short != "" {
		consequence += " (" + short + ")"
	}
	consequence += " with the repository's default method."
	if checks == forge.ChecksFailing {
		consequence += " Its checks are failing."
	}
	m.confirm = confirmTarget{
		action: actionReviewMerge,
		label:  question + " " + consequence,
		review: &r,
	}
	m.mode = modeConfirmDelete
	return m, nil
}

// reviewMergedMsg is GitHub's answer to a merge, with the ask it was made for.
type reviewMergedMsg struct {
	review store.ReviewRequest
	err    error
}

// mergePullRequest lands the pull request off the loop. The head the page
// showed rides along, so GitHub refuses a merge of a branch that moved since.
func (m *Model) mergePullRequest(r store.ReviewRequest) tea.Cmd {
	return func() tea.Msg {
		return reviewMergedMsg{review: r, err: forge.NewGitHub().MergePullRequest(r.Repo, r.Number, r.HeadSHA)}
	}
}

func (m *Model) finishMerge(msg reviewMergedMsg) (tea.Model, tea.Cmd) {
	r := msg.review
	name := r.Repo + "#" + strconv.Itoa(r.Number)
	if msg.err != nil {
		m.errBar.done = ""
		m.errBar.text = "merge failed on " + name + ": " + msg.err.Error()
		return m, nil
	}
	if err := m.store.SetPullRequestReviewState(r.Repo, r.Number, store.ReviewDismissed, "", r.HeadSHA, time.Now()); err != nil {
		m.errBar.text = "review queue: " + err.Error()
		return m, nil
	}
	if page := m.reviewPage(); page != nil && page.review.Repo == r.Repo && page.review.Number == r.Number {
		m.closePullRequest()
	}
	reload := m.patchReviews(r.Repo, r.Number, reviewStateEdit(store.ReviewDismissed, "", r.HeadSHA))
	m.rebuildRows()
	m.reportDone("merged " + name)
	return m, tea.Batch(reload, m.topUpReviews())
}

// reviewDraftToggledMsg is GitHub's answer to a draft toggle. draft is the
// state the pull request was moved to, not the one it was in.
type reviewDraftToggledMsg struct {
	review store.ReviewRequest
	draft  bool
	err    error
}

// toggleReviewDraft turns the pull request into a draft or back. The state it
// is in comes from the fetched page when there is one, and from the queued ask
// otherwise.
func (m *Model) toggleReviewDraft(r store.ReviewRequest) tea.Cmd {
	draft := r.Draft
	if page := m.reviewPage(); page != nil && page.review.Repo == r.Repo && page.review.Number == r.Number {
		if detail := m.reviewsPR().cache.details[page.key()]; detail != nil {
			draft = detail.Draft
		}
	}
	name := r.Repo + "#" + strconv.Itoa(r.Number)
	report := "marking " + name + " ready for review…"
	if !draft {
		report = "turning " + name + " into a draft…"
	}
	m.reportDone(report)
	return func() tea.Msg {
		return reviewDraftToggledMsg{review: r, draft: !draft, err: forge.NewGitHub().SetPullRequestDraft(r.Repo, r.Number, !draft)}
	}
}

func (m *Model) finishDraftToggle(msg reviewDraftToggledMsg) (tea.Model, tea.Cmd) {
	r := msg.review
	name := r.Repo + "#" + strconv.Itoa(r.Number)
	if msg.err != nil {
		m.errBar.done = ""
		m.errBar.text = "could not change the draft state of " + name + ": " + msg.err.Error()
		return m, nil
	}
	if err := m.store.SetPullRequestDraft(r.Repo, r.Number, msg.draft, time.Now()); err != nil {
		m.errBar.text = "review queue: " + err.Error()
		return m, nil
	}
	if page := m.reviewPage(); page != nil && page.review.Repo == r.Repo && page.review.Number == r.Number {
		page.review.Draft = msg.draft
		if detail := m.reviewsPR().cache.details[page.key()]; detail != nil {
			detail.Draft = msg.draft
		}
	}
	reload := m.patchReviews(r.Repo, r.Number, reviewDraftEdit(msg.draft))
	m.rebuildRows()
	state := "ready for review"
	if msg.draft {
		state = "a draft"
	}
	m.reportDone(name + " is now " + state)
	return m, reload
}

// startReview opens the live chat prepared for the latest known head,
// launching it on demand if there is no current session.
func (m *Model) startReview(r store.ReviewRequest) (tea.Model, tea.Cmd) {
	r.HeadSHA = m.reviewHead(r)
	id := ""
	if sess, head := m.reviewSession(r); sess != nil && !briefingStale(head, r.HeadSHA) &&
		(m.tmux.Exists(sess.ID) || m.isHibernated(*sess)) {
		id = sess.ID
	} else {
		launched, err := m.launchReview(r)
		if err != nil {
			logging.Warn("review session not started", "repo", r.Repo, "number", r.Number, logging.Err(err))
			m.reportLaunchError(err)
			return m, nil
		}
		id = launched
		m.errBar.text = ""
	}
	return m.openReviewChat(r, id)
}

// openReviewChat marks the ask started with session id and lands in its chat.
func (m *Model) openReviewChat(r store.ReviewRequest, id string) (tea.Model, tea.Cmd) {
	ok, reload := m.setReviewState(r, store.ReviewStarted, id)
	if !ok {
		return m, nil
	}
	var leave tea.Cmd
	if m.mode == modeFocus {
		leave = m.leaveFocus()
	}
	m.reviewsTab = true
	m.quick.active = false
	for i, ask := range m.reviews {
		if reviewKey(ask) == reviewKey(r) {
			m.reviewsCursor = i
			break
		}
	}
	return m, tea.Batch(reload, leave, m.focusReviewChat(r, id), m.refreshCmd())
}

func (m *Model) focusReviewChat(r store.ReviewRequest, id string) tea.Cmd {
	m.clearPreviewState()
	m.previewGen++
	wasReview := m.reviewsTab
	m.reviewsTab = true
	m.reviewChatID = id
	_, focus := m.focusSelected()
	if m.mode != modeFocus || m.focusedID != id {
		m.reviewsTab = wasReview
		m.reviewChatID = ""
		return focus
	}
	if page := m.reviewPage(); page != nil && (page.review.Repo != r.Repo || page.review.Number != r.Number) {
		m.closePullRequest()
	}
	return tea.Batch(focus, m.schedulePreview())
}

// launchReview starts the review session for an ask's pull request without
// landing in it.
func (m *Model) launchReview(r store.ReviewRequest) (string, error) {
	tool, model, err := m.reviewTool()
	if err != nil {
		return "", err
	}
	return m.launchReviewWith(r, tool, model, "")
}

// launchReviewWith starts a review session on a CLI and model already
// chosen, so a fetch that prepares several briefings asks the pool once.
// Every launch starts a prep timing, so on-demand briefings and stale-head
// refreshes are measured as well as prepared ones.
// then, when set, is a request the session takes up once its brief is recorded.
func (m *Model) launchReviewWith(r store.ReviewRequest, tool, model, then string) (string, error) {
	id, err := m.spawnReview(r, tool, model, then)
	if err != nil {
		return "", err
	}
	if timeErr := m.store.StartPRPrep(r, id, time.Now()); timeErr != nil {
		logging.Warn("review prep timing not started", "repo", r.Repo, "number", r.Number, logging.Err(timeErr))
	}
	return id, nil
}

func (m *Model) spawnReview(r store.ReviewRequest, tool, model, then string) (string, error) {
	cfg := m.cfg.Integrations.Reviews
	dir, ok := resolveExistingDir(cfg.Directory, m.groupDefaultDir(rootGroup))
	if !ok {
		return "", errors.New("working directory does not exist: " + dir)
	}
	name := "review-" + path.Base(r.Repo) + "-" + strconv.Itoa(r.Number)
	return m.spawnSessionAs(tool, model, name, dir, rootGroup, reviewPrompt(cfg, r, then), false, store.SourceUser)
}

// reviewPrompt is what a review session for r is started with. A session
// started to take up then gets no conflict prelude: the operator's request
// says what to change, and a read-only one must not be preceded by a push.
func reviewPrompt(cfg config.Reviews, r store.ReviewRequest, then string) string {
	conflict := ""
	if then == "" {
		conflict = conflictPrompt(cfg, r)
	}
	prompt := strings.NewReplacer(
		"{repo}", r.Repo,
		"{number}", strconv.Itoa(r.Number),
		"{head}", r.HeadSHA,
		"{url}", r.URL,
	).Replace(cfg.PromptOrDefault() + config.BriefPrompt + conflict)
	if then != "" {
		prompt += reviewThenMarker + then
	}
	return prompt
}

// reviewThenMarker opens the operator's request in a review session's prompt.
const reviewThenMarker = "\n\nOnce the brief is recorded: "

// conflictPrompt is what a review session is told about a conflicting pull
// request: nothing unless GitHub said CONFLICTING and resolving is on.
func conflictPrompt(cfg config.Reviews, r store.ReviewRequest) string {
	if !r.Conflicting || !cfg.ResolvesConflicts() {
		return ""
	}
	base := r.BaseRef
	if base == "" {
		base = "its base branch"
	}
	return strings.NewReplacer("{base}", base).Replace(config.ConflictPrompt)
}

func queueSessionReviews(st *store.Store, tracker *worktracker.Tracker, sessions []worktracker.Session, now time.Time) error {
	var found []store.ReviewRequest
	seen := map[string]bool{}
	for _, sess := range sessions {
		urls, err := st.OpenedPRs(sess.ID)
		if err != nil {
			return err
		}
		if len(urls) == 0 {
			continue
		}
		work := tracker.For(sess.ID)
		for _, ref := range work.Refs {
			key := ref.Key()
			pr, ok := work.PRs[key]
			if !ok || !work.Looked[key] || ref.Kind != workspec.KindPR || seen[key] || !slices.Contains(urls, pr.URL) {
				continue
			}
			seen[key] = true
			if pr.Done() {
				if err := st.CloseSessionReview(pr.Repo, pr.Number, now); err != nil {
					return err
				}
				continue
			}
			if pr.State == forge.PRDraft {
				if err := st.SetSessionReviewDraft(pr.Repo, pr.Number, now); err != nil {
					return err
				}
				continue
			}
			if pr.State != forge.PROpen {
				continue
			}
			head := ""
			if pr.CI != nil {
				head = pr.CI.HeadSHA
			}
			found = append(found, store.ReviewRequest{
				Repo: pr.Repo, Number: pr.Number, URL: pr.URL, Title: pr.Title,
				Trigger: "session", TriggerID: key, HeadSHA: head,
				Checks: string(pr.Checks), Conflicting: !pr.Mergeable, TriggeredAt: now,
			})
		}
	}
	_, err := st.UpsertReviewRequests(found, now)
	return err
}

func (m *Model) reviewOrigin(r store.ReviewRequest) *store.Session {
	for i := range m.sessions {
		if m.sessions[i].ID == r.OriginSessionID {
			return &m.sessions[i]
		}
	}
	return r.OriginSession
}

// reviewPriority is a review's effective tier. A tier the operator gave the
// pull request itself is the tier, lower than the inherited one or not: an
// assigned tier outranks every other designation. Only an unset one inherits,
// the better of what the session that opened it and its review chat carry.
func (m *Model) reviewPriority(r store.ReviewRequest) priority.Tier {
	if r.Priority != priority.Unset {
		return m.scale().Clamp(r.Priority)
	}
	tier := r.Priority
	if origin := m.reviewOrigin(r); origin != nil {
		tier = priority.Better(tier, m.inheritedTierOf(*origin))
	}
	if sess, _ := m.reviewSession(r); sess != nil {
		tier = priority.Better(tier, m.inheritedTierOf(*sess))
	}
	return m.scale().Clamp(tier)
}

func (m *Model) replaceReviews(open []store.ReviewRequest) {
	selected := ""
	if m.reviewsCursor >= 0 && m.reviewsCursor < len(m.reviews) {
		selected = reviewKey(m.reviews[m.reviewsCursor])
	}
	m.reviews = open
	m.reviewsCursor = max(0, min(m.reviewsCursor, len(open)-1))
	// The list reads in the order the drain walks it. See reviewRank.
	m.sortReviews(m.reviews)
	for i, r := range m.reviews {
		if reviewKey(r) == selected {
			m.reviewsCursor = i
			break
		}
	}
}

func (m *Model) openReviewAuthor(r store.ReviewRequest) (tea.Model, tea.Cmd) {
	origin := m.reviewOrigin(r)
	if origin == nil {
		m.errBar.text = "the originating session is no longer on the board"
		return m, nil
	}
	var leave tea.Cmd
	if m.mode == modeFocus {
		leave = m.leaveFocus()
	}
	m.closePullRequest()
	m.reviewsTab = false
	m.statusFilter, m.toolFilter, m.search = statusFilterAll, "", ""
	m.showArchived = origin.Archived
	if sessionGone(m.sessions, origin.ID) {
		m.sessions = append(m.sessions, *origin)
	}
	m.reportDone("ask about " + r.URL)
	model, focus := m.landInNewSession(origin.ID)
	return model, tea.Batch(leave, focus)
}
