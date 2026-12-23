package agent

import (
	"math"
	"testing"
	"time"
)

// A familiar pattern may be discounted by at most familiarityMaxDiscount.
// Twin agents see the same stream; only one has memory suppression.
func TestMemoryDiscountDoesNotCompoundAcrossTicks(t *testing.T) {
	mk := func(suppress bool) *Agent {
		a := New("n", nil, time.Second)
		a.WithEvents()
		if suppress {
			a.WithMemorySuppress()
			for _, k := range []EventType{EventNormal, EventPlateau, EventSustainedSpike, EventGradualDrift} {
				for i := 0; i < 400; i++ {
					a.LongTerm.Record(k, float64(i%11)/10, time.Unix(int64(i*i), 0))
				}
			}
		}
		return a
	}
	plain, sup := mk(false), mk(true)
	base := time.Unix(1e6, 0)
	worst := 1.0
	for i := 0; i < 80; i++ {
		v := 10.0
		if i >= 20 {
			v = 15.5
		}
		o := Observation{Timestamp: base.Add(time.Duration(i) * time.Second), Value: v}
		plain.State.Observe(o)
		sup.State.Observe(o)
		if plain.State.DangerScore > 0.05 {
			worst = math.Min(worst, sup.State.DangerScore/plain.State.DangerScore)
		}
	}
	if worst < 1-familiarityMaxDiscount-1e-9 {
		t.Fatalf("suppressed danger fell to %.3f of undiscounted; documented floor is %.2f", worst, 1-familiarityMaxDiscount)
	}
}

// Trust must relax on the documented half-life no matter how often
// DecayStale is called.
func TestTrustDecayIsIndependentOfCallRate(t *testing.T) {
	run := func(calls int) float64 {
		tt := NewTrustTable()
		tt.scores["p"] = minTrust
		t0 := time.Unix(1e6, 0)
		tt.lastInteraction["p"] = t0
		for i := 1; i <= calls; i++ {
			tt.DecayStale(t0.Add(reputationHalfLife * time.Duration(i) / time.Duration(calls)))
		}
		return tt.TrustOf("p")
	}
	once, often := run(1), run(300)
	if math.Abs(once-often) > 1e-6 {
		t.Fatalf("after one half-life: 1 call -> %.4f, 300 calls -> %.4f", once, often)
	}
}

// An attack must not make an agent doubt the sensor that is reporting it.
func TestAnomalyDoesNotRaiseLocalUncertainty(t *testing.T) {
	var s State
	base := time.Unix(1e6, 0)
	sensor := NewSeededSyntheticSensor(10, 0.5, 0, 0, 3)
	for i := 0; i < 40; i++ {
		s.Observe(Observation{Timestamp: base.Add(time.Duration(i) * time.Second), Value: sensor.Read()})
	}
	before := s.localUncertainty()
	for i := 40; i < 50; i++ { // erratic attack traffic
		s.Observe(Observation{Timestamp: base.Add(time.Duration(i) * time.Second), Value: 16 + float64(i%5)*6})
	}
	if after := s.localUncertainty(); after > before+0.05 {
		t.Fatalf("uncertainty rose from %.3f to %.3f because of the anomaly itself", before, after)
	}
}

// Throttling saves bandwidth; it must not look like death.
func TestThrottledSelfHealingAgentStillProvesItIsAlive(t *testing.T) {
	now := time.Unix(1e6, 0)
	SetClock(func() time.Time { return now })
	defer SetClock(nil)
	a := plannerTestAgent("self").WithSelfHealing()
	a.Planner.throttledUntil = now.Add(time.Minute)
	last, worst, sent := now, time.Duration(0), 0
	beats := 0
	for now.Before(a.Planner.throttledUntil) {
		n := len(a.outboundLog)
		a.StepHeartbeat()
		beats++
		if len(a.outboundLog) > n {
			if g := now.Sub(last); g > worst {
				worst = g
			}
			last, sent = now, sent+1
		}
		now = now.Add(a.StaleThreshold / 6)
	}
	if sent == 0 || worst >= a.StaleThreshold {
		t.Fatalf("sent %d of %d beats, longest gap %s, peers give up after %s", sent, beats, worst, a.StaleThreshold)
	}
	if sent*2 > beats {
		t.Fatalf("throttling saved too little: %d of %d beats sent", sent, beats)
	}
}

func judgeSensors(rec string, subjectDanger, otherDanger float64) Verdict {
	r := NewReflector("self")
	t0 := time.Unix(1e6, 0)
	r.Record(Plan{Subject: "p", Action: ActRecordEvidence, Goal: GoalStaySound}, nil, Advisory{Recommendation: rec}, t0)
	known := map[EntityID]bool{"p": true, "q": true}
	for i := 0; i < 20; i++ {
		// The subject is in ALERT when the commitment is made, as it
		// always is for an escalate-grade concern.
		r.Observe(map[EntityID]bool{"p": i < 2}, nil, known)
		r.ObserveSensors(map[EntityID]float64{"p": subjectDanger, "q": otherDanger})
	}
	r.Resolve(reflectInputs{Now: t0.Add(verdictWindow), Linked: func(a, b EntityID) bool { return true }})
	return r.Resolved()[0].Verdict
}

func TestSensorEvidenceCanJudgeInAFullyConnectedMesh(t *testing.T) {
	for _, c := range []struct {
		name           string
		rec            string
		subject, other float64
		want           Verdict
	}{
		{"two sensors agree", AdviseEscalate, 0.8, 0.8, VerdictBorneOut},
		{"only the subject says so", AdviseEscalate, 0.9, 0.05, VerdictUnknown},
		{"alarm never backed by the subject's own sensor", AdviseEscalate, 0.05, 0.05, VerdictFalsified},
		{"someone else's trouble does not vouch for the subject", AdviseEscalate, 0.05, 0.9, VerdictFalsified},
		{"uncertainty is still not falsifiable", AdviseVerify, 0.05, 0.05, VerdictUnknown},
	} {
		if got := judgeSensors(c.rec, c.subject, c.other); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// Liveness must use the receiver's clock: real machines disagree on time.
func TestSkewedPeerClockDoesNotLookDead(t *testing.T) {
	now := time.Unix(1e6, 0)
	SetClock(func() time.Time { return now })
	defer SetClock(nil)
	a := plannerTestAgent("self").WithSelfHealing()
	for i := 0; i < 5; i++ {
		a.Deliver(Heartbeat{ID: "p", Status: "CALM", Timestamp: now.Add(-10 * time.Minute), ReceivedAt: now})
		now = now.Add(a.StaleThreshold / 6)
	}
	if !a.PeerAlive("p") {
		t.Fatal("a live peer whose clock is 10 minutes slow was declared not alive")
	}
}
