package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

// ── Shared Milestone 8 test helpers ─────────────────────────────────

// constantSensor is the simplest possible Sensor: an agent under test
// here is being examined for what it does with PEER information, so its
// own sensor should contribute nothing interesting.
type constantSensor float64

func (c constantSensor) Read() float64 { return float64(c) }

// nopCommunicator satisfies Communicator without touching a socket.
// receiveHeartbeat and checkNeighborLiveness are called directly by
// these tests, so nothing ever needs to be delivered.
type nopCommunicator struct{}

func (nopCommunicator) Listen(ctx context.Context) <-chan Heartbeat {
	ch := make(chan Heartbeat)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

func (nopCommunicator) Send(string, Heartbeat) error { return nil }

// worldTestAgent is a networked, world-model-enabled agent with a
// generous stale threshold, so liveness never expires mid-test by
// accident.
func worldTestAgent(id string) *Agent {
	a := New(id, constantSensor(1), 10*time.Millisecond)
	a.WithNetwork(nopCommunicator{}, nil, 10*time.Millisecond)
	a.WithWorldModel()
	a.StaleThreshold = time.Minute
	return a
}

// ── Fact ────────────────────────────────────────────────────────────

func TestFactStringIsExplainable(t *testing.T) {
	f := Fact{
		Subject: "a", Object: "b", Relation: RelReachableVia,
		Confidence: 0.85, Source: SourceGossiped, Hops: 1,
	}
	got := f.String()
	for _, want := range []string{"a", "b", "reachable_via", "0.85", "gossiped", "hops=1"} {
		if !strings.Contains(got, want) {
			t.Errorf("Fact.String() = %q, missing %q", got, want)
		}
	}
}

func TestFactSourceWeightOrdering(t *testing.T) {
	// Observed > Gossiped > Inferred. Deliberately NOT the declaration
	// order of the constants, so this is worth pinning down.
	if !(SourceObserved.weight() > SourceGossiped.weight() &&
		SourceGossiped.weight() > SourceInferred.weight()) {
		t.Errorf("provenance ranking wrong: observed=%d gossiped=%d inferred=%d",
			SourceObserved.weight(), SourceGossiped.weight(), SourceInferred.weight())
	}
}

func TestFactRelationStrings(t *testing.T) {
	cases := map[Relation]string{
		RelReachableVia: "reachable_via",
		RelTrusts:       "trusts",
		RelSameSegment:  "same_segment",
	}
	for rel, want := range cases {
		if got := rel.String(); got != want {
			t.Errorf("Relation(%d).String() = %q, want %q", rel, got, want)
		}
	}
}

// ── WorldModel: assertion and open-world reading ────────────────────

func TestWorldModelAbsenceMeansUnknown(t *testing.T) {
	w := NewWorldModel("self")

	// Nothing asserted: every query must come back empty, and Get must
	// report "no belief" rather than a zero-confidence belief.
	if got := w.Query("self", RelReachableVia); len(got) != 0 {
		t.Errorf("empty graph returned %d facts", len(got))
	}
	if _, ok := w.Get("self", "b", RelReachableVia); ok {
		t.Error("Get on an empty graph must report no belief, not a false one")
	}
	if !strings.Contains(w.Summary(time.Now()), "no facts yet") {
		t.Error("an empty graph should say so explicitly rather than printing nothing")
	}
}

func TestWorldModelRejectsSelfLoopsAndWeakFacts(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	if w.Assert(Fact{Subject: "a", Object: "a", Relation: RelReachableVia, Confidence: 1}, now) {
		t.Error("a self-referential edge is a tautology and must be rejected")
	}
	if w.Assert(Fact{Subject: "a", Object: "b", Relation: RelReachableVia, Confidence: 0.01}, now) {
		t.Error("a fact below factForgetThreshold must not be stored even when brand new")
	}
	if w.Len() != 0 {
		t.Errorf("graph holds %d facts, want 0", w.Len())
	}
}

// ── WorldModel: decision 2, the two merge semantics ─────────────────

func TestWorldModelReachabilityAccumulates(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{
		Subject: "self", Object: "b", Relation: RelReachableVia,
		Confidence: 0.9, Source: SourceObserved, Hops: 2,
	}, now)

	// A weaker, longer-path, lower-provenance resighting must NOT erode
	// a well-established fact.
	w.Assert(Fact{
		Subject: "self", Object: "b", Relation: RelReachableVia,
		Confidence: 0.3, Source: SourceInferred, Hops: 5,
	}, now.Add(time.Second))

	f, ok := w.Get("self", "b", RelReachableVia)
	if !ok {
		t.Fatal("fact disappeared after a weak resighting")
	}
	if !floatsClose(f.Confidence, 0.9, 1e-9) {
		t.Errorf("confidence = %.3f, want max-of-old-and-new 0.9", f.Confidence)
	}
	if f.Hops != 2 {
		t.Errorf("hops = %d, want min-of-old-and-new 2", f.Hops)
	}
	if f.Source != SourceObserved {
		t.Errorf("source = %v, want the stronger provenance (observed)", f.Source)
	}

	// A genuinely SHORTER path is better evidence and should win on hops.
	w.Assert(Fact{
		Subject: "self", Object: "b", Relation: RelReachableVia,
		Confidence: 0.4, Source: SourceInferred, Hops: 1,
	}, now.Add(2*time.Second))

	f, _ = w.Get("self", "b", RelReachableVia)
	if f.Hops != 1 {
		t.Errorf("hops = %d, want 1 — a newly discovered shorter path is better evidence", f.Hops)
	}
	if !floatsClose(f.Confidence, 0.9, 1e-9) {
		t.Errorf("confidence = %.3f — a shorter path must not weaken confidence", f.Confidence)
	}
}

func TestWorldModelTrustOverwritesInsteadOfAccumulating(t *testing.T) {
	// The bug this test exists to prevent: if RelTrusts accumulated like
	// everything else, trust could rise inside the graph but never fall,
	// silently disagreeing with the TrustTable it mirrors.
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelTrusts, Confidence: 0.9, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelTrusts, Confidence: 0.2, Source: SourceObserved}, now.Add(time.Second))

	f, ok := w.Get("self", "b", RelTrusts)
	if !ok {
		t.Fatal("trust fact missing")
	}
	if !floatsClose(f.Confidence, 0.2, 1e-9) {
		t.Errorf("trust confidence = %.3f, want the current value 0.2 — trust must be able to FALL", f.Confidence)
	}
	if !f.Asserted.Equal(now) {
		t.Error("Asserted should record when this opinion was first held, not when it was last refreshed")
	}
}

func TestWorldModelSameSegmentAccumulates(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "a", Object: "b", Relation: RelSameSegment, Confidence: 0.8, Source: SourceInferred}, now)
	w.Assert(Fact{Subject: "a", Object: "b", Relation: RelSameSegment, Confidence: 0.65, Source: SourceInferred}, now.Add(time.Second))

	f, _ := w.Get("a", "b", RelSameSegment)
	if !floatsClose(f.Confidence, 0.8, 1e-9) {
		t.Errorf("same_segment confidence = %.3f, want 0.8 (accumulate, not overwrite)", f.Confidence)
	}
}

// ── WorldModel: bounds ──────────────────────────────────────────────

func TestWorldModelPerEntityCapacityIsBounded(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	// Assert far more facts about one subject than it may hold, with
	// ASCENDING confidence so the strongest arrive last.
	for i := 0; i < factCapacityPerEntity*3; i++ {
		w.Assert(Fact{
			Subject:    "self",
			Object:     EntityID(string(rune('a' + i))),
			Relation:   RelReachableVia,
			Confidence: 0.1 + float64(i)*0.01,
			Source:     SourceObserved,
		}, now)
	}

	got := w.Query("self", RelReachableVia)
	if len(got) != factCapacityPerEntity {
		t.Errorf("subject holds %d facts, want exactly factCapacityPerEntity=%d",
			len(got), factCapacityPerEntity)
	}
	// Eviction must keep the STRONGEST, not merely the most recent.
	if got[0].Confidence < got[len(got)-1].Confidence {
		t.Error("Query must return strongest-first")
	}
	if got[len(got)-1].Confidence < 0.2 {
		t.Errorf("weakest retained fact has confidence %.3f — capacity eviction kept weak facts over strong ones",
			got[len(got)-1].Confidence)
	}
}

func TestWorldModelRejectsFactsWeakerThanAFullBucket(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	for i := 0; i < factCapacityPerEntity; i++ {
		w.Assert(Fact{
			Subject: "self", Object: EntityID(string(rune('a' + i))),
			Relation: RelReachableVia, Confidence: 0.9, Source: SourceObserved,
		}, now)
	}
	if w.Assert(Fact{
		Subject: "self", Object: "zzz", Relation: RelReachableVia,
		Confidence: 0.1, Source: SourceInferred,
	}, now) {
		t.Error("a fact weaker than everything already known must be dropped, not swapped in")
	}
	if w.Len() != factCapacityPerEntity {
		t.Errorf("graph grew to %d facts past its per-entity bound", w.Len())
	}
}

func TestWorldModelEntityCapacityIsBounded(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	// Many distinct SUBJECTS — the axis per-entity capacity does not
	// bound on its own, and the one a churning network would grow along.
	for i := 0; i < worldEntityCapacity*3; i++ {
		subj := EntityID("peer-" + string(rune('A'+i%26)) + string(rune('a'+i/26)))
		w.Assert(Fact{
			Subject: subj, Object: "target", Relation: RelReachableVia,
			Confidence: 0.5, Source: SourceGossiped,
		}, now)
	}

	if n := w.Len(); n > worldEntityCapacity*factCapacityPerEntity {
		t.Errorf("graph holds %d facts, exceeding the hard bound of %d",
			n, worldEntityCapacity*factCapacityPerEntity)
	}
	if _, ok := w.Get("self", "anything", RelReachableVia); ok {
		t.Error("unexpected fact")
	}
}

func TestWorldModelNeverEvictsSelf(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	// One weak self-anchored fact — the exact profile the
	// lowest-total-confidence eviction rule would otherwise target.
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 0.06, Source: SourceInferred}, now)

	for i := 0; i < worldEntityCapacity*2; i++ {
		subj := EntityID("peer-" + string(rune('A'+i%26)) + string(rune('a'+i/26)))
		w.Assert(Fact{Subject: subj, Object: "target", Relation: RelReachableVia, Confidence: 0.9, Source: SourceObserved}, now)
	}

	if _, ok := w.Get("self", "b", RelReachableVia); !ok {
		t.Error("self-anchored facts must never be evicted — they are what every query and both inference rules start from")
	}
}

// ── WorldModel: decay ───────────────────────────────────────────────

func TestWorldModelConfidenceDecaysWithoutReconfirmation(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)

	w.Decay(now.Add(factHalfLife))
	f, ok := w.Get("self", "b", RelReachableVia)
	if !ok {
		t.Fatal("fact forgotten after a single half-life")
	}
	if !floatsClose(f.Confidence, 0.5, 0.01) {
		t.Errorf("confidence after one half-life = %.3f, want ~0.5", f.Confidence)
	}

	// Far enough out, it should fall below the floor and be forgotten
	// entirely — back to "unknown", not to "false".
	if n := w.Decay(now.Add(100 * factHalfLife)); n != 1 {
		t.Errorf("Decay forgot %d facts, want 1", n)
	}
	if _, ok := w.Get("self", "b", RelReachableVia); ok {
		t.Error("a fact below factForgetThreshold should have been dropped")
	}
}

func TestWorldModelDecayIsNotDoubleCountedAfterReconfirmation(t *testing.T) {
	// Per-fact lastDecay exists so a fact reconfirmed between two Decay
	// calls is never charged for the time before its reconfirmation.
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved},
		now.Add(10*factHalfLife))

	w.Decay(now.Add(10 * factHalfLife))
	f, _ := w.Get("self", "b", RelReachableVia)
	if !floatsClose(f.Confidence, 1.0, 1e-6) {
		t.Errorf("confidence = %.4f, want 1.0 — a just-reconfirmed fact must not be charged for elapsed time before reconfirmation", f.Confidence)
	}
}

func TestWorldModelDecayDropsEmptyEntities(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "a", Object: "b", Relation: RelReachableVia, Confidence: 0.2, Source: SourceGossiped}, now)
	w.Decay(now.Add(100 * factHalfLife))

	if w.Len() != 0 {
		t.Errorf("graph holds %d facts after total decay, want 0", w.Len())
	}
	if got := w.Query("a", RelReachableVia); len(got) != 0 {
		t.Error("a subject whose every fact decayed away should leave nothing behind")
	}
}

// ── WorldModel: Forget is withdrawal, not negation ──────────────────

func TestWorldModelForgetReturnsToUnknown(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()

	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	if !w.Forget("self", "b", RelReachableVia) {
		t.Fatal("Forget reported no change for a fact that existed")
	}
	if _, ok := w.Get("self", "b", RelReachableVia); ok {
		t.Error("forgotten fact is still present")
	}
	if w.Forget("self", "b", RelReachableVia) {
		t.Error("forgetting an absent fact should report no change")
	}

	// Withdrawal must not leave a negative belief behind: re-asserting
	// works exactly as it would for a peer never seen before.
	if !w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now) {
		t.Error("a forgotten fact must be re-assertable — Forget means unknown, not false")
	}
}

// ── WorldModel: query determinism ───────────────────────────────────

func TestWorldModelQueryIsDeterministic(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()
	for i := 0; i < 8; i++ {
		w.Assert(Fact{
			Subject: "self", Object: EntityID(string(rune('a' + i))),
			Relation: RelReachableVia, Confidence: 0.5, Source: SourceObserved,
		}, now)
	}

	first := w.Query("self", RelReachableVia)
	for i := 0; i < 20; i++ {
		next := w.Query("self", RelReachableVia)
		for j := range first {
			if first[j].Object != next[j].Object {
				t.Fatal("Query order varies between identical calls — an explanation that changes run to run is not an explanation")
			}
		}
	}
}

func TestWorldModelSummaryGroupsByRelation(t *testing.T) {
	w := NewWorldModel("self")
	now := time.Now()
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelReachableVia, Confidence: 1.0, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "self", Object: "b", Relation: RelTrusts, Confidence: 0.7, Source: SourceObserved}, now)
	w.Assert(Fact{Subject: "b", Object: "c", Relation: RelSameSegment, Confidence: 0.8, Source: SourceInferred}, now)

	s := w.Summary(now)
	for _, want := range []string{"reachable_via", "trusts", "same_segment", "3 fact(s)"} {
		if !strings.Contains(s, want) {
			t.Errorf("Summary missing %q:\n%s", want, s)
		}
	}
}
