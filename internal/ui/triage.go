package ui

import (
	"slices"
	"sort"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// triageTiers ranks statuses by how badly a human is needed, best first.
// waiting outranks everything because a waiting agent is stalled on an
// answer this second; working sits below other resting states because the
// one thing triage must never do is walk somebody into a session that is
// mid-turn.
// Errored rows rank here only against each other; see triageKey.fallback.
//
// A background turn can leave an answer ready to read while a shell runs, so
// the drain still hands it over, after everything else of its priority. See
// triageKey.shellRunning.
// A delegating parent still has work owed to it and queues with working rows.
//
// A pull request somebody asked the operator to review ranks as a finished
// turn: work done and waiting to be read. See reviewtriage.go.
//
// triageBlocked sits between waiting and finished. No status reaches it: it
// is the tier an extension ranks a session at when it is blocked on a
// decision about a whole piece of work rather than on one question in front
// of somebody, so a live question leads other work of the same priority.
//
// This is the strict order, which smart triage off restores. Smart triage,
// the default, also ranks walkable sessions by state, then newest turn first
// within each state (see triageScoredTiers and triageScore).
var triageTiers = []string{
	status.Waiting,
	triageBlocked,
	status.Finished,
	status.Idle,
	status.Delegating,
	status.Background,
	status.Pending,
	status.Errored,
	status.Working,
	status.Starting,
	status.Hibernating,
	status.Dead,
}

func triageRank(st string) int {
	for i, tier := range triageTiers {
		if tier == st {
			return i
		}
	}
	return len(triageTiers)
}

const triageBlocked = "blocked"

// triageRankOf is a session's tier, which an extension can override.
func (m *Model) triageRankOf(sess store.Session) int {
	return triageRank(m.triageStateOf(sess))
}

// triageStateOf is the state triage queues a session as. The rank an
// extension gives replaces the row's own status rather than being weighed
// against it: the extension is saying what the queue is about, whatever the
// pane happens to be showing.
func (m *Model) triageStateOf(sess store.Session) string {
	att := m.extAttention[sess.ID]
	if tier := att.Rank.tier(); tier != "" {
		return tier
	}
	if sess.Status == status.Delegating && !att.NeedsPerson {
		return status.Working
	}
	// A stale label is ranked as what the screen shows -- a session at
	// rest -- rather than as what the label claims.
	if m.isStale(sess) || m.isChoreRest(sess) {
		return status.Idle
	}
	if m.isTriageWarmRest(sess) {
		return status.Hibernating
	}
	return m.shownStatus(sess)
}

// triageFinishedSeen is the state smart triage gives a finished session the
// operator has looked at. Looking acknowledges the finish -- the row turns idle
// and acked, and keeps the finish's LastStatusAt -- and a glance, often an
// accidental one, must not drop the work to the rank of a session that never
// finished anything. It ranks just under an unseen finish until input moves it
// on, which is also what clears the ack.
const triageFinishedSeen = "finished-seen"

// Smart triage hands over, inside one priority tier, the walkable sessions by
// the state rank below -- a question before a finish before an idle row -- and
// inside one state, the session the operator turned to most recently first
// (see triageScore).
//
// Newest first because that session is the one whose context the operator
// still holds: going back to what they handed off a minute ago costs less
// than reloading what they last touched hours ago. Recency only orders rows
// of the same state: a fresh idle row never overtakes a finish, and a fresh
// finish never overtakes a question.
var triageScoredTiers = []string{
	status.Waiting,
	triageBlocked,
	status.Finished,
	triageFinishedSeen,
	status.Background,
	status.Idle,
	triageChoreRest,
	status.Errored,
	status.Hibernating,
}

// triageChoreRest is the state smart triage gives a session whose latest turn
// was a board chore, such as a prompt-cache keep-alive: nothing in it is news,
// so it ranks below every other walkable state. See chorerest.go.
const triageChoreRest = "chore-rest"

// triageScoredState is the state smart triage ranks a walkable session as.
// An acked idle session is a finish the operator has seen; an extension's
// rank and a stale label read through triageStateOf. A session needing a
// person in a state with no rank of its own -- a working pane an extension
// escalated without a rank -- ranks as a finish: somebody is needed, and
// nothing says how badly.
func (m *Model) triageScoredState(sess store.Session) string {
	if m.isChoreRest(sess) {
		return triageChoreRest
	}
	st := m.triageStateOf(sess)
	if sess.Status == status.Idle && sess.Acked && m.extAttention[sess.ID].Rank.tier() == "" {
		return triageFinishedSeen
	}
	if !slices.Contains(triageScoredTiers, st) {
		return status.Finished
	}
	return st
}

func (m *Model) triageScoredRank(sess store.Session) int {
	return slices.Index(triageScoredTiers, m.triageScoredState(sess))
}

// triageScore is a walkable session's recency: when the operator last turned
// to it, so a higher score is a more recent turn and goes first.
func triageScore(sess store.Session) float64 {
	return triageRecency(triageWaitingSince(sess))
}

// triageRecency is a time as a score. Microseconds keep it exact in a float64.
func triageRecency(at time.Time) float64 {
	return float64(at.UnixMicro())
}

// triageWaitingSince is when a session last had a person's attention, which
// is what smart triage orders by: the operator's last turn on it (see
// store.Session.OperatorAt), or its creation when there has been none.
//
// Not LastStatusAt. Every turn moves that, and most turns on a board are not
// the operator's: a message another session or an extension queued, a name
// sweep, a nudge, each starts a turn that ends in a fresh finish. Ordering by
// that would put a session nobody has looked at in hours at the head after
// every one of them, though its context left the operator's head long ago.
func triageWaitingSince(sess store.Session) time.Time {
	if !sess.OperatorAt.IsZero() {
		return sess.OperatorAt
	}
	return sess.CreatedAt
}

// now is the model's clock: the wall clock unless a test pinned one.
func (m *Model) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

// requiresInput is the one definition of "this session is waiting on a
// person": the sort, the auto-advance and the attention filter all read it,
// so the queue the rail paints and the queue the walk visits cannot drift apart.
func requiresInput(st string) bool {
	switch st {
	case status.Waiting, status.Errored, status.Finished:
		return true
	}
	return false
}

// needsPerson is whether a session is on the operator's queue: the statuses
// requiresInput names. A method on the model so the status jumps can take it
// beside the walks that read more than a status.
//
// Minus the sessions an extension answers for: a session whose questions
// something else is deciding is not waiting on the operator, and a queue
// that hands it over anyway puts them in a pane they were meant to stay out
// of. See ownedByExtension.
//
// Plus the sessions an extension says need a person whatever their status,
// owned or not: that claim is an escalation, and an ownership must never
// hide one. See Attention.
func (m *Model) needsPerson(sess store.Session) bool {
	// A persistently muted session is one the operator has taken off their queue
	// on purpose. It is not waiting on anybody until they say otherwise,
	// whatever its pane is doing.
	if sess.Muted {
		return false
	}
	if m.extAttention[sess.ID].NeedsPerson {
		return true
	}
	// A finish a keep-alive produced holds nothing the operator has not
	// seen. See chorerest.go.
	if m.isChoreRest(sess) {
		return false
	}
	return requiresInput(sess.Status) && !m.ownedByExtension(sess.ID)
}

// triageWalkable is what a drain will hand over at all: the sessions that
// need a person, the idle ones and the hibernated ones. An idle session is not
// waiting on anybody, so it does not count as attention, but it can be useful
// to hand over in its turn. A background turn can have an answer on screen
// with a shell still running behind it. A hibernated session is resting
// work nobody has steered since it went to sleep: it comes after every
// other row at rest (see triageKey), and handing it over wakes it on its conversation
// (see wakeForFocus). Working, starting and dead stay off, bar a working or
// starting label flagged stale (see stalestatus.go): entering a mid-turn
// session is the one thing triage must never do, and a dead pane cannot be
// entered.
//
// The rail paints this, the mute keys read it and the walk above filters on
// it, so all three say the same thing about a row. A session an extension
// answers for is off it whatever its pane says, and one an extension says
// needs a person is on it whatever its pane says.
// reviewOriginOpen reports whether sess is the originating session of an
// open review ask, so its finished work is queued as a pull request rather
// than as a session result.
func (m *Model) reviewOriginOpen(id string) bool {
	for _, r := range m.reviews {
		if r.OriginSessionID == id && r.Open() {
			return true
		}
	}
	return false
}

func (m *Model) triageWalkable(sess store.Session) bool {
	if sess.Muted {
		return false
	}
	// A finished author hands over through its review instead — but only
	// when reviews are actually in the drain. With triage content set to
	// sessions only, diverting the author stranded its finished work: the
	// review could not be handed over and neither could the session.
	if m.reviewQueue && normalizeTriageContent(m.triageContent) != triageContentSessions && sess.Status == status.Finished && m.reviewOriginOpen(sess.ID) {
		return false
	}
	if m.needsPerson(sess) {
		return true
	}
	if sess.Status == status.Delegating {
		return false
	}
	// A stale working or starting label is walkable for the same reason an
	// idle one is: the screen under it has not moved in hours, so entering
	// cannot interrupt a turn, and a person looking is the only way the
	// misread gets noticed.
	resting := sess.Status == status.Idle || m.isStale(sess) || m.isChoreRest(sess) || m.shownStatus(sess) == status.Hibernating ||
		m.backgroundTurnNews(sess) || m.isTriageWarmRest(sess)
	return resting && !m.ownedByExtension(sess.ID)
}

// triageNews is what can reopen a drained queue: a session that needs a
// person or an unseen background answer.
func (m *Model) triageNews(sess store.Session) bool {
	if m.needsPerson(sess) {
		return true
	}
	return m.backgroundTurnNews(sess) && !sess.Acked && !m.ownedByExtension(sess.ID)
}

func (m *Model) backgroundTurnNews(sess store.Session) bool {
	_, chore := m.choreRests[sess.ID]
	return sess.Status == status.Background && !chore
}

// triageLess sorts the queue into bands -- scored, walkable, the rest, muted
// -- and orders each so the rail reads as a queue rather than as a ranking.
// The rail has to read in the order the drain walks; the drain hands over the
// first row it can, so the two cannot disagree. See nextTriageInput.
//
// The operator's tier sets the order before anything else a row can be
// handed over for: status, deadline or recency. An errored row is the one
// exception: it falls back behind all live unmuted work whatever its tier, so
// a failed turn cannot displace work that can move forward. See
// triageKey.fallback.

// LastStatusAt is when the session entered the state it is in, which is
// exactly how long it has been waiting; the two fields under it only keep
// the order total, so a redraw cannot reshuffle equal rows.
func (m *Model) triageLess(a, b store.Session) bool {
	now := m.now()
	return m.triageBefore(m.triageKeyOf(a, now), m.triageKeyOf(b, now), a, b, now)
}

// triageBefore orders two rows by their keys and by the sessions they queue
// on, which for a lifted parent is the child holding its key.
//
// In the scored band a deadline still ahead comes before the score, as it
// came before the age in a strict tier: an extension setting one is saying
// the session cannot wait its turn. It orders sessions of one state only: it
// cannot jump a higher priority tier, put a finish ahead of a question, or
// lift an errored session out of its fallback. The cache warden publishes a
// deadline for every warm session, so a deadline that outranked the state
// put every session touched in the last hour ahead of every question.
func (m *Model) triageBefore(ka, kb triageKey, a, b store.Session, now time.Time) bool {
	oldest := m.triageOrder == triageOrderOldest
	if !oldest &&
		ka.deferred == kb.deferred &&
		ka.fallback == kb.fallback && ka.band == triageBandScored && kb.band == triageBandScored &&
		ka.priority == kb.priority && ka.tier == kb.tier {
		if before, differ := m.deadlineBefore(a.ID, b.ID, now); differ {
			return before
		}
	}
	if ka != kb {
		return ka.before(kb)
	}
	if oldest {
		return m.triageLessByAge(a, b)
	}
	return m.triageLessWithin(a, b, now)
}

// triageFallback is triageKey.fallback, first to last.
type triageFallback uint8

// fallbackRank is the first thing after muting that orders two rows: live
// work, errors, then the same two for rows skipped this pass, then dead rows.
// A skip outranks the error fallback for a row the drain can hand over, or
// two skipped rows would hand over to each other for ever and the drain
// would never reach an error. Being one value keeps the order transitive.
func (k triageKey) fallbackRank() uint8 {
	if k.fallback == triageFallbackDead {
		return 4
	}
	rank := uint8(k.fallback)
	if k.deferred > 0 && k.band != triageBandRest {
		rank += 2
	}
	return rank
}

const (
	triageLive triageFallback = iota
	triageFallbackErrored
	triageFallbackDead
)

// The bands of the triage order, first to last.
const (
	triageBandScored = iota
	triageBandWalkable
	triageBandRest
	triageBandMuted
)

// triageKey is everything the queue orders by before it falls back to who has
// waited longest: the band, how much the work matters, the status rank,
// and a scored session's recency. It is a value rather than comparisons in a row
// because a parent adopts the best key in its lineage, and "best" has to mean
// the same thing there as it does here.
//
// priority is the tier's rank rather than the tier itself, so an untiered
// session sorts with the mediums instead of ahead of or behind every stated
// tier at once. See priority.Rank.
type triageKey struct {
	band, priority, tier int
	deferred             int
	// fallback puts errored rows after all live unmuted work, working ones
	// included, and before dead rows, whatever the tier. It moves only the
	// rank: the drain still walks past working rows and hands an errored one
	// over when it is walkable. See fallbackRank.
	fallback triageFallback
	// hibernating is a session hibernate stopped. It sorts after every other
	// live row at rest: handing it over relaunches it. Only a row with a shell
	// still running comes later. See shellRunning.
	hibernating bool
	// shellRunning is a turn that ended with a shell or task still running. It
	// sorts after every other live row of its priority the drain can hand
	// over, hibernating ones included: the session carries on by itself when the
	// shell exits, and the resting rows wait on the operator. A row an
	// extension says needs a person is not held back by it.
	shellRunning bool
	// pastBackground is a session ranked below status.Background: working,
	// starting, hibernating or dead. It sorts under every other row of its
	// band whatever their priority. A low background row can have a turn
	// to read, so it goes ahead of an urgent working row.
	pastBackground bool
	score          float64
}

func (k triageKey) before(o triageKey) bool {
	if muted, oMuted := k.band == triageBandMuted, o.band == triageBandMuted; muted != oMuted {
		return oMuted
	}
	if kr, or := k.fallbackRank(), o.fallbackRank(); kr != or {
		return kr < or
	}
	// Among live rows, one the drain cannot hand over -- working, starting,
	// delegating -- sorts under every row it can, hibernating ones included.
	// The rail reads top down as what to do next, and a block of busy
	// sessions above the work waiting on the operator is a queue that reads
	// as if nothing were.
	if rest, oRest := k.band == triageBandRest, o.band == triageBandRest; rest != oRest {
		return oRest
	}
	// A pass deferral is the operator saying "not now", so a deferred row
	// waits behind all work not deferred, whatever its tier. Were it to hold
	// only inside its tier, two skipped urgent rows would hand over to each
	// other for ever and the drain would never reach the tiers below. For a
	// row the drain can hand over, fallbackRank has already split on it.
	if kd, od := k.deferred > 0, o.deferred > 0; kd != od {
		return od
	}
	// The operator's tier is what they said to do first, so it goes above
	// every state of the work and every kind of it. It never lifts a row the
	// drain cannot hand over: the bands above keep those out.
	if k.priority != o.priority {
		return k.priority < o.priority
	}
	if k.deferred != o.deferred {
		return k.deferred < o.deferred
	}
	if k.shellRunning != o.shellRunning {
		return !k.shellRunning
	}
	if k.hibernating != o.hibernating {
		return !k.hibernating
	}
	if k.band != o.band {
		return k.band < o.band
	}
	if k.pastBackground != o.pastBackground {
		return !k.pastBackground
	}
	if k.tier != o.tier {
		return k.tier < o.tier
	}
	return k.score > o.score
}

// triageKeyOf reads one session's key. A persistently muted session sorts
// after every unmuted row: it stays on the triage rail reading "muted", but
// the drain walks past it, so it must never order the queue.
func (m *Model) triageKeyOf(sess store.Session, now time.Time) triageKey {
	state := m.triageStateOf(sess)
	key := triageKey{
		band: triageBandRest, priority: m.tierOf(sess).Rank(),
		deferred:    slices.Index(m.triageDeferred, sess.ID) + 1,
		tier:        triageRank(state),
		hibernating: state == status.Hibernating,
	}
	key.pastBackground = key.tier > triageRank(status.Background)
	if sess.Muted {
		key.band = triageBandMuted
		return key
	}
	walkable := m.triageWalkable(sess)
	switch {
	case state == status.Errored:
		key.fallback = triageFallbackErrored
	case state == status.Dead && !walkable:
		key.fallback = triageFallbackDead
	}
	if walkable {
		key.band = triageBandWalkable
		key.shellRunning = state == status.Background && !m.extAttention[sess.ID].NeedsPerson
		if m.triageOrder == triageOrderOldest {
			key.band, key.tier, key.score = triageBandScored, 0, -triageScore(sess)
		} else if m.smartTriage {
			key.band, key.score = triageBandScored, triageScore(sess)
			key.tier = m.triageScoredRank(sess)
		}
	}
	return key
}

func (m *Model) sortTriage(sessions []store.Session) {
	m.sortTriageWithChildren(sessions, nil)
}

// sortTriageWithChildren is the queue sorted by the most urgent thing in each
// lineage. A child rides in under its parent rather than queueing on its own,
// so a parent still working while its child sits on a question would sink to
// the working tier and take the question down with it -- the one thing the
// queue must never do. The parent is lifted to its child's key instead -- in
// smart triage, to the child's recency -- and the child is drawn directly under
// it, which is where the contract wants a child that needs a person: right
// after its parent.
func (m *Model) sortTriageWithChildren(sessions []store.Session, kids map[string][]store.Session) {
	now := m.now()
	keys := make(map[string]triageKey, len(sessions))
	// A lifted parent is standing in for a child, so it queues on that
	// child's wait: ordering it by its own LastStatusAt would rank the
	// question by how long the parent has been working, which is not how
	// long anybody has been blocked.
	waited := make(map[string]store.Session, len(sessions))
	for _, sess := range sessions {
		best, holder := m.triageKeyOf(sess, now), sess
		// A muted parent stays sorted last on its own key: an unmuted child
		// riding under it must not lift it back up the queue.
		if sess.Muted {
			keys[sess.ID] = best
			waited[sess.ID] = holder
			continue
		}
		parentState := m.triageStateOf(sess)
		for _, kid := range kids[sess.ID] {
			// A question this session is going to answer itself does not
			// lift it up the queue: the lift exists so a child blocked on a
			// person is not buried under its working parent, and a child
			// blocked on its parent is not blocked on a person. See
			// parentOwns.
			if m.parentOwns(kid, now) {
				continue
			}
			// A muted child rides under its parent but never lifts it: the mute
			// is the operator setting that work aside, not a question waiting
			// on them.
			if kid.Muted {
				continue
			}
			// A finished child reports to its parent. Only a child's wait
			// for a person can lift a branch with work still in progress —
			// except a finished child holding an open review under a
			// delegating parent, whose turn is itself waiting on its
			// children: that child's result is ready for a person to read
			// in its pane while the parent is still blocked on it. A
			// finished progress child with no review behind it stays the
			// parent's informational turn, never the drain's business.
			if (parentState == status.Working || parentState == status.Starting || parentState == status.Background) &&
				m.triageStateOf(kid) != status.Waiting && !m.extAttention[kid.ID].NeedsPerson &&
				!(sess.Status == status.Delegating && kid.Status == status.Finished && m.reviewOriginOpen(kid.ID)) {
				continue
			}
			k := m.triageKeyOf(kid, now)
			// A child's new question cannot undo a skip of its parent.
			if deferred := slices.Index(m.triageDeferred, sess.ID) + 1; deferred > 0 {
				k.deferred = deferred
			}
			// A child's question can lift the branch's state, but cannot
			// undo the operator deferring the whole branch. The parent's
			// own stated tier bounds the lifted branch the same way: a
			// raised tier lifts it, a deferred tier holds it down.
			if tier := m.tierOf(sess); tier.Deferred() {
				k.priority = tier.Rank()
			} else if tier.Level() > 0 && tier.Rank() < k.priority {
				k.priority = tier.Rank()
			}
			if k.before(best) {
				best, holder = k, kid
			}
		}
		keys[sess.ID] = best
		waited[sess.ID] = holder
	}
	m.triageLineage = keys
	sort.SliceStable(sessions, func(i, j int) bool {
		a, b := sessions[i], sessions[j]
		return m.triageBefore(keys[a.ID], keys[b.ID], waited[a.ID], waited[b.ID], now)
	})
}

// triageLessWithin breaks a tie inside a tier: the session with the earliest
// deadline an extension set still ahead of it first (see
// extension.BoardHost.SetQueueDeadline), those with none after; then oldest
// first, then the two fields that only keep the order total. A deadline is
// compared against now on every rebuild, so one running out moves its row
// without waiting for anything else about it to change.
func (m *Model) triageLessWithin(a, b store.Session, now time.Time) bool {
	if before, differ := m.deadlineBefore(a.ID, b.ID, now); differ {
		return before
	}
	return m.triageLessByAge(a, b)
}

// deadlineBefore orders two sessions by their deadlines still ahead, the
// earliest first and those with none after. differ is false when the
// deadlines do not tell them apart.
func (m *Model) deadlineBefore(a, b string, now time.Time) (before, differ bool) {
	da, db := m.deadlineAhead(a, now), m.deadlineAhead(b, now)
	switch {
	case da.Equal(db):
		return false, false
	case da.IsZero():
		return false, true
	case db.IsZero():
		return true, true
	}
	return da.Before(db), true
}

// deadlineAhead is the session's deadline, zero when it has none still
// ahead.
func (m *Model) deadlineAhead(id string, now time.Time) time.Time {
	at := m.queueDeadlines[id]
	if !at.After(now) {
		return time.Time{}
	}
	return at
}

// triageLessByAge is the tie-break under the deadline: oldest first, then
// the two fields that only keep the order total.
func (m *Model) triageLessByAge(a, b store.Session) bool {
	if cmp := m.triageStatusAt(a).Compare(m.triageStatusAt(b)); cmp != 0 {
		return cmp < 0
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// Relaunching updates the stored status time. While a prewarmed session
// is still resting, keep the timestamp that put it in its place in the queue.
func (m *Model) triageStatusAt(sess store.Session) time.Time {
	if m.isTriageWarmRest(sess) {
		return m.triageWarm.launched[sess.ID].lastStatusAt
	}
	return sess.LastStatusAt
}

const (
	triageSetting      = "triage_mode"
	triageScopeSetting = "triage_scope"
	smartTriageSetting = "smart_triage"
)

// storedSmartTriage reads whether triage orders newest turn first. On is
// the default; "off" is the strict order triage had before it: every
// question first within its priority, then by state and age.
func storedSmartTriage(st *store.Store) bool {
	chosen, err := st.Setting(smartTriageSetting)
	return err != nil || chosen != "off"
}

func storedTriage(st *store.Store) bool {
	chosen, err := st.Setting(triageSetting)
	return err != nil || chosen != "off"
}

// storedTriageScope reads the group the queue was last narrowed to. An unset
// or unreadable value is the whole fleet, which is what triage drained before
// it could be scoped at all.
func storedTriageScope(st *store.Store) string {
	scope, err := st.Setting(triageScopeSetting)
	if err != nil {
		return ""
	}
	return scope
}

// cursorTriageScope is the group the cursor is standing in when triage is
// asked for: the group row itself, or the group of the session under it.
// Root and the sessions filed loose under it are not a group, so they scope
// to the whole fleet -- a cursor outside every group is asking for all of
// them, which is the only reading that leaves the fleet-wide drain
// reachable.
func (m *Model) cursorTriageScope() string {
	entry, ok := m.selectedRow()
	if !ok {
		return ""
	}
	if entry.isGroup {
		return entry.group
	}
	return entry.sess.Group
}

// inTriageScope reports whether a group is inside the subtree triage was
// narrowed to. Subgroups come along with their parent: the scope is a
// subtree, not one level of it. An empty scope holds everything.
func (m *Model) inTriageScope(group string) bool {
	return m.triageScope == "" || inGroupSubtree(group, m.triageScope)
}

// persistTriage writes the mode from a command rather than from the key
// handler.
//
// The store keeps one connection, and a poll pass occupies it for as long as
// its own reads and writes take -- seconds, on a board this size. A write made
// on the event loop waits behind that, and the operator feels it as the key
// they pressed doing nothing: pressing "i" took most of a second.
//
// The mode is already flipped in the model by the time this runs, so the rail
// redraws immediately and the setting catches up. Losing the write is a
// setting that does not survive a restart, which is worth far less than a
// responsive key; the error still reaches the bar, and now actually stays
// there, since the old path set errBar.text and the caller cleared it on the
// next line.
func (m *Model) persistTriage() tea.Cmd {
	value := "off"
	if m.triage {
		value = "on"
	}
	scope := m.triageScope
	// The scope is written first because it is only ever read through the
	// mode: a pair half-written by a failure leaves the group the queue
	// would have been narrowed to, under a mode that has not turned on yet.
	// The other order restores triage against whichever group the last
	// drain used.
	return m.deferStoreWrite(func(st *store.Store) error {
		if err := st.SetSetting(triageScopeSetting, scope); err != nil {
			return err
		}
		return st.SetSetting(triageSetting, value)
	})
}

// toggleTriage flips the status-ordered queue, keeping the preview tied to
// the row the cursor lands on the way the other list toggles do.
func (m *Model) toggleTriage() tea.Cmd {
	previousKey, fromGroup := "", false
	if entry, ok := m.selectedRow(); ok {
		previousKey, fromGroup = rowKey(entry), entry.isGroup
	}
	scope := m.cursorTriageScope()
	m.clearSearch()
	m.triage = !m.triage
	// Toggling starts a fresh pass either way: turning the queue on asks
	// for all of it from the top, and turning it off ends the drain the
	// resume flag was keeping open.
	m.triageResume = false
	m.triageStartupEnter = false
	if m.triage {
		// The queue is the group the cursor was in, read before the rebuild
		// flattens the groups away and takes the row that named it with
		// them. A drain is walked from inside one group far more often than
		// across the whole board, and a queue that hands over sessions from
		// work the operator is not doing is one they have to skip past.
		m.triageScope = scope
		// Turning triage on is asking for that whole queue, from the top.
		// Marks left by an earlier drain would hide rows from a user who
		// has just said they want to see everything that needs them.
		m.clearMutes()
	} else {
		m.triageScope = ""
	}
	persist := m.persistTriage()
	m.errBar.text = ""
	m.rebuildRows()
	if m.triage {
		// Asking for the queue is asking for the work at the head of it, so
		// the drain opens inside that session rather than on a list the
		// operator then has to press enter on.
		if enter := m.enterTriageHead(); enter != nil {
			return tea.Batch(persist, enter)
		}
		// If the initial poll is still running, retry the empty drain with
		// live statuses when the snapshot arrives.
		m.triageStartupEnter = m.statusesAsOf.IsZero()
	}
	if m.triage && fromGroup {
		// The row that named the scope was a group row, and triage has
		// just flattened it away, so there is nothing for the cursor to be
		// restored onto and the index it kept indexes a tree that is gone.
		// The head of the queue is what the operator asked the group for,
		// found by scanning rather than assumed to be row zero, so this
		// keeps working whatever the queue comes to put above its first
		// session.
		for i, row := range m.rows {
			if row.entersAs() {
				m.cursor = i
				break
			}
		}
	}
	return tea.Batch(persist, m.afterListFilter(previousKey))
}

// reviewsTurn is nextTriageInput naming a review rather than a row.
const reviewsTurn = -1

// triageHandable is whether a drain could hand a row over at all, whatever
// pass is asking.
func (m *Model) triageHandable(row treeRow, leftID string, tried map[string]bool) bool {
	if !row.entersAs() || row.sess.ID == leftID || tried[row.sess.ID] || row.sess.Archived {
		return false
	}
	// A persistently muted session is off the operator's queue until they say
	// otherwise; a drain never hands it over.
	if row.sess.Muted {
		return false
	}
	if isSubagent(row.sess) {
		if parent, ok := m.sessionByID(row.sess.ParentID); ok && !parent.Archived && parent.Status != status.Dead {
			// A live parent takes its children's results. A dialog needs a
			// direct handoff if relays are off, or if the parent is sitting
			// out the drain and the dialog is still waiting on a person.
			// One the parent has put to the operator is answered on the
			// parent's row instead; see heldask.go.
			directDialog := row.sess.Status == status.Waiting && !m.parentHolds(row.sess, m.now()) &&
				(!m.cfg.Delivery.RelaysChildDialogs() ||
					parent.Status == status.Delegating && !m.parentOwns(row.sess, m.now()))
			// A finished child of a delegating parent is the result the
			// parent is blocked waiting for. Its pane sits at a prompt, so
			// handing it over directly cannot interrupt a turn; without
			// this the branch has no handable row at all until the parent
			// takes the result in and finishes its own turn.
			directFinished := row.sess.Status == status.Finished && parent.Status == status.Delegating && m.reviewOriginOpen(row.sess.ID)
			if !directDialog && !directFinished {
				return false
			}
		}
	}
	// A muted session is one this drain has already handed over. It still
	// requires input on paper -- answering a question does not clear the
	// status until the poller sees the pane change -- so without this the
	// advance walks back up the queue it just came down. An idle session
	// stays idle after a handover too, so the same mark is what moves the
	// walk past it. See mute.go.
	if m.isMuted(row.sess) {
		return false
	}
	// A submission in flight is one this drain has just answered. It still
	// reads waiting, finished or idle on paper -- the answer counts once the
	// agent is seen to have taken it, which is what the landing waits for --
	// so without this the advance walks back into the session it just came
	// from. The walk keeps going past it the way it walks past a muted row,
	// whatever its mark. A refused or timed-out answer lapses the skip with
	// the landing; a seen one holds it until a poll listed after the landing
	// shows the turn it started, since until then the row still reads the
	// state the answer moved it on from. See landing.go and answerSettled.
	if _, pending := m.landings[row.sess.ID]; pending {
		return false
	}
	if _, settling := m.settling[row.sess.ID]; settling {
		return false
	}
	// A pane that will not act on input cannot be answered, so handing it
	// over is handing the operator a session they can only look at -- and it
	// reads "waiting" for as long as it is wedged, so the drain would return
	// to it every pass. The mark lapses the moment the pane paints anything.
	// See deaf.go.
	return !m.isDeaf(row.sess)
}

// isSubagent is a session spawned under another one. A helper whose role
// keeps it on screen is not: it is there for the operator rather than for
// its parent, so the drain hands it over like a top-level session.
func isSubagent(sess store.Session) bool {
	return sess.ParentID != "" && !sessionhooks.Role(sess.Role).OnScreen
}

// triagePickupCmd re-enters a drained queue once the operator is back on
// the list and a later poll brought a new session needing a person. Work
// that reaches waiting or finished while the first pass is walked joins
// the same queue where the rail sorts it, rather than stranding the
// operator on the list.
//
// It fires only for work needing a person: a new review ask, a question or a
// finished turn. A newly idle session can wait for the next explicit pass.
// With nothing to pick up the drain stays open, so a later arrival is picked up.
//
// Not while the operator is reading history either: the list draws the
// selected session's pane and conversation beside it, and a permission prompt
// in another session is no more a reason to take a scrolled-back preview away
// than a keystroke is. See readingHistory.
func (m *Model) triagePickupCmd() tea.Cmd {
	if !m.triageResume || !m.triage || !m.clearedYields() || m.reviewPageOpen() || m.readingHistory() {
		return nil
	}
	if m.reviewTriageReady() {
		return m.enterTriageHead()
	}
	for _, row := range m.rows {
		if m.triagePickupReady(row) {
			return m.enterTriageHead()
		}
	}
	// A drained queue keeps its group on the rail, so work that becomes
	// ready elsewhere is absent from m.rows until the drain widens.
	if m.triageScope != "" {
		for _, sess := range m.searchedListedSessions() {
			if !m.inTriageScope(sess.Group) && !m.groupEffectivelyArchived(sess.Group) &&
				m.triagePickupReady(treeRow{sess: sess}) {
				return m.enterTriageHead()
			}
		}
	}
	return nil
}

func (m *Model) triagePickupReady(row treeRow) bool {
	return m.triageHandable(row, "", nil) && m.triageNews(row.sess) &&
		m.triageWalkable(row.sess) && m.inTriageRotation(row.sess)
}

// enterTriageHead starts the queue at its head: the session that has been
// waiting longest and this pass has not already silenced.
//
// It is what a kill asks for, and what turning triage on asks for. Neither is
// a handover from a session the operator has just answered, so neither has a
// place in the queue to carry on from -- a killed row is gone, and a queue
// just switched on has never been walked. Advancing with no session left
// behind scans from the top, which is that head.
func (m *Model) enterTriageHead() tea.Cmd {
	cmd := m.advanceTriage("")
	m.triageResume = m.triage && cmd == nil
	return cmd
}

func (m *Model) advanceTriageFromSelection() tea.Cmd {
	if sess, ok := m.selected(); ok {
		m.deferTriageSession(sess.ID)
		return m.advanceTriage(sess.ID)
	}
	return m.advanceTriage("")
}

// advanceTriage hands over the next session or the Reviews tab. A nil command
// means there was no handover. Inbox Zero also requires a clear board.
//
// A scoped queue that has run dry widens rather than stopping: the scope is
// where the drain starts, not a promise that nothing else needs the operator,
// and stranding them on the list while sessions elsewhere wait is the drain
// giving up early. It widens one level at a time so the next handover is the
// nearest related work, up to the whole board, and only a board with nothing
// to hand over ends the drain.
func (m *Model) advanceTriage(leftID string) tea.Cmd {
	m.replies.hold = nil
	m.triageResume = false
	if cmd := m.advanceTriageInScope(leftID); cmd != nil || !m.triage {
		return cmd
	}
	if m.triageScope != "" {
		drained := m.triageScope
		for m.triageScope != "" {
			m.triageScope = parentGroup(m.triageScope)
			m.rebuildRows()
			if cmd := m.advanceTriageInScope(leftID); cmd != nil {
				widened := "the whole board"
				if m.triageScope != "" {
					widened = m.triageScope
				}
				m.reportDone(drained + " drained — triaging " + widened)
				return tea.Batch(m.persistTriage(), cmd)
			}
		}
		// Keep the operator's queue selected after searching outside it.
		m.triageScope = drained
		m.rebuildRows()
	}
	// A restored board keeps its selected tab. An explicit drain stays open
	// for work arriving after the last handover.
	m.triageResume = !m.triageStartupEnter
	if m.mode != modeCleared {
		m.openCleared()
	}
	return nil
}

// advanceTriageInScope is advanceTriage confined to the current scope.
func (m *Model) advanceTriageInScope(leftID string) tea.Cmd {
	tried := map[string]bool{}
	var heldUntil time.Time
	// finishHeld is the rows passed over for their finish check (see
	// finishwindow.go), and sessions the session rows walked so far: only the
	// window the check reads first is held. bypass is the walk handing a held
	// row over anyway, when the drain cannot wait.
	var finishHeld []string
	sessions, bypass := 0, false
	for {
		step, ok := m.nextTriageStep(leftID, tried)
		if !ok {
			if !heldUntil.IsZero() && m.clearedYields() {
				// Start the check now rather than on the next poll pass.
				return tea.Batch(m.waitForReplyHandoff(leftID, heldUntil), m.checkFinishedWithJev())
			}
			// The drain cannot wait here, so a row held for its check is
			// handed over now rather than leaving the operator at inbox zero.
			if len(finishHeld) > 0 && !bypass {
				bypass = true
				for _, id := range finishHeld {
					delete(tried, id)
				}
				finishHeld, heldUntil = nil, time.Time{}
				continue
			}
			return nil
		}
		tried[step.triedKey(m)] = true
		index := step.row
		if step.isReview() {
			if handed, open := m.handOverReviews(step.review); handed {
				if open != nil {
					return open
				}
				// Callers use nil to mark the drain exhausted.
				return func() tea.Msg { return nil }
			}
			continue
		}
		next := m.rows[index].sess
		sessions++
		if !m.triageHasHeadPane(index) {
			if until := m.replyHoldUntil(next, m.now()); !until.IsZero() {
				if heldUntil.IsZero() || until.Before(heldUntil) {
					heldUntil = until
				}
				continue
			}
			if until := m.finishPromptHoldUntil(next, m.now()); !until.IsZero() {
				if heldUntil.IsZero() || until.Before(heldUntil) {
					heldUntil = until
				}
				continue
			}
			if !bypass && sessions <= triageWarmAhead {
				if until := m.finishHoldUntil(next, m.now(), true); !until.IsZero() {
					finishHeld = append(finishHeld, next.ID)
					if heldUntil.IsZero() || until.Before(heldUntil) {
						heldUntil = until
					}
					continue
				}
			}
		}
		m.reviewsTab = false
		m.reviewHandedKey = ""
		m.cursor = index
		m.clearPreviewState()
		m.previewGen++
		// A session with a page over it is answered from the page.
		if m.headPaneTriage(index) {
			return m.schedulePreview()
		}
		// Entering forgets the warm, so read it first.
		warmedAt := m.triageWarm.launched[next.ID].launchedAt
		_, cmd := m.focusSelected()
		if m.relaunching[next.ID] {
			// A hibernated head is waking, and focus goes in once its pane
			// is up. The drain waits on it rather than walking past it.
			m.noteReplyHandover()
			return cmd
		}
		if m.mode == modeFocus {
			m.noteReplyHandover()
			// A pane triage warmed less than the hold's limit ago can still
			// be reprinting its conversation, so it gets the placeholder a
			// wake on focus gets rather than the reprint.
			if !warmedAt.IsZero() && time.Since(warmedAt) < wakeHoldLimit {
				return tea.Batch(m.startWakeHold(next, false), cmd)
			}
			// The frame goes first and everything focusSelected queued --
			// the resize, the pane-state read, the conversation read -- waits
			// for it. Run side by side they compete for the same tmux server
			// and the same CPU, and on a loaded box that put the frame the
			// operator is waiting on behind work nobody is looking at yet.
			return tea.Sequence(m.handoverPreviewCmd(next, m.previewGen), cmd)
		}
	}
}

// moveOnFromClosedFocus is what a focused session exiting under the operator
// leads to. The rebuild keeps the cursor on the row it was on, and in triage
// a dead row sorts to the foot of the queue, so left alone the cursor chases
// the closed session down the rail and the drain stops there. A pane that
// has gone is the operator done with it as surely as an archive is, so the
// walk carries on from the head of the queue, as it does after one. See
// enterTriageHead.
//
// With nothing left to hand over the cursor still leaves the dead row for
// the head of the queue.
func (m *Model) moveOnFromClosedFocus() tea.Cmd {
	if m.advancesOnLeave() {
		if next := m.enterTriageHead(); next != nil {
			return next
		}
	}
	if !m.triage {
		return nil
	}
	for i, row := range m.rows {
		if row.entersAs() && row.sess.Status != status.Dead {
			m.cursor = i
			m.clearPreviewState()
			m.previewGen++
			return tea.Batch(m.schedulePreview(), m.readConversation())
		}
	}
	return nil
}
