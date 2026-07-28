package agent

import (
	"sort"
	"sync"
	"time"
)

// ── Milestone 8: correlation tracking — the stigmergic mechanism ─────
//
// Worth being precise about which part of this codebase is actually
// stigmergic, because it is easy to mislabel.
//
// TrustTable is NOT. It is bilateral and private: A's belief about B,
// never readable by anyone but A, never written anywhere B or C could
// sense it. That is reputation, not stigmergy.
//
// CorrelationTracker IS. Stigmergy is an agent leaving a trace for an
// unspecified future reader — sensed rather than addressed. Every agent
// here already broadcasts Status for Milestone 2's original reason
// (telling a direct peer its conclusion). This tracker reads the TIMING
// of those broadcasts for a purpose the sender never intended and the
// receiver never announces back. No new message type, no new intent, no
// shared board to write to — a trace read off traffic that already
// exists for something else.
//
// That distinction is also why the rejected "shared pheromone board"
// alternative stayed rejected: any environment-mediated signal that
// ISN'T read off traffic already flowing for another reason needs a
// place to write it, and a place every agent can read from is a central
// store by another name — exactly what the README rules out.
//
// What comes out of this file is deliberately modest: "these two keep
// lighting up together." Not "one caused the other." See inference.go's
// note on the RelCausedBy relation that was cut.

const (
	// correlationWindow is how close in time two peers' alerts must be
	// to count as co-occurring. 5s is a few heartbeat intervals — long
	// enough that two genuinely-related peers on independent timers
	// still land in the same window, short enough that two unrelated
	// peers alerting minutes apart never do.
	correlationWindow = 5 * time.Second

	// sightingBufferSize caps how many recent sightings are retained.
	// Sightings older than correlationWindow are dropped anyway; this is
	// the belt-and-braces bound for a burst of alerts arriving faster
	// than the window expires.
	sightingBufferSize = 100

	// correlationMinSamples is how many times BOTH peers of a pair must
	// have lit up before their co-occurrence rate is trusted at all.
	// Mirrors familiarityMinN (long_term_memory.go) for the same reason:
	// below a handful of samples there is no statistical basis for
	// "these go together," only coincidence.
	correlationMinSamples = 5

	// correlationConfidenceFloor is the co-occurrence rate a pair must
	// clear before SameSegment is asserted. Deliberately closer to
	// alertThreshold (0.70) than to watchThreshold (0.30): SameSegment is
	// a stronger claim than "watching," so it needs stronger evidence
	// than watching does.
	correlationConfidenceFloor = 0.6

	// correlationEntityCapacity bounds how many distinct entities the
	// tracker keeps counts for, and with it the pair map (at most
	// 32*31/2 = 496 pairs). Without this, the cumulative counts would
	// grow with every peer ID ever seen even though the sighting buffer
	// itself is bounded — the one place this mechanism could otherwise
	// have leaked memory in a long-running, churning network.
	correlationEntityCapacity = 32
)

// sighting is one peer lighting up at one moment. Nothing about WHAT it
// reported is kept — only that it did, and when. That narrowness is the
// point: the tracker reads timing, not content.
type sighting struct {
	id EntityID
	at time.Time
}

// pairKey is an unordered entity pair, normalized so (a,b) and (b,a)
// land on the same counter. Correlation is symmetric; storing it twice
// would let the two halves drift apart.
type pairKey struct{ lo, hi EntityID }

func newPairKey(a, b EntityID) pairKey {
	if a > b {
		a, b = b, a
	}
	return pairKey{lo: a, hi: b}
}

// CorrelationTracker counts how often pairs of peers light up within
// correlationWindow of each other.
type CorrelationTracker struct {
	mu sync.Mutex

	// recent is the sliding window, oldest first. Trimmed on every Note
	// by both age and length.
	recent []sighting

	// totals is how many times each entity has been seen lighting up at
	// all; cooccur is how many times each pair did so together. Both are
	// cumulative across windows — the window governs what counts as
	// "together," not how far back the evidence reaches.
	totals  map[EntityID]int
	cooccur map[pairKey]int
}

func NewCorrelationTracker() *CorrelationTracker {
	return &CorrelationTracker{
		totals:  make(map[EntityID]int),
		cooccur: make(map[pairKey]int),
	}
}

// Note records that id lit up at time at. Called from the agent loop
// whenever a heartbeat arrives reporting something abnormal — see
// Agent.receiveHeartbeat.
//
// Each distinct other entity already inside the window is credited at
// most once per call, so one peer alerting three times in a window
// doesn't inflate its correlation with a peer that alerted once.
func (c *CorrelationTracker) Note(id EntityID, at time.Time) {
	if id == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.trimLocked(at)

	seen := make(map[EntityID]bool, len(c.recent))
	for _, s := range c.recent {
		if s.id == id || seen[s.id] {
			continue
		}
		seen[s.id] = true
		c.cooccur[newPairKey(id, s.id)]++
	}

	c.recent = append(c.recent, sighting{id: id, at: at})
	if len(c.recent) > sightingBufferSize {
		c.recent = c.recent[len(c.recent)-sightingBufferSize:]
	}

	c.totals[id]++
	c.evictLocked()
}

// trimLocked drops sightings that have fallen out of the window
// relative to now.
func (c *CorrelationTracker) trimLocked(now time.Time) {
	cut := 0
	for cut < len(c.recent) && now.Sub(c.recent[cut].at) > correlationWindow {
		cut++
	}
	if cut > 0 {
		c.recent = append(c.recent[:0], c.recent[cut:]...)
	}
}

// evictLocked enforces correlationEntityCapacity by forgetting the
// least-frequently-seen entity entirely — its total, every pair it
// appears in, and its buffered sightings. Evicting the QUIETEST peer is
// the right call here: the tracker exists to notice peers that light up
// together, so the peer with the fewest sightings is by construction
// the one contributing the least evidence.
func (c *CorrelationTracker) evictLocked() {
	if len(c.totals) <= correlationEntityCapacity {
		return
	}

	var victim EntityID
	fewest := -1
	for id, n := range c.totals {
		if fewest < 0 || n < fewest {
			victim, fewest = id, n
		}
	}
	if victim == "" {
		return
	}

	delete(c.totals, victim)
	for k := range c.cooccur {
		if k.lo == victim || k.hi == victim {
			delete(c.cooccur, k)
		}
	}
	kept := c.recent[:0]
	for _, s := range c.recent {
		if s.id != victim {
			kept = append(kept, s)
		}
	}
	c.recent = kept
}

// CorrelationPair is one entity pair's accumulated evidence, in the
// explainable form inference.go turns into a SameSegment fact.
type CorrelationPair struct {
	A, B EntityID

	// CoOccurrences is how many times the two lit up within
	// correlationWindow of each other.
	CoOccurrences int

	// Samples is min(total(A), total(B)) — the number of chances the
	// RARER of the two had to co-occur.
	Samples int

	// Rate is CoOccurrences/Samples, capped at 1.
	//
	// The min denominator is a real choice worth naming. It asks "does
	// the rarer of these two essentially always light up alongside the
	// other," which is the directional evidence SameSegment actually
	// needs. Using max instead would require the two peers to alert at
	// near-identical volumes before any correlation registered, which in
	// a network where one node is noisier than another would mean the
	// rule never fires at all. The cost of the choice, stated plainly:
	// a peer that alerts constantly will correlate with a quiet peer
	// that only ever alerts during those storms, even though the quiet
	// peer explains very little about the noisy one. That is exactly the
	// overclaim SameSegment is worded to avoid — "these keep lighting up
	// together" is true in that case; "one causes the other" would not
	// be, which is why this codebase never says the latter.
	Rate float64
}

// Pairs returns every pair with at least correlationMinSamples, sorted
// strongest-first and then alphabetically for deterministic output.
//
// Bounded by the pair map, which correlationEntityCapacity caps at 496
// entries — a constant, independent of network size, which is what lets
// inferSameSegment claim a bounded cost.
func (c *CorrelationTracker) Pairs() []CorrelationPair {
	c.mu.Lock()
	defer c.mu.Unlock()

	var out []CorrelationPair
	for k, n := range c.cooccur {
		samples := c.totals[k.lo]
		if c.totals[k.hi] < samples {
			samples = c.totals[k.hi]
		}
		if samples < correlationMinSamples {
			continue
		}
		rate := float64(n) / float64(samples)
		if rate > 1 {
			rate = 1
		}
		out = append(out, CorrelationPair{
			A: k.lo, B: k.hi, CoOccurrences: n, Samples: samples, Rate: rate,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Rate != out[j].Rate {
			return out[i].Rate > out[j].Rate
		}
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out
}

// Total reports how many times one entity has been seen lighting up.
// Exported for explainability and tests, not used by inference itself.
func (c *CorrelationTracker) Total(id EntityID) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totals[id]
}
