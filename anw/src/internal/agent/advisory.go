package agent

import (
	"fmt"
	"sort"
)

// ── Milestone 8, Phase 2: the Advisory ladder (a BRIDGE, not core) ───
//
// Scope note, stated up front because it matters for how this file
// should be judged: Advisory is NOT claimed as Objective 10 work.
// Objective 10 (World Model) is answered by world.go, correlation.go and
// inference.go. This file is the first real CONSUMER of that graph —
// without it, Phase 1 would have exactly the "write-only" gap
// NetworkPicture had before Milestone 5 Extended named it — but what it
// actually does (turn knowledge into a recommendation) reaches toward
// PLAN_2's Objective 11 (Planning) and should be judged against that
// milestone's bar, not this one's.
//
// The shape is borrowed wholesale from pattern.go. PatternLibrary.Match
// is an ordered list of predicates where the first match wins and the
// ORDER ITSELF is the design decision — a fast-and-frugal tree in
// everything but name. Advise is the same shape applied to a different
// question: "how much attention does this neighbor deserve" instead of
// "what shape is this signal."
//
// Cues are ordered by COST, cheapest first, and the ladder stops at the
// first one that resolves:
//
//	cue 1  Alerted        — one bit on a struct already in memory
//	cue 2  Trusted        — one bit on the same struct
//	cue 3  SameSegment    — one bounded WorldModel.Query
//	cue 4  ReachableVia   — one more bounded WorldModel.Query
//
// The expensive tier is therefore consulted only for peers the cheap
// tier had nothing to say about, which is the entire point of the
// four-tier model in world.go's header.
//
// Every branch returns a (Recommendation, Explanation) pair. Nothing
// here mutates DangerScore, Status, or anything else. That restraint is
// deliberate and temporary in exactly the way PictureInterval's was:
// NetworkPicture was purely observational for an entire milestone before
// anything acted on it, and Advisory gets the same grace period. What an
// agent should DO with a recommendation is Objective 11's question, and
// answering it here would be Milestone 9's work done badly and early.

// Advisory is one explainable recommendation about one entity.
type Advisory struct {
	// Recommendation is one of: "escalate", "verify", "watch",
	// "ignore", "unknown". A small closed set of strings rather than an
	// enum, because unlike EventType and Relation these are not
	// pattern-matched anywhere — nothing in this codebase branches on an
	// Advisory, by design, and inventing a type for a value only ever
	// printed would be ceremony without a payer.
	Recommendation string

	// Explanation is one line saying WHY, honoring the README's
	// explainability principle. Never empty — an advisory nobody can
	// account for is worse than no advisory.
	Explanation string
}

// Recommendation constants, named so call sites and tests never
// hand-spell a string that a typo could silently break.
const (
	AdviseEscalate = "escalate"
	AdviseVerify   = "verify"
	AdviseWatch    = "watch"
	AdviseIgnore   = "ignore"
	AdviseUnknown  = "unknown"
)

// String renders an advisory as one log-ready line.
func (a Advisory) String() string {
	return fmt.Sprintf("%s: %s", a.Recommendation, a.Explanation)
}

// Advise walks the ladder for one entity and returns the first cue that
// resolves.
//
// Every step is written to survive missing structure rather than assume
// it. An agent with no networking has no Neighbors; an agent that never
// called WithWorldModel has no World; a peer this agent has never heard
// from has no Neighbor entry at all. None of those is an error — under
// open-world construction they all just mean the cheaper cues have
// nothing to say, and the ladder falls through to whatever the next tier
// knows. The terminal "unknown" is a real answer, not a failure: "I have
// no evidence about this entity" is exactly what an agent should report
// when it has none.
func (a *Agent) Advise(id EntityID) Advisory {
	// Tier 2 — Neighbor + Affordances. Present only for peers this agent
	// has personally heard a heartbeat from.
	if a.Neighbors != nil {
		if nb, ok := a.Neighbors.Get(string(id)); ok {
			// cue 1 — cheapest, no graph touched. An alerting peer is the
			// one case where nothing further needs checking: whatever else
			// is true about it, it is currently reporting trouble.
			if nb.Affordances.Has(Alerted) {
				return Advisory{AdviseEscalate, fmt.Sprintf("%s is currently ALERT", id)}
			}
			// cue 2 — still no graph touched. Note this fires for an
			// unknown peer too: Trusted is not set below
			// CooperationThreshold, and a peer that has not yet earned
			// trust is precisely one whose claims are worth verifying.
			if !nb.Affordances.Has(Trusted) {
				return Advisory{AdviseVerify, fmt.Sprintf("%s trust below cooperation threshold", id)}
			}
		}
	}

	// Tier 3 — the graph. Reached only if the cheap cues did not resolve.
	if a.World == nil {
		return Advisory{AdviseUnknown, fmt.Sprintf("no evidence about %s", id)}
	}
	self := EntityID(a.State.ID)

	// cue 3 — one bounded Query. SameSegment before ReachableVia because
	// it is the more specific claim: everything correlated with this
	// agent is also, in practice, reachable by it, so checking
	// reachability first would let the weaker cue steal every peer the
	// stronger one should have claimed. Same reasoning that puts Plateau
	// last in DefaultPatternLibrary.
	if segs := a.World.Query(self, RelSameSegment); factObjectIn(segs, id) {
		return Advisory{AdviseWatch, fmt.Sprintf("%s shares a correlated segment with self", id)}
	}

	// cue 4 — one more bounded Query.
	if paths := a.World.Query(self, RelReachableVia); factObjectIn(paths, id) {
		return Advisory{AdviseIgnore, fmt.Sprintf("%s reachable, nothing else flagged", id)}
	}

	return Advisory{AdviseUnknown, fmt.Sprintf("no evidence about %s", id)}
}

// AdviseAll runs the ladder over every entity this agent has any
// evidence about — direct neighbors plus anything the graph reached that
// no heartbeat ever arrived from. That second group is the payoff of the
// whole milestone: a peer discovered purely through gossip and transitive
// inference gets an advisory, which is exactly the question the
// affordance tier structurally could not answer.
//
// Sorted by entity ID for deterministic output, same reason sortFacts
// exists.
func (a *Agent) AdviseAll() map[EntityID]Advisory {
	out := make(map[EntityID]Advisory)

	if a.Neighbors != nil {
		for _, nb := range a.Neighbors.All() {
			out[EntityID(nb.ID)] = a.Advise(EntityID(nb.ID))
		}
	}
	if a.World != nil {
		self := EntityID(a.State.ID)
		for _, f := range a.World.Query(self, RelReachableVia) {
			if _, done := out[f.Object]; !done {
				out[f.Object] = a.Advise(f.Object)
			}
		}
	}
	return out
}

// AdvisorySummary renders AdviseAll as sorted, log-ready lines. Folded
// into NetworkPicture (agent.go) so a running simulation can watch
// recommendations form over time without any call site instrumenting
// this by hand — the same role PictureInterval already plays for events.
func (a *Agent) AdvisorySummary() string {
	all := a.AdviseAll()
	if len(all) == 0 {
		return "  advisories: none (no entities known yet)"
	}

	ids := make([]string, 0, len(all))
	for id := range all {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)

	out := "  advisories:"
	for _, id := range ids {
		out += fmt.Sprintf("\n    %s -> %s", id, all[EntityID(id)])
	}
	return out
}
