package agent

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestBitplaneProjectionDeterministicAndDistinct(t *testing.T) {
	in1 := BitplaneInputs{
		SelfStatus:        StatusAlert,
		EventType:         EventSustainedSpike,
		LocalUncertainty:  0.25,
		SubjectAffordance: Reachable | Alerted | Trusted,
		Goal:              GoalStaySound,
		Action:            ActEscalate,
		FirstHand:         true,
		RawAdvisory:       AdviseEscalate,
		EffectiveAdvisory: AdviseEscalate,
	}
	in2 := in1
	in2.Action = ActWithholdTrust
	in2.Probation = true

	bp1a := ProjectBitplane(in1)
	bp1b := ProjectBitplane(in1)
	bp2 := ProjectBitplane(in2)

	if bp1a != bp1b {
		t.Fatalf("projection not deterministic: %x vs %x", bp1a, bp1b)
	}
	if bp1a == bp2 {
		t.Fatalf("expected distinct bitplanes for different actions/probation, both=%x", bp1a)
	}
}

func TestChronologicalBitplaneSlicesAndNearestMatch(t *testing.T) {
	e := NewExplainer("node-0")
	t0 := time.Unix(1000, 0)
	p := Plan{
		Subject:     "node-1",
		Executor:    "node-0",
		Goal:        GoalResolveUncertainty,
		Action:      ActRequestCorroboration,
		Committed:   t0,
		Explanation: "test",
	}

	bp0 := ProjectBitplane(BitplaneInputs{Goal: GoalResolveUncertainty, Action: ActRequestCorroboration, RawAdvisory: AdviseVerify, EffectiveAdvisory: AdviseVerify})
	bp1 := ProjectBitplane(BitplaneInputs{Goal: GoalResolveUncertainty, Action: ActRequestCorroboration, RawAdvisory: AdviseVerify, EffectiveAdvisory: AdviseVerify, SilentPeers: 1})

	e.RecordDecision(p, bp0, "tree-1", false, 0)
	e.NoteTickBitplane(bp1)
	e.ResolveOutcome("node-1", ActRequestCorroboration, t0, VerdictBorneOut, false)

	tr := e.Traces()
	if len(tr) != 1 || len(tr[0].Slices) != 2 {
		t.Fatalf("expected 1 trace with 2 chronological slices, got %+v", tr)
	}

	m, dist, ok := e.NearestMatch([]uint64{bp0, bp1})
	if !ok || m.ID != 1 || dist != 0 {
		t.Fatalf("expected exact nearest match #1 dist=0, got ok=%v id=%d dist=%d", ok, m.ID, dist)
	}
}

func TestConflictMaskSuppressesBiasOscillation(t *testing.T) {
	e := NewExplainer("node-0")
	t0 := time.Unix(1000, 0)
	bp := ProjectBitplane(BitplaneInputs{Goal: GoalResolveUncertainty, Action: ActWithholdTrust, RawAdvisory: AdviseEscalate, EffectiveAdvisory: AdviseVerify})

	p1 := Plan{Subject: "node-2", Executor: "node-0", Goal: GoalResolveUncertainty, Action: ActWithholdTrust, Committed: t0}
	e.RecordDecision(p1, bp, "tree-1", false, 0)
	out1 := e.ResolveOutcome("node-2", ActWithholdTrust, t0, VerdictBorneOut, false)
	if out1 != OutcomePositive {
		t.Fatalf("expected OutcomePositive, got %v", out1)
	}
	if got := e.ActionBias(ActWithholdTrust); math.Abs(got-biasStep) > 1e-12 {
		t.Fatalf("expected bias=%v after positive outcome, got %v", biasStep, got)
	}

	// Same bitplane slice, opposite environmental outcome -> PDV-SSE conflict mask freezes bias.
	t1 := t0.Add(10 * time.Second)
	p2 := Plan{Subject: "node-3", Executor: "node-0", Goal: GoalResolveUncertainty, Action: ActWithholdTrust, Committed: t1}
	e.RecordDecision(p2, bp, "tree-2", false, 0)
	out2 := e.ResolveOutcome("node-3", ActWithholdTrust, t1, VerdictFalsified, false)
	if out2 != OutcomeNegative {
		t.Fatalf("expected OutcomeNegative, got %v", out2)
	}
	if got := e.ActionBias(ActWithholdTrust); math.Abs(got-biasStep) > 1e-12 {
		t.Fatalf("conflict should freeze bias at %v, got %v", biasStep, got)
	}
	for _, tr := range e.Traces() {
		if tr.Mask != TraceConflict {
			t.Fatalf("expected trace #%d to be masked TraceConflict, got %v", tr.ID, tr.Mask)
		}
	}
	if _, _, ok := e.NearestMatch([]uint64{bp}); ok {
		t.Fatal("expected conflicted traces to be excluded from NearestMatch")
	}
}

func TestActionBiasBounded(t *testing.T) {
	e := NewExplainer("node-0")
	t0 := time.Unix(1000, 0)
	for i := 0; i < 20; i++ {
		ts := t0.Add(time.Duration(i) * time.Second)
		// Distinct bitplane slices each time so they don't conflict.
		bp := uint64(i) << 40
		p := Plan{Subject: "node-1", Executor: "node-0", Goal: GoalStaySound, Action: ActRecordEvidence, Committed: ts}
		e.RecordDecision(p, bp, "tree", false, 0)
		e.ResolveOutcome("node-1", ActRecordEvidence, ts, VerdictBorneOut, false)
	}
	if got := e.ActionBias(ActRecordEvidence); got > maxActionBias || got < -maxActionBias {
		t.Fatalf("ActionBias exceeded bounds [-%v, %v]: got %v", maxActionBias, maxActionBias, got)
	}
	if got := e.ActionBias(ActRecordEvidence); math.Abs(got-maxActionBias) > 1e-12 {
		t.Fatalf("expected saturated ActionBias=%v, got %v", maxActionBias, got)
	}
}

func TestAutoimmunityAuditAndTreeLog(t *testing.T) {
	a := New("node-0", &StaticSensorStub{val: 10}, 100*time.Millisecond).
		WithNetwork(nil, nil, 200*time.Millisecond).
		WithWorldModel().
		WithPlanner().
		WithReflection().
		WithSelfHealing().
		WithExplainability()

	for i := 0; i < 4; i++ {
		a.Trust.Reinforce("node-7", 0.9, 0.1)
	}
	a.Neighbors.Update(Heartbeat{ID: "node-7", Status: "ALERT", DangerScore: 0.9, Timestamp: time.Now()})
	a.refreshAffordances("node-7", time.Now())

	audit := a.AutoimmunityAudit()
	if !strings.Contains(audit, "AUTOIMMUNITY AUDIT (node-0)") || !strings.Contains(audit, "node-7") || !strings.Contains(audit, "disagree") {
		t.Fatalf("unexpected AutoimmunityAudit output:\n%s", audit)
	}

	// Trigger a planning pass and verify tree log + trace are recorded.
	a.plan()
	traces := a.Explainer.Traces()
	if len(traces) == 0 {
		t.Fatal("expected at least one recorded decision trace after plan()")
	}
	if !strings.Contains(traces[0].TreeLog, "DECISION TREE [node-0") || !strings.Contains(traces[0].TreeLog, "Bitplane: 0x") {
		t.Fatalf("unexpected TreeLog:\n%s", traces[0].TreeLog)
	}
}

func TestNoExplainabilityLeavesDefaultNil(t *testing.T) {
	a := New("node-0", &StaticSensorStub{val: 10}, 100*time.Millisecond)
	if a.Explainer != nil {
		t.Fatal("expected Explainer nil by default")
	}
}
