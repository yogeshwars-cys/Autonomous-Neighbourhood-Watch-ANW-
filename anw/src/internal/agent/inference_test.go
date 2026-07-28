package agent

import (
	"testing"
	"time"
)

// ── Milestone 8: bounded inference ──────────────────────────────────

func TestInferTransitiveReachability(t *testing.T) {
	// The question affordances structurally cannot answer: can I reach
	// c, when no heartbeat from c has ever arrived?
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved, Hops: 0}, now)
	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: gossipReachConfidence, Source: SourceGossiped, Hops: 0}, now)

	if n := w.Infer(now); n == 0 {
		t.Fatal("Infer asserted nothing from a complete two-link chain")
	}

	f, ok := w.Get("self", "c", RelReachableVia)
	if !ok {
		t.Fatal("(self, reachable_via, c) was never inferred")
	}
	if f.Source != SourceInferred {
		t.Errorf("source = %v, want inferred", f.Source)
	}
	if f.Hops != 1 {
		t.Errorf("hops = %d, want 1", f.Hops)
	}
	want := 1.0 * gossipReachConfidence * hopDecay
	if !floatsClose(f.Confidence, want, 1e-9) {
		t.Errorf("confidence = %.4f, want conf*conf*hopDecay = %.4f", f.Confidence, want)
	}
}

func TestInferHopDecayPreventsCertainInference(t *testing.T) {
	// Two things being true a moment ago is not the same certainty as
	// one thing being true right now — even chaining two 1.0 facts must
	// not produce a 1.0 inference.
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Infer(now)

	f, ok := w.Get("self", "c", RelReachableVia)
	if !ok {
		t.Fatal("inference did not fire")
	}
	if f.Confidence >= 1.0 {
		t.Errorf("inferred confidence = %.4f, must be strictly below 1.0", f.Confidence)
	}
	if !floatsClose(f.Confidence, hopDecay, 1e-9) {
		t.Errorf("inferred confidence = %.4f, want exactly hopDecay = %.4f", f.Confidence, hopDecay)
	}
}

func TestInferRespectsMaxInferenceHops(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	// A chain long enough that a fixed-point closure would walk it all
	// the way to e. Two hops, full stop.
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: 1.0, Source: SourceGossiped}, now)
	w.Assert(Fact{Subject: "c", Object: "d", Relation: RelReachableVia, Confidence: 1.0, Source: SourceGossiped}, now)
	w.Assert(Fact{Subject: "d", Object: "e", Relation: RelReachableVia, Confidence: 1.0, Source: SourceGossiped}, now)

	for i := 0; i < 10; i++ {
		w.Infer(now)
	}

	for _, f := range w.Query("self", RelReachableVia) {
		if f.Hops > maxInferenceHops {
			t.Errorf("fact %s exceeds maxInferenceHops=%d", f, maxInferenceHops)
		}
	}
	if _, ok := w.Get("self", "e", RelReachableVia); ok {
		t.Error("e sits beyond maxInferenceHops and must never be inferred, however many passes run")
	}
}

func TestInferIsOnePassNotAFixedPoint(t *testing.T) {
	// A single Infer call must not chain its own output. self->b->c->d
	// should reach c on pass one and only reach d on a later pass.
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: 1.0, Source: SourceGossiped}, now)
	w.Assert(Fact{Subject: "c", Object: "d", Relation: RelReachableVia, Confidence: 1.0, Source: SourceGossiped}, now)

	w.Infer(now)
	if _, ok := w.Get("self", "c", RelReachableVia); !ok {
		t.Fatal("one-hop inference should resolve on the first pass")
	}
	if _, ok := w.Get("self", "d", RelReachableVia); ok {
		t.Error("a single pass chained its own output — Infer must not run to a fixed point")
	}

	w.Infer(now)
	if _, ok := w.Get("self", "d", RelReachableVia); !ok {
		t.Error("multi-hop consequences should emerge gradually across ticks, but they must emerge")
	}
}

func TestInferNeverAssertsSelfReachability(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	// b gossips that it can reach us — a completely normal claim that
	// must not loop back into "self can reach self".
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "b", Object: "self", Relation: RelReachableVia, Confidence: 1.0, Source: SourceGossiped}, now)
	w.Infer(now)

	for _, f := range w.Facts() {
		if f.Subject == f.Object {
			t.Errorf("self-referential fact inferred: %s", f)
		}
	}
}

func TestInferTransitiveCostIsBoundedByConstants(t *testing.T) {
	// The claim: at most factCapacityPerEntity² joins, a constant
	// regardless of network size. Build a graph far wider than the
	// per-entity cap and confirm the result set stays capped.
	w := NewWorldModel("self")
	now := time.Now()

	for i := 0; i < 40; i++ {
		hub := EntityID("hub-" + string(rune('a'+i)))
		w.Assert(Fact{Subject: "self", Object: hub, Relation: RelReachableVia, Confidence: 0.9, Source: SourceObserved}, now)
		for j := 0; j < 40; j++ {
			leaf := EntityID("leaf-" + string(rune('a'+i)) + string(rune('a'+j)))
			w.Assert(Fact{Subject: hub, Object: leaf, Relation: RelReachableVia, Confidence: 0.8, Source: SourceGossiped}, now)
		}
	}

	w.Infer(now)

	if got := len(w.Query("self", RelReachableVia)); got > factCapacityPerEntity {
		t.Errorf("self holds %d reachability facts, above factCapacityPerEntity=%d", got, factCapacityPerEntity)
	}
	if n := w.Len(); n > worldEntityCapacity*factCapacityPerEntity {
		t.Errorf("graph holds %d facts, above the hard bound %d", n, worldEntityCapacity*factCapacityPerEntity)
	}
}

func TestInferSameSegmentIsSymmetric(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	for i := 0; i < 10; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		w.Correlation().Note("a", at)
		w.Correlation().Note("b", at.Add(time.Second))
	}

	if n := w.inferSameSegment(now); n != 2 {
		t.Fatalf("inferSameSegment asserted %d facts, want 2 (both directions)", n)
	}

	ab, okAB := w.Get("a", "b", RelSameSegment)
	ba, okBA := w.Get("b", "a", RelSameSegment)
	if !okAB || !okBA {
		t.Fatal("SameSegment must be stored in both directions")
	}
	if !floatsClose(ab.Confidence, ba.Confidence, 1e-9) {
		t.Errorf("asymmetric confidence: %.3f vs %.3f", ab.Confidence, ba.Confidence)
	}
	if ab.Source != SourceInferred {
		t.Errorf("source = %v, want inferred — the conclusion is derived even though the sightings were witnessed", ab.Source)
	}
	if ab.Hops != 0 {
		t.Errorf("hops = %d, want 0 — this agent watched the co-occurrence itself, with no intermediary", ab.Hops)
	}
}

func TestInferSameSegmentRespectsConfidenceFloor(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	// a lights up 20 times; b joins it on only 4 of them. Rate 0.2,
	// well under correlationConfidenceFloor.
	for i := 0; i < 20; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		w.Correlation().Note("a", at)
		if i%5 == 0 {
			w.Correlation().Note("b", at.Add(time.Second))
		}
	}

	w.inferSameSegment(now)
	if _, ok := w.Get("a", "b", RelSameSegment); ok {
		t.Error("a weakly-correlated pair must not be asserted as SameSegment")
	}
}

func TestInferNeverAssertsCausality(t *testing.T) {
	// Decision 3, enforced structurally: the closed Relation vocabulary
	// has no way to express causation, so no amount of correlation can
	// produce a causal claim.
	w := NewWorldModel("self")
	now := time.Now()

	for i := 0; i < 30; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		w.Correlation().Note("a", at)
		w.Correlation().Note("b", at.Add(time.Second))
	}
	w.Infer(now)

	for _, f := range w.Facts() {
		switch f.Relation {
		case RelReachableVia, RelTrusts, RelSameSegment:
		default:
			t.Errorf("fact %s uses a relation outside the closed vocabulary", f)
		}
	}
}

// ── SyncTrust ───────────────────────────────────────────────────────

func TestInferSyncTrustMirrorsTheTrustTableBothWays(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.SyncTrust(map[string]float64{"b": 0.9, "c": 0.7}, now)
	if f, ok := w.Get("self", "b", RelTrusts); !ok || !floatsClose(f.Confidence, 0.9, 1e-9) {
		t.Fatalf("trust in b = %v (ok=%v), want 0.9", f.Confidence, ok)
	}

	// The whole reason RelTrusts overwrites: a falling score must fall
	// inside the graph too.
	w.SyncTrust(map[string]float64{"b": 0.2, "c": 0.7}, now.Add(time.Second))
	f, _ := w.Get("self", "b", RelTrusts)
	if !floatsClose(f.Confidence, 0.2, 1e-9) {
		t.Errorf("trust in b = %.3f after a drop, want 0.2 — the graph must not disagree with the TrustTable it mirrors", f.Confidence)
	}
}

func TestInferSyncTrustDoesNotCrossContaminateRelations(t *testing.T) {
	// A low trust score must not weaken an unrelated reachability fact
	// about the same peer — the two relations are independent edges.
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.SyncTrust(map[string]float64{"b": 0.1}, now)

	reach, _ := w.Get("self", "b", RelReachableVia)
	if !floatsClose(reach.Confidence, 1.0, 1e-9) {
		t.Errorf("reachability confidence = %.3f, want 1.0 — an untrusted peer is still a reachable one", reach.Confidence)
	}
}

// ── ObserveHeartbeat: decision 6, no new wire bytes ─────────────────

func TestInferObserveHeartbeatReadsExistingWireFormat(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.ObserveHeartbeat(Heartbeat{
		ID:         "b",
		Status:     "CALM",
		KnownPeers: map[string]string{"c": "127.0.0.1:9003", "d": "127.0.0.1:9004"},
	}, now)

	// Direct contact is the strongest evidence there is — it happened
	// over the real socket.
	direct, ok := w.Get("self", "b", RelReachableVia)
	if !ok {
		t.Fatal("receiving a heartbeat must assert direct reachability")
	}
	if !floatsClose(direct.Confidence, 1.0, 1e-9) || direct.Source != SourceObserved || direct.Hops != 0 {
		t.Errorf("direct fact = %s, want conf=1.00 observed hops=0", direct)
	}

	// KnownPeers is re-read WITH ATTRIBUTION rather than flattened into
	// this agent's own reachability.
	for _, peer := range []EntityID{"c", "d"} {
		f, ok := w.Get("b", peer, RelReachableVia)
		if !ok {
			t.Fatalf("gossiped claim (b -> %s) missing", peer)
		}
		if f.Source != SourceGossiped {
			t.Errorf("(b -> %s) source = %v, want gossiped", peer, f.Source)
		}
		if !floatsClose(f.Confidence, gossipReachConfidence, 1e-9) {
			t.Errorf("(b -> %s) confidence = %.3f, want gossipReachConfidence", peer, f.Confidence)
		}
		if _, ok := w.Get("self", peer, RelReachableVia); ok {
			t.Errorf("a gossiped claim about %s was flattened into this agent's OWN reachability without inference", peer)
		}
	}
}

func TestInferObserveHeartbeatIgnoresSelf(t *testing.T) {
	w := NewWorldModel("self")
	if n := w.ObserveHeartbeat(Heartbeat{ID: "self"}, time.Now()); n != 0 {
		t.Errorf("an agent's own heartbeat asserted %d facts, want 0", n)
	}
}

func TestInferGossipedClaimsRankBelowObserved(t *testing.T) {
	// SourceGossiped's lower merge priority narrows — but does not close
	// — the gap where a malicious peer gossips a false claim. Pinning the
	// ordering here so the narrowing at least stays real.
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: 0.5, Source: SourceGossiped}, now)
	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: 0.5, Source: SourceObserved}, now)
	if f, _ := w.Get("b", "c", RelReachableVia); f.Source != SourceObserved {
		t.Error("an observation at equal confidence must outrank a gossiped claim")
	}

	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelReachableVia, Confidence: 0.5, Source: SourceGossiped}, now)
	if f, _ := w.Get("b", "c", RelReachableVia); f.Source != SourceObserved {
		t.Error("a later gossiped claim must not downgrade an observed fact")
	}
}
