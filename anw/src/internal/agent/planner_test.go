package agent

import (
	"strings"
	"testing"
	"time"
)

// ── Milestone 9 property tests ──────────────────────────────────────
//
// Named in the house style: each asserts a DESIGN DECISION, not an
// output value. A test here failing should read as "the system stopped
// obeying a stated invariant," not "a number changed."

// planInputsFor builds a minimal, fully-specified input snapshot. Every
// field is set explicitly so a test never accidentally depends on a
// zero value meaning something.
func planInputsFor(self EntityID, now time.Time, subjects ...EntityID) planInputs {
	in := planInputs{
		Self:       self,
		Now:        now,
		SelfStatus: StatusCalm,
		Entities:   append([]EntityID{self}, subjects...),
		Advisories: map[EntityID]Advisory{},
		Trust:      map[EntityID]float64{},
		FirstHand:  map[EntityID]bool{},
		Alerted:    map[EntityID]bool{},
	}
	for _, id := range in.Entities {
		in.Advisories[id] = Advisory{AdviseIgnore, "test default"}
		in.Trust[id] = initialTrust
	}
	return in
}

// ── Invariant 1: an agent plans only for itself ─────────────────────

func TestPlanNeverNamesAnotherExecutor(t *testing.T) {
	p := NewPlanner("self")
	now := time.Now()

	in := planInputsFor("self", now, "b", "c")
	in.SelfStatus = StatusAlert // drive a real goal so plans actually commit
	in.Advisories["b"] = Advisory{AdviseEscalate, "b alert"}
	in.Advisories["c"] = Advisory{AdviseVerify, "c unknown"}

	for i := 0; i < 10; i++ {
		in.Now = now.Add(time.Duration(i) * time.Second)
		for _, plan := range p.Plan(in) {
			if plan.Executor != "self" {
				t.Fatalf("plan about %s names executor %q — an agent may only plan for itself",
					plan.Subject, plan.Executor)
			}
		}
	}
}

// ── Invariant 4: divergence is correct, not drift ───────────────────

func TestTwoAgentsMayPlanDifferently(t *testing.T) {
	now := time.Now()

	// Same subject, same moment, different local evidence — exactly the
	// situation Milestone 8's no-belief-fusion principle says must be
	// allowed to produce different answers.
	pa := NewPlanner("a")
	ina := planInputsFor("a", now, "x")
	ina.SelfStatus = StatusAlert
	ina.Advisories["x"] = Advisory{AdviseEscalate, "x alert"}
	ina.Trust["x"] = 0.9
	ina.FirstHand["x"] = true

	pb := NewPlanner("b")
	inb := planInputsFor("b", now, "x")
	inb.SelfStatus = StatusCalm
	inb.Advisories["x"] = Advisory{AdviseIgnore, "x looks fine from here"}

	planA := pa.Plan(ina)["x"]
	planB := pb.Plan(inb)["x"]

	if planA.Action == planB.Action {
		t.Errorf("both agents chose %s — this test is not exercising divergence", planA.Action)
	}
	// Neither is wrong. Nothing in the codebase reconciles them, and
	// nothing should.
	if planA.Explanation == "" || planB.Explanation == "" {
		t.Error("both divergent plans must still be explainable")
	}
}

// ── Invariant 5: a partitioned agent still plans ────────────────────

func TestPartitionedAgentStillPlans(t *testing.T) {
	p := NewPlanner("self")
	now := time.Now()

	// Total partition: no peers at all, only this agent's own trouble.
	in := planInputsFor("self", now)
	in.SelfStatus = StatusAlert
	in.SelfHasActiveEvent = true

	plans := p.Plan(in)
	self, ok := plans["self"]
	if !ok {
		t.Fatal("a partitioned agent produced no plan for itself — partition must degrade, never stall")
	}
	if self.Action == ActNone {
		t.Errorf("a partitioned agent in ALERT should still act on its own state, got %s: %s",
			self.Action, self.Explanation)
	}
	if self.Goal != GoalStaySound {
		t.Errorf("goal = %s, want stay_sound", self.Goal)
	}
}

// ── Decision 3: the trust re-gate ───────────────────────────────────

func TestUntrustedAlertCannotEscalate(t *testing.T) {
	p := NewPlanner("self")
	now := time.Now()

	in := planInputsFor("self", now, "liar")
	in.SelfStatus = StatusAlert
	// Everything an attacker controls says "escalate": the peer asserts
	// ALERT, and this agent even has first-hand grounds. The ONE thing
	// the attacker cannot forge is having earned trust.
	in.Advisories["liar"] = Advisory{AdviseEscalate, "liar is currently ALERT"}
	in.Alerted["liar"] = true
	in.FirstHand["liar"] = true
	in.Trust["liar"] = minTrust

	for i := 0; i < 40; i++ {
		in.Now = now.Add(time.Duration(i) * time.Second)
		plan := p.Plan(in)["liar"]
		if plan.Action == ActEscalate {
			t.Fatalf("tick %d: an untrusted peer's ALERT drove an irreversible action: %s", i, plan.Explanation)
		}
	}
}

func TestTrustDowngradeIsRecordedNotSilent(t *testing.T) {
	// The demotion must be VISIBLE in the plan's explanation — a silent
	// downgrade would be indistinguishable from the advisory never
	// having said escalate at all.
	adv, downgraded := regateAdvisory(
		Advisory{AdviseEscalate, "b is currently ALERT"}, 0.2, false)

	if !downgraded {
		t.Fatal("an escalate from an untrusted peer must be downgraded")
	}
	if adv.Recommendation != AdviseVerify {
		t.Errorf("downgraded to %q, want %q", adv.Recommendation, AdviseVerify)
	}
	if !strings.Contains(adv.Explanation, "downgraded") {
		t.Errorf("explanation %q does not record the downgrade", adv.Explanation)
	}

	// A trusted peer's escalate passes through untouched.
	if _, d := regateAdvisory(Advisory{AdviseEscalate, "x"}, 0.9, true); d {
		t.Error("a trusted peer's escalate must not be downgraded")
	}
}

// ── Decision 4: first-hand evidence for irreversible action ─────────

func TestGossipAloneCannotEscalate(t *testing.T) {
	p := NewPlanner("self")
	now := time.Now()

	in := planInputsFor("self", now, "rumour")
	in.SelfStatus = StatusAlert
	// A fully trusted peer asserting ALERT — the trust gate passes
	// cleanly. What is missing is the other gate: this agent has no
	// first-hand grounds of its own.
	in.Advisories["rumour"] = Advisory{AdviseEscalate, "rumour is currently ALERT"}
	in.Alerted["rumour"] = true
	in.Trust["rumour"] = 0.95
	in.FirstHand["rumour"] = false

	for i := 0; i < 40; i++ {
		in.Now = now.Add(time.Duration(i) * time.Second)
		plan := p.Plan(in)["rumour"]
		if plan.Action == ActEscalate {
			t.Fatalf("tick %d: a second-hand claim alone reached the irreversible action: %s",
				i, plan.Explanation)
		}
	}
}

func TestFirstHandEvidenceReachesEscalation(t *testing.T) {
	// The positive control for the two tests above: with BOTH gates
	// satisfied, escalation must actually be reachable. Without this,
	// the two negative tests could pass simply because ActEscalate is
	// dead code.
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "real")
	in.SelfStatus = StatusAlert
	in.Advisories["real"] = Advisory{AdviseEscalate, "real is currently ALERT"}
	in.Alerted["real"] = true
	in.Trust["real"] = 0.95
	in.FirstHand["real"] = true

	escalated := false
	for i := 0; i < 60 && !escalated; i++ {
		in.Now = base.Add(time.Duration(i) * time.Second)
		if p.Plan(in)["real"].Action == ActEscalate {
			escalated = true
		}
	}
	if !escalated {
		t.Fatal("a trusted peer with first-hand evidence never reached escalation — the gated action is unreachable, which would make the gate tests vacuous")
	}
}

// ── The ladder is a progression ─────────────────────────────────────

func TestLadderProgressesRatherThanRepeating(t *testing.T) {
	// A cheapest-first, first-match-wins ladder would otherwise pick the
	// same cheap rung forever and starve everything above it.
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "stuck")
	in.SelfStatus = StatusAlert
	in.Advisories["stuck"] = Advisory{AdviseEscalate, "stuck is currently ALERT"}
	in.Alerted["stuck"] = true
	in.Trust["stuck"] = 0.95
	in.FirstHand["stuck"] = true

	seen := map[Action]bool{}
	for i := 0; i < 60; i++ {
		in.Now = base.Add(time.Duration(i) * time.Second)
		seen[p.Plan(in)["stuck"].Action] = true
	}

	for _, want := range []Action{ActRecordEvidence, ActObserveCloser, ActEscalate} {
		if !seen[want] {
			t.Errorf("ladder never reached %s across 60 ticks — cheap rungs are starving expensive ones", want)
		}
	}
}

// ── Decision 5: dwell and preemption ────────────────────────────────

func TestDwellTimePreventsPerTickThrash(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.SelfStatus = StatusAlert
	in.Advisories["b"] = Advisory{AdviseVerify, "b uncertain"}

	first := p.Plan(in)["b"]
	if first.Action == ActNone {
		t.Fatal("test premise broken: expected a real commitment on the first tick")
	}

	// Within the dwell window the commitment must hold, even though the
	// planner is asked again on every tick.
	for i := 1; i < minDwellTicks; i++ {
		in.Now = base.Add(time.Duration(i) * 10 * time.Millisecond)
		got := p.Plan(in)["b"]
		if got.Action != first.Action || !got.Committed.Equal(first.Committed) {
			t.Fatalf("tick %d: plan changed inside the dwell window (%s -> %s)",
				i, first.Action, got.Action)
		}
	}
}

func TestEqualPriorityDoesNotPreempt(t *testing.T) {
	// Ties keep the incumbent. Without this rule a planner with two
	// equally-urgent subjects would oscillate between them forever.
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.SelfStatus = StatusAlert
	in.Advisories["b"] = Advisory{AdviseVerify, "b uncertain"}

	first := p.Plan(in)["b"]

	// Same goal (same priority) still unsatisfied on the next tick.
	in.Now = base.Add(10 * time.Millisecond)
	second := p.Plan(in)["b"]

	if !second.Committed.Equal(first.Committed) {
		t.Errorf("an equal-priority goal preempted the incumbent (committed %v -> %v)",
			first.Committed, second.Committed)
	}
}

func TestStrictEscalationPreempts(t *testing.T) {
	// The complement of the tie rule: a STRICTLY higher-priority goal
	// must be able to break dwell, or an agent could be stuck watching a
	// peer while its own state fell apart.
	p := NewPlanner("self")
	base := time.Now()

	// Start on the lower-priority goal.
	in := planInputsFor("self", base, "b")
	in.Advisories["b"] = Advisory{AdviseVerify, "b uncertain"}
	first := p.Plan(in)["b"]
	if first.Goal != GoalResolveUncertainty {
		t.Fatalf("test premise broken: goal = %s, want resolve_uncertainty", first.Goal)
	}

	// Now this agent itself goes into ALERT — strictly higher priority.
	in.Now = base.Add(10 * time.Millisecond)
	in.SelfStatus = StatusAlert
	second := p.Plan(in)["b"]

	if second.Goal != GoalStaySound {
		t.Errorf("goal = %s, want stay_sound to preempt inside the dwell window", second.Goal)
	}
}

// ── Every plan expires ──────────────────────────────────────────────

func TestEveryPlanExpires(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.SelfStatus = StatusAlert
	in.Advisories["b"] = Advisory{AdviseVerify, "b uncertain"}

	for i := 0; i < 30; i++ {
		in.Now = base.Add(time.Duration(i) * time.Second)
		for _, plan := range p.Plan(in) {
			if plan.Action == ActNone {
				continue
			}
			if plan.ExpiresAt.IsZero() {
				t.Fatalf("%s committed with no expiry", plan.Action)
			}
			if !plan.ExpiresAt.After(plan.Committed) {
				t.Fatalf("%s expires at or before it was committed", plan.Action)
			}
		}
	}
}

func TestExpiredPlanRevertsToNone(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.SelfStatus = StatusAlert
	in.Advisories["b"] = Advisory{AdviseVerify, "b uncertain"}

	first := p.Plan(in)["b"]
	if first.Action == ActNone {
		t.Fatal("test premise broken: wanted a real commitment")
	}

	// Long after everything has lapsed, with the motivating goal gone.
	in.Now = base.Add(10 * time.Minute)
	in.SelfStatus = StatusCalm
	in.Advisories["b"] = Advisory{AdviseIgnore, "b fine now"}

	got := p.Plan(in)["b"]
	if got.Action != ActNone {
		t.Errorf("plan = %s after expiry, want none", got.Action)
	}
}

// ── Decision 6: the action budget ───────────────────────────────────

func TestActionBudgetBoundsChurnUnderFloods(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	// A flood of ROTATING IDENTITIES — the worst case, since each fresh
	// identity arrives with no trust history to hold against it.
	var subjects []EntityID
	for i := 0; i < 200; i++ {
		subjects = append(subjects, EntityID("attacker-"+string(rune('a'+i%26))+string(rune('a'+i/26))))
	}

	in := planInputsFor("self", base, subjects...)
	in.SelfStatus = StatusAlert
	for _, id := range subjects {
		in.Advisories[id] = Advisory{AdviseEscalate, "flood"}
		in.Alerted[id] = true
		in.FirstHand[id] = true
		in.Trust[id] = 0.95
	}

	acted := 0
	for i := 0; i < 5; i++ {
		in.Now = base.Add(time.Duration(i) * 100 * time.Millisecond)
		for _, plan := range p.Plan(in) {
			if plan.Action != ActNone && plan.Committed.Equal(in.Now) {
				acted++
			}
		}
	}

	if acted > planBudgetActions {
		t.Errorf("committed %d actions inside one window, budget is %d — an attacker converted cheap advisories into unbounded action churn",
			acted, planBudgetActions)
	}
}

func TestEscalationHasItsOwnScarcerBudget(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	var subjects []EntityID
	for i := 0; i < 20; i++ {
		subjects = append(subjects, EntityID("peer-"+string(rune('a'+i))))
	}
	in := planInputsFor("self", base, subjects...)
	in.SelfStatus = StatusAlert
	for _, id := range subjects {
		in.Advisories[id] = Advisory{AdviseEscalate, "all alerting"}
		in.Alerted[id] = true
		in.FirstHand[id] = true
		in.Trust[id] = 0.95
	}

	escalations := 0
	for i := 0; i < 60; i++ {
		in.Now = base.Add(time.Duration(i) * time.Second)
		for _, plan := range p.Plan(in) {
			if plan.Action == ActEscalate && plan.Committed.Equal(in.Now) {
				escalations++
			}
		}
	}

	// 60s spans two budget windows, so a small multiple of the per-window
	// allowance is expected; what must NOT happen is one escalation per
	// alerting peer.
	if escalations > planEscalateBudget*4 {
		t.Errorf("committed %d escalations, per-window allowance is %d — the irreversible action is not scarce",
			escalations, planEscalateBudget)
	}
}

func TestBudgetExhaustionIsExplained(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	var subjects []EntityID
	for i := 0; i < 50; i++ {
		subjects = append(subjects, EntityID("peer-"+string(rune('a'+i%26))+string(rune('0'+i/26))))
	}
	in := planInputsFor("self", base, subjects...)
	in.SelfStatus = StatusAlert
	for _, id := range subjects {
		in.Advisories[id] = Advisory{AdviseVerify, "many uncertain peers"}
	}

	found := false
	for _, plan := range p.Plan(in) {
		if strings.Contains(plan.Explanation, "BUDGET EXHAUSTED") {
			found = true
			break
		}
	}
	if !found {
		t.Error("a saturated agent must say so — no plan named budget exhaustion")
	}
}

// ── Decision 8: one pass, never a fixed point ───────────────────────

func TestPlanningIsOnePassNotAFixedPoint(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b", "c", "d")
	in.SelfStatus = StatusAlert
	for _, id := range []EntityID{"b", "c", "d"} {
		in.Advisories[id] = Advisory{AdviseVerify, "uncertain"}
	}

	before := p.tick
	p.Plan(in)
	if p.tick != before+1 {
		t.Errorf("one Plan call advanced the tick counter by %d, want 1 — the planner re-entered itself",
			p.tick-before)
	}

	// Every subject must receive exactly one plan per pass.
	plans := p.Plan(in)
	if len(plans) != len(in.Entities) {
		t.Errorf("got %d plans for %d entities — a pass must produce exactly one commitment per subject",
			len(plans), len(in.Entities))
	}
}

// ── Explainability ──────────────────────────────────────────────────

func TestPlanExplanationNeverEmpty(t *testing.T) {
	p := NewPlanner("self")
	base := time.Now()

	// Sweep a wide variety of situations, including ones no ladder rung
	// applies to, since the empty-explanation risk is highest on the
	// fall-through paths.
	for i, adv := range []string{AdviseEscalate, AdviseVerify, AdviseWatch, AdviseIgnore, AdviseUnknown} {
		for _, status := range []Status{StatusCalm, StatusWatching, StatusAlert} {
			in := planInputsFor("self", base.Add(time.Duration(i)*time.Second), "b")
			in.SelfStatus = status
			in.Advisories["b"] = Advisory{adv, "situation"}

			for _, plan := range p.Plan(in) {
				if strings.TrimSpace(plan.Explanation) == "" {
					t.Fatalf("advisory=%s status=%s produced a plan (%s) with no explanation",
						adv, status, plan.Action)
				}
			}
		}
	}
}

func TestActNoneIsLoggedAsAPlan(t *testing.T) {
	// "I considered this and chose to do nothing, because X" — inaction
	// must be auditable, or a planner that only records when it acts is
	// unfalsifiable.
	p := NewPlanner("self")
	now := time.Now()

	in := planInputsFor("self", now, "b") // everything calm and ignorable
	plans := p.Plan(in)

	plan, ok := plans["b"]
	if !ok {
		t.Fatal("a quiet subject received no plan at all — inaction must still be recorded")
	}
	if plan.Action != ActNone {
		t.Fatalf("action = %s, want none for a fully quiet situation", plan.Action)
	}
	if plan.Explanation == "" {
		t.Error("ActNone must carry a reason")
	}

	// And it must be retrievable afterwards, not merely returned once.
	stored, ok := p.Current("b")
	if !ok || stored.Action != ActNone {
		t.Error("ActNone was not retained as a committed plan")
	}
}

// ── Budget accounting unit checks ───────────────────────────────────

func TestActionBudgetWindowRolls(t *testing.T) {
	b := actionBudget{window: time.Minute, limit: 2, escalateLimit: 1}
	base := time.Now()

	if !b.spend(ActObserveCloser, base) || !b.spend(ActObserveCloser, base) {
		t.Fatal("budget rejected spends inside its limit")
	}
	if b.spend(ActObserveCloser, base) {
		t.Error("budget allowed a third spend past a limit of 2")
	}

	// Once the window rolls past, the allowance returns.
	if !b.spend(ActObserveCloser, base.Add(2*time.Minute)) {
		t.Error("budget did not replenish after its window elapsed")
	}
}

func TestActNoneIsAlwaysFree(t *testing.T) {
	// A saturated agent must still be able to commit "do nothing" —
	// otherwise budget exhaustion would leave subjects with no plan at
	// all, which is exactly the silent inertness decision 6 forbids.
	b := actionBudget{window: time.Minute, limit: 0, escalateLimit: 0}
	if !b.spend(ActNone, time.Now()) {
		t.Error("ActNone must never be charged to the budget")
	}
}
