package agent

import "time"

// ── Milestone 8: bounded inference ──────────────────────────────────
//
// Infer runs the rules below EXACTLY ONCE per cooperation cycle — the
// same cadence TrustTable.DecayStale already runs at — and asserts only
// what falls out of the CURRENT fact set. It is deliberately not a
// recursive closure: running rules to a fixed point over a graph that
// grows with network size is precisely the unbounded cost this
// milestone's "light weight" requirement rules out. Multi-hop
// consequences are expected to emerge gradually over several ticks, the
// same way reputation.go's trust repair relies on repetition rather than
// solving everything in one step.
//
// Both rules are bounded independent of network size, by different
// fixed constants:
//
//   - inferTransitiveReachability costs at most factCapacityPerEntity²
//     (144) candidate joins, a constant regardless of how many nodes
//     exist.
//   - inferSameSegment is bounded by CorrelationTracker.Pairs, itself
//     capped by correlationEntityCapacity rather than by network size.
//
// ── The relation that was deliberately NOT added ────────────────────
//
// An earlier pass at this design considered a RelCausedBy relation,
// populated whenever two peers' anomalies correlated strongly. It was
// cut on purpose. pattern.go's classification is deterministic and
// explainable precisely because it never claims more than its evidence
// supports; a correlation count crossing a threshold is not causal
// evidence, and asserting CausedBy from it would be the one place this
// codebase quietly started overclaiming, against its own "no ML,
// explainable" principle. RelSameSegment says exactly as much as the
// evidence supports — "these two keep lighting up together" — and no
// more.

const (
	// maxInferenceHops is the hard ceiling on derived distance. Two
	// hops, full stop. Not a tuning knob to be raised later: the whole
	// bound on inference cost rests on it.
	maxInferenceHops = 2

	// gossipReachConfidence is what a peer's KnownPeers claim is worth.
	// High enough to be useful (peers are not assumed to be lying) but
	// deliberately short of the 1.0 a direct observation earns, because
	// nobody here verified it. See ObserveHeartbeat below.
	gossipReachConfidence = 0.85

	// hopDecay is the penalty every inference step pays. It exists so
	// that even two Confidence-1.0 direct facts chained together don't
	// produce a Confidence-1.0 inference: two things being true a moment
	// ago is not the same certainty as one thing being true right now.
	hopDecay = 0.9
)

// Infer runs one pass of every rule and returns how many facts it
// asserted or strengthened. Safe to call on a graph with no facts.
func (w *WorldModel) Infer(now time.Time) int {
	return w.inferTransitiveReachability(now) + w.inferSameSegment(now)
}

// inferTransitiveReachability implements: if (self, ReachableVia, X) and
// (X, ReachableVia, Y) both hold, and the combined distance stays within
// maxInferenceHops, then infer (self, ReachableVia, Y) at
// conf(self,X) * conf(X,Y) * hopDecay.
//
// This is the rule that answers the one question affordances structurally
// cannot: "can I reach node-f at all," for an f this agent has never
// personally heard a heartbeat from.
//
// Candidates are collected from a snapshot BEFORE anything is asserted.
// That is what makes this one pass rather than a fixed point: a fact
// inferred during this call can only be used as a premise on the NEXT
// call, which bounds the work per cycle and keeps every derived fact's
// Hops count honest.
func (w *WorldModel) inferTransitiveReachability(now time.Time) int {
	self := w.Self()

	direct := w.Query(self, RelReachableVia) // ≤ factCapacityPerEntity
	if len(direct) == 0 {
		return 0
	}

	var candidates []Fact
	for _, first := range direct {
		// first.Object is a peer this agent believes it can reach; ask
		// what THAT peer believes it can reach in turn.
		for _, second := range w.Query(first.Object, RelReachableVia) { // ≤ factCapacityPerEntity
			hops := first.Hops + second.Hops + 1
			if hops > maxInferenceHops {
				continue
			}
			if second.Object == self || second.Object == first.Object {
				continue
			}
			candidates = append(candidates, Fact{
				Subject:    self,
				Object:     second.Object,
				Relation:   RelReachableVia,
				Confidence: first.Confidence * second.Confidence * hopDecay,
				Source:     SourceInferred,
				Hops:       hops,
			})
		}
	}

	asserted := 0
	for _, f := range candidates {
		if w.Assert(f, now) {
			asserted++
		}
	}
	return asserted
}

// inferSameSegment implements: for every entity pair the correlation
// tracker has at least correlationMinSamples for, if their co-occurrence
// rate clears correlationConfidenceFloor, assert SameSegment in BOTH
// directions.
//
// Stored as two directed facts rather than inventing an undirected Fact
// variant for this one case — a second shape of Fact would complicate
// every merge, query and decay path in world.go to save one edge here.
//
// Hops is 0 even though Source is Inferred, and the combination is
// deliberate: this agent watched the co-occurrence itself, with no
// intermediary, so there is no distance from observation to record; but
// the CONCLUSION drawn from those sightings is derived rather than
// witnessed, which is what Source records. Hops and Source answer
// different questions, and this is the case that shows why they are
// separate fields.
func (w *WorldModel) inferSameSegment(now time.Time) int {
	pairs := w.corr.Pairs() // already filtered to ≥ correlationMinSamples

	asserted := 0
	for _, p := range pairs {
		if p.Rate < correlationConfidenceFloor {
			continue
		}
		for _, f := range [2]Fact{
			{Subject: p.A, Object: p.B, Relation: RelSameSegment, Confidence: p.Rate, Source: SourceInferred},
			{Subject: p.B, Object: p.A, Relation: RelSameSegment, Confidence: p.Rate, Source: SourceInferred},
		} {
			if w.Assert(f, now) {
				asserted++
			}
		}
	}
	return asserted
}

// SyncTrust copies a TrustTable snapshot into RelTrusts facts, making
// trust queryable alongside topology instead of living in a parallel,
// differently-shaped structure. Called every cooperation cycle.
//
// Source is Observed, not Inferred: a trust score is not derived from
// other facts in this graph, it is the direct product of this agent's
// own accumulated interactions (TrustTable.Reinforce). Hops is 0 for the
// same reason — no intermediary stands between this agent and its own
// opinion.
//
// Because RelTrusts overwrites rather than accumulates
// (Relation.accumulates), a peer whose trust FELL this cycle is
// correctly reflected as having fallen. That is the whole reason the two
// merge semantics exist.
//
// One deliberate consequence: a peer sitting at exactly minTrust (0.05)
// is at factForgetThreshold, so Decay will drop its fact before
// SyncTrust reasserts it on the next cycle. The graph therefore reports
// "nothing known about trust in this peer" rather than "trusted 0.05" —
// which under open-world reading is the more honest of the two, since a
// peer pinned at the floor is one this agent has stopped drawing
// conclusions from anyway.
func (w *WorldModel) SyncTrust(snapshot map[string]float64, now time.Time) int {
	self := w.Self()

	asserted := 0
	for id, score := range snapshot {
		if w.Assert(Fact{
			Subject:    self,
			Object:     EntityID(id),
			Relation:   RelTrusts,
			Confidence: score,
			Source:     SourceObserved,
		}, now) {
			asserted++
		}
	}
	return asserted
}

// ObserveHeartbeat reads RelReachableVia facts entirely out of data
// Heartbeat ALREADY carries — no new wire bytes, per decision 6:
//
//   - Receiving any heartbeat from hb.ID asserts (self, ReachableVia,
//     hb.ID) at Confidence 1.0, Observed, Hops 0. The strongest evidence
//     there is, because it just happened over the real socket.
//   - Every entry in hb.KnownPeers asserts (hb.ID, ReachableVia, peerID)
//     at gossipReachConfidence, Gossiped, Hops 0 — reinterpreting
//     Milestone 3's address-book gossip WITH ATTRIBUTION, instead of
//     flattening it straight into this agent's own AddressBook the way
//     receiveHeartbeat already does elsewhere. Same bytes on the wire, a
//     second and more honest reading of them.
//
// Hops is 0 for the gossiped facts too, and that is not a mistake: the
// fact being recorded is "hb.ID claims it can reach peerID," and this
// agent heard that claim from hb.ID directly, with nobody in between.
// The distance shows up where it belongs — in
// inferTransitiveReachability, which adds a hop when it chains that
// claim onto its own reachability to hb.ID.
//
// Returns how many facts changed.
func (w *WorldModel) ObserveHeartbeat(hb Heartbeat, now time.Time) int {
	self := w.Self()
	sender := EntityID(hb.ID)
	if sender == "" || sender == self {
		return 0
	}

	changed := 0
	if w.Assert(Fact{
		Subject:    self,
		Object:     sender,
		Relation:   RelReachableVia,
		Confidence: 1.0,
		Source:     SourceObserved,
		Hops:       0,
	}, now) {
		changed++
	}

	for peerID := range hb.KnownPeers {
		if w.Assert(Fact{
			Subject:    sender,
			Object:     EntityID(peerID),
			Relation:   RelReachableVia,
			Confidence: gossipReachConfidence,
			Source:     SourceGossiped,
			Hops:       0,
		}, now) {
			changed++
		}
	}
	return changed
}
