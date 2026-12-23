package agent

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

func TestWeightedEqualsLegacyAtLocalWeight(t *testing.T) {
	tt := NewTrustTable()
	tt.Reinforce("a", 0.2, 0.2)
	tt.Reinforce("b", 0.8, 0.1)

	cases := []struct {
		local float64
		peers []PeerSignal
	}{
		{0.35, nil},
		{0.10, []PeerSignal{{ID: "a", DangerScore: 0.7, Live: false}}},
		{0.15, []PeerSignal{
			{ID: "a", DangerScore: 0.4, Live: true},
			{ID: "b", DangerScore: 0.9, Live: true},
			{ID: "c", DangerScore: 0.6, Live: false},
		}},
		{0.80, []PeerSignal{
			{ID: "a", DangerScore: 0.05, Live: true},
			{ID: "x", DangerScore: 0.50, Live: true},
		}},
	}

	for i, tc := range cases {
		got := CooperativeDangerScoreWeighted(tc.local, LocalWeight, tc.peers, tt)
		want := CooperativeDangerScore(tc.local, tc.peers, tt)
		if got != want {
			t.Fatalf("case %d: weighted=%.15f != legacy=%.15f", i, got, want)
		}
	}
}

func TestEffectiveLocalWeightBounds(t *testing.T) {
	if got := effectiveLocalWeight(0); math.Abs(got-0.8) > 1e-12 {
		t.Fatalf("u=0 -> %v, want 0.8", got)
	}
	if got := effectiveLocalWeight(1); math.Abs(got-0.4) > 1e-12 {
		t.Fatalf("u=1 -> %v, want 0.4", got)
	}
	if got := effectiveLocalWeight(-0.5); math.Abs(got-0.8) > 1e-12 {
		t.Fatalf("u=-0.5 -> %v, want 0.8", got)
	}
	if got := effectiveLocalWeight(1.5); math.Abs(got-0.4) > 1e-12 {
		t.Fatalf("u=1.5 -> %v, want 0.4", got)
	}

	prev := effectiveLocalWeight(0)
	for _, u := range []float64{0.25, 0.5, 0.75, 1.0} {
		w := effectiveLocalWeight(u)
		if w >= prev {
			t.Fatalf("weight not strictly decreasing at u=%v: prev=%v cur=%v", u, prev, w)
		}
		prev = w
	}
}

func TestLocalUncertaintyWarmupHigh(t *testing.T) {
	var s State
	base := time.Unix(1000, 0)
	for i := 0; i < 5; i++ {
		s.recordHistory(Observation{Timestamp: base.Add(time.Duration(i) * time.Second), Value: 10.0})
	}
	if u := s.localUncertainty(); u < 0.75 {
		t.Fatalf("5 samples localUncertainty = %v, want >= 0.75", u)
	}
}

func TestLocalUncertaintyRobustToSingleSpike(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	base := time.Unix(1000, 0)

	var clean, spiked State
	for i := 0; i < 20; i++ {
		v := 10.0 + rng.NormFloat64()
		ts := base.Add(time.Duration(i) * time.Second)
		clean.recordHistory(Observation{Timestamp: ts, Value: v})
		if i == 10 {
			v += 8.0
		}
		spiked.recordHistory(Observation{Timestamp: ts, Value: v})
	}

	uClean := clean.localUncertainty()
	uSpiked := spiked.localUncertainty()
	if diff := math.Abs(uSpiked - uClean); diff >= 0.1 {
		t.Fatalf("single spike shifted localUncertainty too much: clean=%v spiked=%v diff=%v", uClean, uSpiked, diff)
	}
}

func TestProbationPeerWeightReduced(t *testing.T) {
	tt := NewTrustTable()
	for i := 0; i < 5; i++ {
		tt.Reinforce("steady", 0.2, 0.2)
		tt.Reinforce("prob", 0.2, 0.2)
	}
	if tt.TrustOf("steady") != tt.TrustOf("prob") {
		t.Fatalf("expected equal trust, got steady=%v prob=%v", tt.TrustOf("steady"), tt.TrustOf("prob"))
	}

	peers := []PeerSignal{
		{ID: "steady", DangerScore: 0.0, Live: true, Probation: false},
		{ID: "prob", DangerScore: 1.0, Live: true, Probation: true},
	}
	got := CooperativeDangerScoreWeighted(0.0, LocalWeight, peers, tt)
	wantPeerAvg := (1.0*0.0 + probationWeight*1.0) / (1.0 + probationWeight)
	want := (1.0 - LocalWeight) * wantPeerAvg
	if math.Abs(got-want) > 1e-12 {
		t.Fatalf("got=%v, want=%v", got, want)
	}
}

func TestSilentIsNotDeadAndResumesWithoutProbation(t *testing.T) {
	a := New("self", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond).
		WithSelfHealing()

	t0 := time.Unix(1000, 0)
	hb0 := Heartbeat{ID: "p1", Timestamp: t0}
	a.SelfHeal.noteHeartbeat(a, "p1", hb0.Timestamp, time.Time{}, t0)
	a.Neighbors.Update(hb0)

	tSilent := t0.Add(3 * time.Second) // between staleFor (1.2s) and deadAfter (6.0s)
	a.checkNeighborLivenessTiered(tSilent)

	if got := a.SelfHeal.peers["p1"].state; got != LiveSilent {
		t.Fatalf("state = %v, want SILENT", got)
	}
	if a.peerAlive("p1", tSilent) {
		t.Fatal("expected peerAlive == false while silent")
	}
	if a.onProbation("p1") {
		t.Fatal("silent peer must not be on probation")
	}
	stats := a.SelfHealStats()
	if stats.Silences != 1 || stats.Deaths != 0 {
		t.Fatalf("unexpected stats while silent: %+v", stats)
	}

	tReturn := t0.Add(3200 * time.Millisecond)
	hb1 := Heartbeat{ID: "p1", Timestamp: tReturn}
	a.SelfHeal.noteHeartbeat(a, "p1", hb1.Timestamp, t0, tReturn)
	a.Neighbors.Update(hb1)

	if got := a.SelfHeal.peers["p1"].state; got != LiveAlive {
		t.Fatalf("state after resume = %v, want ALIVE", got)
	}
	if a.onProbation("p1") {
		t.Fatal("resuming from silent must not start probation")
	}
	stats = a.SelfHealStats()
	if stats.Resumes != 1 || stats.ProbationsStarted != 0 {
		t.Fatalf("unexpected stats after resume: %+v", stats)
	}
}

func TestDeadReturnEntersProbationAndNeedsAgreement(t *testing.T) {
	a := New("self", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond).
		WithSelfHealing()

	t0 := time.Unix(1000, 0)
	hb0 := Heartbeat{ID: "p1", Timestamp: t0}
	a.SelfHeal.noteHeartbeat(a, "p1", hb0.Timestamp, time.Time{}, t0)
	a.Neighbors.Update(hb0)

	tDead := t0.Add(7 * time.Second) // past deadAfter (6.0s)
	a.checkNeighborLivenessTiered(tDead)
	if got := a.SelfHeal.peers["p1"].state; got != LiveDead {
		t.Fatalf("state = %v, want DEAD", got)
	}
	if a.SelfHealStats().Deaths != 1 {
		t.Fatalf("Deaths = %d, want 1", a.SelfHealStats().Deaths)
	}

	tPrev := t0
	tCur := t0.Add(10 * time.Second)
	a.SelfHeal.noteHeartbeat(a, "p1", tCur, tPrev, tCur)
	a.Neighbors.Update(Heartbeat{ID: "p1", Timestamp: tCur})

	if !a.onProbation("p1") {
		t.Fatal("expected peer returning from Dead to enter probation")
	}
	if stats := a.SelfHealStats(); stats.ProbationsStarted != 1 || stats.Readmissions != 1 {
		t.Fatalf("unexpected stats on Dead return: %+v", stats)
	}

	// 6 on-time heartbeats with zero agreements -> still on probation.
	for i := 0; i < 6; i++ {
		tPrev = tCur
		tCur = tCur.Add(200 * time.Millisecond)
		a.SelfHeal.noteHeartbeat(a, "p1", tCur, tPrev, tCur)
		a.Neighbors.Update(Heartbeat{ID: "p1", Timestamp: tCur})
		if !a.onProbation("p1") {
			t.Fatalf("probation ended early at heartbeat %d without agreements", i+1)
		}
	}

	// Earn 3 agreements, then deliver an on-time heartbeat -> re-admitted.
	for i := 0; i < probationAgreements; i++ {
		a.Trust.Reinforce("p1", 0.1, 0.1)
	}
	tPrev = tCur
	tCur = tCur.Add(200 * time.Millisecond)
	a.SelfHeal.noteHeartbeat(a, "p1", tCur, tPrev, tCur)
	a.Neighbors.Update(Heartbeat{ID: "p1", Timestamp: tCur})

	if a.onProbation("p1") {
		t.Fatal("expected probation to complete after required heartbeats and agreements")
	}
	if a.SelfHealStats().ProbationsCompleted != 1 {
		t.Fatalf("ProbationsCompleted = %d, want 1", a.SelfHealStats().ProbationsCompleted)
	}
}

func TestProbationCapsPlannerTrustWithoutEditingTable(t *testing.T) {
	a := New("self", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond).
		WithWorldModel().
		WithPlanner().
		WithSelfHealing()

	for i := 0; i < 12; i++ {
		a.Trust.Reinforce("p1", 0.1, 0.1)
	}
	earned := a.Trust.TrustOf("p1")
	if earned <= initialTrust {
		t.Fatalf("expected earned trust > initialTrust (%v), got %v", initialTrust, earned)
	}

	t0 := time.Unix(1000, 0)
	a.SelfHeal.noteHeartbeat(a, "p1", t0, time.Time{}, t0)
	a.Neighbors.Update(Heartbeat{ID: "p1", Status: "CALM", Timestamp: t0})

	// Return after deadAfter -> enters probation.
	tRet := t0.Add(10 * time.Second)
	a.SelfHeal.noteHeartbeat(a, "p1", tRet, t0, tRet)
	a.Neighbors.Update(Heartbeat{ID: "p1", Status: "CALM", Timestamp: tRet})
	a.refreshAffordances("p1", tRet)

	if nb, ok := a.Neighbors.Get("p1"); !ok || nb.Affordances.Has(Trusted) {
		t.Fatal("expected Trusted affordance withheld while on probation")
	}

	in := a.planInputs(tRet)
	if got := in.Trust["p1"]; got > initialTrust {
		t.Fatalf("planInputs Trust[p1] = %v, want <= %v during probation", got, initialTrust)
	}
	if got := a.Trust.TrustOf("p1"); got != earned {
		t.Fatalf("TrustTable was mutated: got %v, want %v", got, earned)
	}
}

func TestSlowPeerGetsAdaptiveStaleWindow(t *testing.T) {
	a := New("self", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond). // base StaleThreshold = 1.2s
		WithSelfHealing()

	t0 := time.Unix(1000, 0)
	var prev time.Time
	for i := 0; i <= minGapSamples; i++ {
		ts := t0.Add(time.Duration(i) * 1600 * time.Millisecond)
		a.SelfHeal.noteHeartbeat(a, "slow", ts, prev, ts)
		a.Neighbors.Update(Heartbeat{ID: "slow", Timestamp: ts})
		prev = ts
	}

	wantMin := 3 * 1600 * time.Millisecond
	if got := a.staleFor("slow"); got < wantMin {
		t.Fatalf("staleFor(slow) = %v, want >= %v", got, wantMin)
	}
	if !a.peerAlive("slow", prev.Add(3*time.Second)) {
		t.Fatal("expected slow peer to stay alive within adapted stale window")
	}
}

func TestStaleWindowCapped(t *testing.T) {
	a := New("self", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond). // base StaleThreshold = 1.2s
		WithSelfHealing()

	ts := time.Unix(1000, 0)
	a.SelfHeal.noteHeartbeat(a, "p1", ts, time.Time{}, ts)
	// First ramp up EWMA via admissible gaps (<= 2*staleFor), then feed huge gaps.
	for i := 0; i < 3; i++ {
		prev := ts
		ts = ts.Add(2300 * time.Millisecond)
		a.SelfHeal.noteHeartbeat(a, "p1", ts, prev, ts)
	}
	for i := 0; i < 20; i++ {
		prev := ts
		ts = ts.Add(12 * time.Second)
		a.SelfHeal.noteHeartbeat(a, "p1", ts, prev, ts)
	}

	maxCap := time.Duration(maxSilentFactor) * a.StaleThreshold
	if got := a.staleFor("p1"); got > maxCap {
		t.Fatalf("staleFor = %v, exceeded cap %v", got, maxCap)
	}
	if got := a.staleFor("p1"); got != maxCap {
		t.Fatalf("staleFor = %v, want cap %v", got, maxCap)
	}
}

func TestNoSelfHealingMeansLegacyLiveness(t *testing.T) {
	a := New("self", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond)

	if a.SelfHeal != nil {
		t.Fatal("expected SelfHeal to be nil by default")
	}
	if a.staleFor("p1") != a.StaleThreshold {
		t.Fatalf("staleFor = %v, want StaleThreshold %v", a.staleFor("p1"), a.StaleThreshold)
	}
	if a.onProbation("p1") {
		t.Fatal("expected onProbation == false without self-healing")
	}
	if got := a.SelfHealStats(); got != (SelfHealStats{}) {
		t.Fatalf("expected zero SelfHealStats, got %+v", got)
	}

	now := time.Now()
	a.Neighbors.Update(Heartbeat{ID: "p1", Timestamp: now.Add(-500 * time.Millisecond)})
	if a.peerAlive("p1", now) != a.Neighbors.IsAlive("p1", a.StaleThreshold) {
		t.Fatal("peerAlive disagreed with Neighbors.IsAlive for live peer")
	}

	a.Neighbors.Update(Heartbeat{ID: "p1", Timestamp: now.Add(-2 * time.Second)})
	if a.peerAlive("p1", now) != a.Neighbors.IsAlive("p1", a.StaleThreshold) {
		t.Fatal("peerAlive disagreed with Neighbors.IsAlive for stale peer")
	}
}

type StaticSensorStub struct {
	val float64
}

func (s *StaticSensorStub) Read() float64 { return s.val }
