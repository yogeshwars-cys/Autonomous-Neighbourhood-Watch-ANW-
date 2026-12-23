package agent

import (
	"strings"
	"time"
)

// ── Milestone 8, Phase 0: affordances ───────────────────────────────
//
// An affordance is what a peer currently OFFERS this agent — not what
// the peer is, and not what it claims. Neighbor (neighbor.go) already
// stores the peer's last announced conclusion; this file turns four of
// those raw fields into four O(1) yes/no cues that the rest of the
// codebase can ask about without re-deriving staleness arithmetic or
// re-reading the trust table at every call site.
//
// Deliberately a bitfield, not four bools: the whole point of this tier
// is that it costs one byte per neighbor and one branch to query. It
// adds nothing to the wire format — every bit is computed locally from
// data Milestone 2's Heartbeat already carried.
//
// What this tier deliberately CANNOT do is anything relational. There
// is no way here to express "node-b told me it can reach node-c," no
// way to say "node-a and node-c keep lighting up together," and no way
// to answer anything at all about a peer this agent has never heard a
// heartbeat from. Every one of Objective 10's three deliverables needs
// exactly that — a relationship BETWEEN two entities, only one of which
// might be this agent — which is why Phase 1 (world.go) sits next to
// this file rather than replacing it. Affordances stay the cheap tier;
// the graph is the expensive one.
//
// Open-world, same as everything else here: no entry means UNKNOWN,
// never false. A cleared flag on a stale peer means "I no longer know
// this is true," not "I know this is false."

// AffordanceFlags is a bitpacked set of the four cues below.
type AffordanceFlags uint8

const (
	// Reachable — a heartbeat arrived from this peer within
	// StaleThreshold. This is the only bit backed by evidence the
	// network itself produced rather than something the peer asserted:
	// the packet physically arrived.
	Reachable AffordanceFlags = 1 << iota

	// Alerted — the peer's last heartbeat reported StatusAlert. Its
	// conclusion, not this agent's; Milestone 2's asymmetry is
	// preserved exactly.
	Alerted

	// Trusted — this agent's own trust score for the peer is at or
	// above CooperationThreshold. Note the direction: this is entirely
	// local belief, never anything the peer said about itself.
	Trusted

	// ActiveEvent — the peer's last heartbeat carried a non-normal
	// semantic event summary (Milestone 6). Empty or "normal" means
	// either the peer has nothing abnormal or it never enabled event
	// detection at all — this agent cannot tell those apart and does
	// not need to, which is why there is no third state here.
	ActiveEvent
)

// CooperationThreshold is the trust score at or above which a peer is
// considered a cooperation partner rather than merely a known address.
//
// 0.55 sits deliberately just ABOVE initialTrust (0.50, cooperation.go):
// a peer this agent has never interacted with is not yet Trusted, so the
// bit means "has actually earned something," not "has not yet lost
// anything." It is also well below the range a consistently-agreeing
// peer reaches within a handful of Reinforce calls (+0.02 each), so the
// bar is real but not unreachable.
//
// Exported because it is a policy number a simulation harness may
// legitimately want to read when explaining why an agent cooperated
// with one peer and not another.
const CooperationThreshold = 0.55

// Has reports whether every bit in want is set. Passing a multi-bit
// mask therefore means AND, not OR — the common case at call sites is
// "is this peer both reachable and trusted," and making that the
// default reading avoids a second method that differs by one operator.
func (f AffordanceFlags) Has(want AffordanceFlags) bool {
	return f&want == want
}

// HasAny reports whether ANY bit in want is set. The explicit
// counterpart to Has, spelled out rather than left to callers to
// hand-roll with a raw bitwise test.
func (f AffordanceFlags) HasAny(want AffordanceFlags) bool {
	return f&want != 0
}

// String renders the set bits in the same snake_case spelling used by
// EventType (event.go) — one name per concept, never a separate
// "display" and "internal" spelling. An empty set prints "none" rather
// than the empty string, so a log line never silently loses the field.
func (f AffordanceFlags) String() string {
	if f == 0 {
		return "none"
	}
	var set []string
	for _, b := range []struct {
		flag AffordanceFlags
		name string
	}{
		{Reachable, "reachable"},
		{Alerted, "alerted"},
		{Trusted, "trusted"},
		{ActiveEvent, "active_event"},
	} {
		if f&b.flag != 0 {
			set = append(set, b.name)
		}
	}
	return strings.Join(set, "|")
}

// NeighborAffordances computes the four cues for one peer. Pure: same
// inputs always give the same output, no clock read, no table lookup,
// no mutation — which is what makes it testable without spinning up a
// networked agent, exactly like Cooperate (cooperation.go) and
// PatternLibrary.Match (pattern.go) before it.
//
// trust is passed in rather than read from a *TrustTable so this stays
// callable for an agent that never enabled networking (where Trust is
// nil): such a caller passes initialTrust and gets a correct,
// untrusted-by-default answer instead of a nil dereference.
//
// A nil neighbor yields the zero value — no bits, meaning "nothing is
// known about this peer," which is precisely right and is why the open-
// world reading matters: 0 is unknown, not "unreachable and untrusted."
func NeighborAffordances(nb *Neighbor, now time.Time, staleThreshold time.Duration, trust float64) AffordanceFlags {
	if nb == nil {
		return 0
	}

	var f AffordanceFlags

	// Reachability is judged against the SAME staleness rule
	// NeighborList.IsAlive uses, rather than a second threshold that
	// could drift out of agreement with it.
	if !nb.LastSeen.IsZero() && now.Sub(nb.LastSeen) <= staleThreshold {
		f |= Reachable
	}
	if nb.Status == StatusAlert.String() {
		f |= Alerted
	}
	if trust >= CooperationThreshold {
		f |= Trusted
	}
	if nb.ActiveEventType != "" && nb.ActiveEventType != EventNormal.String() {
		f |= ActiveEvent
	}

	return f
}

// refreshAffordances recomputes and stores one neighbor's cues. Called
// on every received heartbeat (because NeighborList.Update replaces the
// whole Neighbor struct, deliberately — see its doc comment — and would
// otherwise leave the flags behind on the discarded value) and again
// whenever liveness checking notices a peer died or recovered.
func (a *Agent) refreshAffordances(id string, now time.Time) {
	if a.Neighbors == nil {
		return
	}
	nb, ok := a.Neighbors.Get(id)
	if !ok {
		return
	}
	trust := initialTrust
	if a.Trust != nil {
		trust = a.Trust.TrustOf(id)
	}
	if a.onProbation(id) && trust > initialTrust {
		trust = initialTrust
	}
	nb.Affordances = NeighborAffordances(nb, now, a.staleFor(id), trust)
}
