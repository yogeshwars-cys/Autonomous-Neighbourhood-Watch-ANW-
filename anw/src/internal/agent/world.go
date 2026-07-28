package agent

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── Milestone 8, Phase 1: the local knowledge graph (Objective 10) ───
//
// Objective 10 asks three questions. This file answers all three in one
// data structure:
//
//	"How should an agent represent its environment?"
//	    As a bounded set of Fact triples — Subject --Relation--> Object.
//	    Not a merged or synced view: every agent's WorldModel is built
//	    only from what has personally reached it, the same "no two
//	    agents' pictures are guaranteed to agree" honesty NetworkPicture
//	    (agent.go) already established for events.
//
//	"What relationships matter?"
//	    Three, deliberately — see Relation below.
//
//	"How can incomplete knowledge be represented?"
//	    By open-world construction. The absence of a fact means UNKNOWN,
//	    never false. Every fact that does exist carries a Confidence that
//	    decays without reconfirmation, a Source (observed / gossiped /
//	    inferred), and a Hops count measuring distance from something
//	    this agent actually witnessed. Nothing is ever asserted as
//	    permanent or certain.
//
// This is the third of four tiers, each a strictly larger commitment of
// storage and trust than the one above it:
//
//	State                  — self, every tick                     (M1)
//	Neighbor + Affordances — one direct peer, every heartbeat     (M2/M8 Phase 0)
//	WorldModel (Fact)      — multi-hop, every cooperation cycle   (M8 Phase 1)
//	Advisory               — reads tiers 2-3 in cost order        (M8 Phase 2)
//
// Nothing in a cheaper tier ever blocks on a more expensive one being
// available: an agent with Communicator == nil still has State, and one
// with World == nil still has Affordances.

// EntityID names something the graph can hold a belief about. A peer ID
// today; kept distinct from a bare string so a future entity kind (a
// sensor, a subnet) doesn't force an API change on every call site
// later.
type EntityID string

// Relation is the closed vocabulary of relationships this codebase has
// a defined meaning for — the same choice EventType (event.go) made
// over a free-text label, for the same two reasons: inference.go's
// rules can pattern-match exhaustively instead of string-matching, and
// a Fact can never claim a relationship nobody defined.
type Relation int

const (
	// RelReachableVia is the infrastructure-model deliverable: topology.
	// (A, ReachableVia, B) means "A can, as far as this agent's evidence
	// goes, get to B."
	RelReachableVia Relation = iota

	// RelTrusts is a live structural mirror of TrustTable
	// (cooperation.go), so trust becomes queryable alongside everything
	// else instead of living in a parallel, differently-shaped
	// structure. Note the merge semantics below: this relation
	// OVERWRITES rather than accumulates.
	RelTrusts

	// RelSameSegment is a behavioral-correlation hint: "these two keep
	// lighting up together." It says exactly as much as the evidence
	// supports and no more — see inference.go for why the tempting
	// fourth relation, RelCausedBy, was deliberately cut.
	RelSameSegment
)

// String uses the same snake_case spelling as EventType.String() —
// one name per concept across the whole codebase.
func (r Relation) String() string {
	switch r {
	case RelReachableVia:
		return "reachable_via"
	case RelTrusts:
		return "trusts"
	case RelSameSegment:
		return "same_segment"
	default:
		return "unknown"
	}
}

// accumulates reports whether repeated assertion of this relation
// strengthens a belief (true) or replaces a current value (false).
//
// This is the single place decision 2 of the design lives, rather than
// a switch repeated inside Assert: ReachableVia and SameSegment
// represent belief that something is TRUE, strengthened by repeated
// evidence — a single weak resighting must never erase a
// well-established fact. RelTrusts is not accumulated evidence toward a
// fixed truth; it is a continuously-adjusted current value that
// legitimately goes both up AND down, and applying the accumulate rule
// to it would mean trust could rise but never fall inside the graph,
// silently disagreeing with the TrustTable it exists to mirror.
func (r Relation) accumulates() bool {
	return r != RelTrusts
}

// FactSource records HOW this agent came to believe something — the
// provenance half of "incomplete knowledge."
type FactSource int

const (
	// SourceObserved — this agent witnessed it directly. The strongest
	// evidence available, because it happened over the real socket.
	SourceObserved FactSource = iota

	// SourceInferred — derived by inference.go from other facts. Weakest
	// on purpose: a conclusion is never better evidence than the
	// premises it was drawn from.
	SourceInferred

	// SourceGossiped — a peer claimed it. Stronger than an inference
	// (somebody actually asserted it) but weaker than an observation
	// (nobody here checked). A malicious peer can still gossip a false
	// claim; this ordering narrows but does not close that gap, which
	// remains the same honestly-named trust gap Milestones 3 and 6
	// already flagged.
	SourceGossiped
)

func (s FactSource) String() string {
	switch s {
	case SourceObserved:
		return "observed"
	case SourceInferred:
		return "inferred"
	case SourceGossiped:
		return "gossiped"
	default:
		return "unknown"
	}
}

// weight ranks provenance for the accumulate merge: Observed >
// Gossiped > Inferred. Deliberately NOT the declaration order of the
// constants — the enum is ordered so SourceObserved is the zero value
// (an unset Source defaults to the honest "I saw this" only when the
// caller genuinely did), while the ranking here reflects evidential
// strength.
func (s FactSource) weight() int {
	switch s {
	case SourceObserved:
		return 2
	case SourceGossiped:
		return 1
	default:
		return 0
	}
}

// Fact is one triple plus everything needed to judge how much it is
// worth. Returned BY VALUE from every query, so a caller can never
// mutate the graph by holding onto a result.
type Fact struct {
	Subject, Object EntityID
	Relation        Relation

	// Confidence is the current strength of this belief, already
	// decayed to the last time WorldModel.Decay ran. Never 1.0 for
	// anything inferred — see hopDecay in inference.go.
	Confidence float64

	Source FactSource

	// Hops is how far this is from something this agent personally
	// witnessed. 0 means "no intermediary" — either a direct
	// observation, or a claim made by a peer this agent heard from
	// directly. Every inference step adds one.
	Hops int

	Asserted      time.Time
	LastConfirmed time.Time

	// lastDecay is when Decay last folded elapsed time into Confidence.
	// Unexported and tracked per fact rather than per graph because
	// facts are reconfirmed at different moments; a single graph-wide
	// timestamp would double-count decay for anything refreshed in
	// between. Copies of a Fact carry it harmlessly.
	lastDecay time.Time
}

// Age reports how long since this fact was last confirmed by fresh
// evidence — the explainability counterpart to Confidence, answering
// "how stale is this belief" rather than "how strong."
func (f Fact) Age(now time.Time) time.Duration {
	return now.Sub(f.LastConfirmed)
}

// String is the one-line, human-readable rendering used by Summary and
// the advisory explanations — the README's explainability principle
// applied to a graph edge.
func (f Fact) String() string {
	return fmt.Sprintf("%s --%s--> %s (conf=%.2f, %s, hops=%d)",
		f.Subject, f.Relation, f.Object, f.Confidence, f.Source, f.Hops)
}

// ── Tuning constants ────────────────────────────────────────────────

const (
	// factCapacityPerEntity bounds how many facts any single subject
	// may hold. This is what makes inferTransitiveReachability's cost a
	// CONSTANT (at most 12² = 144 candidate joins per entity checked)
	// rather than a function of network size.
	factCapacityPerEntity = 12

	// worldEntityCapacity bounds how many distinct subjects the graph
	// tracks at once, capping total storage at
	// worldEntityCapacity*factCapacityPerEntity = 768 facts however
	// large the network gets. Decay already evicts facts that go stale,
	// but decay alone only bounds the graph in the steady state — a
	// network churning through peer IDs faster than factHalfLife would
	// still grow without this. 64 is comfortably above the peer counts
	// the large-scale cooperation tests exercise, so the cap is a
	// backstop rather than something a normal run ever reaches.
	worldEntityCapacity = 64

	// factHalfLife is how long an unreconfirmed belief takes to lose
	// half its confidence. Matches importanceHalfLife
	// (episodic_memory.go) — a fact and a memory going stale at the
	// same rate is a deliberate consistency, not a coincidence.
	factHalfLife = 45 * time.Second

	// factForgetThreshold is the confidence below which a fact stops
	// being worth storing at all. Matches minTrust's (cooperation.go)
	// "not worth tracking below this" floor.
	factForgetThreshold = 0.05
)

// factKey identifies a triple. Confidence, source, hops and timestamps
// are deliberately NOT part of the key: re-asserting the same triple
// with new evidence must find and merge with the existing entry, which
// is the entire point of decision 2's two merge semantics.
type factKey struct {
	object   EntityID
	relation Relation
}

// WorldModel is one agent's private knowledge graph. Never merged,
// never synced, never voted on — see the "What this does NOT do" notes
// in docs/milestone-8-design.md.
//
// Facts are indexed by subject so that per-entity capacity is
// enforceable in O(1) and so Query — the hot path Advisory walks every
// cooperation cycle — never scans the whole graph.
type WorldModel struct {
	mu    sync.RWMutex
	self  EntityID
	facts map[EntityID]map[factKey]*Fact

	// corr is the correlation tracker whose sightings feed
	// inferSameSegment. Owned by the WorldModel rather than the Agent
	// because it exists only to populate this graph, and nothing else
	// reads it.
	corr *CorrelationTracker
}

// NewWorldModel builds an empty graph belonging to self. self is
// remembered because a great deal of the graph's meaning is anchored to
// it — "reachable" almost always means "reachable BY ME" — and because
// the entity-eviction policy must never evict the agent itself.
func NewWorldModel(self EntityID) *WorldModel {
	return &WorldModel{
		self:  self,
		facts: make(map[EntityID]map[factKey]*Fact),
		corr:  NewCorrelationTracker(),
	}
}

// Self returns the entity this graph is anchored to.
func (w *WorldModel) Self() EntityID { return w.self }

// Correlation exposes the tracker so the agent loop can record
// sightings (see Agent.receiveHeartbeat). Read-only in spirit: nothing
// outside this package's own inference should be reaching in here.
func (w *WorldModel) Correlation() *CorrelationTracker { return w.corr }

// Assert folds one fact into the graph, applying whichever merge
// semantics the relation calls for (Relation.accumulates). now is
// passed explicitly rather than read from the clock so the whole graph
// stays testable without sleeping, matching TrustTable.DecayStale and
// EpisodicMemory.Prune.
//
// Returns true if the graph actually changed. A false return is a
// normal outcome, not an error: it means the new evidence was weaker
// than what is already known and the graph was right to keep what it
// had.
func (w *WorldModel) Assert(f Fact, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.assertLocked(f, now)
}

func (w *WorldModel) assertLocked(f Fact, now time.Time) bool {
	// A self-referential edge is never informative — "I can reach
	// myself" and "I trust myself" are tautologies, and letting them in
	// would waste per-entity capacity that real peers need.
	if f.Subject == "" || f.Object == "" || f.Subject == f.Object {
		return false
	}
	if f.Confidence < factForgetThreshold {
		return false // not worth storing even as a brand-new belief
	}
	f.Confidence = clamp(f.Confidence, 0, 1)
	if f.Hops < 0 {
		f.Hops = 0
	}
	f.LastConfirmed = now
	f.lastDecay = now
	if f.Asserted.IsZero() {
		f.Asserted = now
	}

	key := factKey{object: f.Object, relation: f.Relation}

	bucket, ok := w.facts[f.Subject]
	if !ok {
		if !w.makeRoomForEntityLocked() {
			return false // graph full of stronger entities; drop this one
		}
		bucket = make(map[factKey]*Fact, factCapacityPerEntity)
		w.facts[f.Subject] = bucket
	}

	if existing, ok := bucket[key]; ok {
		return mergeFact(existing, f)
	}

	if len(bucket) >= factCapacityPerEntity && !evictWeakest(bucket, f.Confidence) {
		return false // every fact already held about this subject is stronger
	}
	stored := f
	bucket[key] = &stored
	return true
}

// mergeFact applies decision 2 in place and reports whether anything
// changed.
func mergeFact(existing *Fact, incoming Fact) bool {
	// Reconfirmation is itself information even when no field moves: a
	// fact re-witnessed right now is not as stale as the same fact
	// witnessed a minute ago, and Decay reads LastConfirmed/lastDecay to
	// work out how much confidence to take away next cycle.
	existing.LastConfirmed = incoming.LastConfirmed
	existing.lastDecay = incoming.lastDecay

	if !incoming.Relation.accumulates() {
		// Overwrite semantics: the incoming value IS the current truth,
		// downward moves included. Asserted is kept so the graph can
		// still say how long it has held an opinion about this pair.
		changed := existing.Confidence != incoming.Confidence ||
			existing.Source != incoming.Source ||
			existing.Hops != incoming.Hops
		existing.Confidence = incoming.Confidence
		existing.Source = incoming.Source
		existing.Hops = incoming.Hops
		return changed
	}

	// Accumulate semantics: strengthen, never weaken.
	changed := false
	if incoming.Confidence > existing.Confidence {
		existing.Confidence = incoming.Confidence
		changed = true
	}
	// A newly-discovered SHORTER path is better evidence than a longer
	// one, so Hops takes the min.
	if incoming.Hops < existing.Hops {
		existing.Hops = incoming.Hops
		changed = true
	}
	if incoming.Source.weight() > existing.Source.weight() {
		existing.Source = incoming.Source
		changed = true
	}
	return changed
}

// evictWeakest makes room in a full bucket for a fact of confidence
// incoming, returning false if everything already stored is stronger.
// Ties break toward evicting the LEAST recently confirmed, so a bucket
// churning between equally-confident facts still favors fresh evidence.
func evictWeakest(bucket map[factKey]*Fact, incoming float64) bool {
	var weakestKey factKey
	var weakest *Fact
	for k, f := range bucket {
		if weakest == nil ||
			f.Confidence < weakest.Confidence ||
			(f.Confidence == weakest.Confidence && f.LastConfirmed.Before(weakest.LastConfirmed)) {
			weakestKey, weakest = k, f
		}
	}
	if weakest == nil || weakest.Confidence >= incoming {
		return false
	}
	delete(bucket, weakestKey)
	return true
}

// makeRoomForEntityLocked enforces worldEntityCapacity, evicting the
// subject this agent holds the least total confidence about. The agent
// itself is never a candidate: the self-anchored facts are the ones
// every query and both inference rules start from, so dropping them
// would blind the graph to protect its memory bound.
func (w *WorldModel) makeRoomForEntityLocked() bool {
	if len(w.facts) < worldEntityCapacity {
		return true
	}
	var victim EntityID
	weakest := math.Inf(1)
	for id, bucket := range w.facts {
		if id == w.self {
			continue
		}
		total := 0.0
		for _, f := range bucket {
			total += f.Confidence
		}
		if total < weakest {
			victim, weakest = id, total
		}
	}
	if victim == "" {
		return false
	}
	delete(w.facts, victim)
	return true
}

// Query returns every fact this agent holds with the given subject and
// relation, strongest first. Bounded by factCapacityPerEntity — this is
// the "one bounded WorldModel.Query" the Advisory ladder is allowed to
// make, and it is bounded regardless of how large the network is.
//
// An empty result means UNKNOWN, never "no such relationship exists."
func (w *WorldModel) Query(subject EntityID, rel Relation) []Fact {
	w.mu.RLock()
	defer w.mu.RUnlock()

	var out []Fact
	for _, f := range w.facts[subject] {
		if f.Relation == rel {
			out = append(out, *f)
		}
	}
	sortFacts(out)
	return out
}

// Get returns one specific triple if this agent holds it. The second
// return is false for "I have no belief about this," which is
// deliberately NOT the same as holding a low-confidence belief.
func (w *WorldModel) Get(subject, object EntityID, rel Relation) (Fact, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	f, ok := w.facts[subject][factKey{object: object, relation: rel}]
	if !ok {
		return Fact{}, false
	}
	return *f, true
}

// Facts returns every fact in the graph, strongest first. For tests,
// logging and NetworkPicture — not something the reasoning path should
// call, since it is the one operation here whose cost DOES scale with
// how much the agent knows.
func (w *WorldModel) Facts() []Fact {
	w.mu.RLock()
	defer w.mu.RUnlock()

	out := make([]Fact, 0, len(w.facts)*2)
	for _, bucket := range w.facts {
		for _, f := range bucket {
			out = append(out, *f)
		}
	}
	sortFacts(out)
	return out
}

// Len is the total number of facts held.
func (w *WorldModel) Len() int {
	w.mu.RLock()
	defer w.mu.RUnlock()
	n := 0
	for _, bucket := range w.facts {
		n += len(bucket)
	}
	return n
}

// Forget withdraws one triple. This is NOT an assertion that the
// relationship is false — under open-world construction, removing a
// fact returns the agent to "I don't know," which is exactly the right
// state after direct evidence for something expires (a peer going
// stale, say). Nothing here ever records a negative belief.
func (w *WorldModel) Forget(subject, object EntityID, rel Relation) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	bucket, ok := w.facts[subject]
	if !ok {
		return false
	}
	key := factKey{object: object, relation: rel}
	if _, ok := bucket[key]; !ok {
		return false
	}
	delete(bucket, key)
	if len(bucket) == 0 {
		delete(w.facts, subject)
	}
	return true
}

// Decay relaxes every fact's confidence by elapsed time and drops
// whatever falls below factForgetThreshold — the graph's answer to "a
// belief nobody has reconfirmed should not stay as strong as one that
// was witnessed a moment ago."
//
// Mutating rather than computed-on-read, matching TrustTable.DecayStale
// exactly: one exponential per fact, no allocation, called once per
// cooperation cycle. Per-fact lastDecay means a fact reconfirmed between
// two Decay calls is never charged for the time before its
// reconfirmation.
//
// Returns how many facts were forgotten.
func (w *WorldModel) Decay(now time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()

	forgotten := 0
	for id, bucket := range w.facts {
		for key, f := range bucket {
			age := now.Sub(f.lastDecay)
			if age > 0 {
				f.Confidence *= math.Exp(-float64(age) / float64(factHalfLife) * math.Ln2)
				f.lastDecay = now
			}
			if f.Confidence < factForgetThreshold {
				delete(bucket, key)
				forgotten++
			}
		}
		if len(bucket) == 0 {
			delete(w.facts, id)
		}
	}
	return forgotten
}

// sortFacts imposes a total order: strongest first, then fewest hops,
// then alphabetically. Determinism matters here for the same reason it
// matters in PatternLibrary.Match — an explanation that changes between
// two identical runs because a map iterated differently is not an
// explanation.
func sortFacts(fs []Fact) {
	sort.Slice(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.Confidence != b.Confidence {
			return a.Confidence > b.Confidence
		}
		if a.Hops != b.Hops {
			return a.Hops < b.Hops
		}
		if a.Subject != b.Subject {
			return a.Subject < b.Subject
		}
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		return a.Object < b.Object
	})
}

// factObjectIn reports whether any fact in fs points at id. The one
// helper the Advisory ladder (advisory.go) needs, kept here next to
// Query since the two are always used together.
func factObjectIn(fs []Fact, id EntityID) bool {
	for _, f := range fs {
		if f.Object == id {
			return true
		}
	}
	return false
}

// Summary renders the graph as a few human-readable lines, grouped by
// relation — the same role NetworkPicture plays for events. Deliberately
// says "no facts yet" rather than printing nothing, so an empty graph is
// distinguishable from a graph that was never consulted.
func (w *WorldModel) Summary(now time.Time) string {
	facts := w.Facts()

	var b strings.Builder
	fmt.Fprintf(&b, "WORLD MODEL (%s): %d fact(s)", w.self, len(facts))
	if len(facts) == 0 {
		b.WriteString("\n  no facts yet (open world: nothing known is not the same as nothing there)")
		return b.String()
	}

	for _, rel := range []Relation{RelReachableVia, RelTrusts, RelSameSegment} {
		var group []Fact
		for _, f := range facts {
			if f.Relation == rel {
				group = append(group, f)
			}
		}
		if len(group) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n  %s:", rel)
		for _, f := range group {
			fmt.Fprintf(&b, "\n    %s --> %s (conf=%.2f, %s, hops=%d, confirmed %s ago)",
				f.Subject, f.Object, f.Confidence, f.Source, f.Hops,
				f.Age(now).Round(time.Second))
		}
	}
	return b.String()
}
