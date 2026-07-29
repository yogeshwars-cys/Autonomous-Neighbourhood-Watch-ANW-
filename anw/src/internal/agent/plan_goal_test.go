package agent

import (
	"testing"
	"time"
)

// ── Goal-set completeness ───────────────────────────────────────────
//
// These guard the hole a live run exposed: a trusted neighbour
// confirmed in trouble, while this agent is itself calm, once satisfied
// NO goal at all — AdviseEscalate is neither "verify" nor "unknown", so
// GoalResolveUncertainty ignored it, and GoalStaySound read only
// SelfStatus. The planner returned ActNone for exactly the situation a
// neighbourhood watch exists to notice.

func TestConfirmedTroubleNextDoorRaisesAGoal(t *testing.T) {
	now := time.Now()
	in := planInputsFor("self", now, "neighbour")
	in.SelfStatus = StatusCalm // this agent is perfectly fine
	in.Advisories["neighbour"] = Advisory{AdviseEscalate, "neighbour is currently ALERT"}
	in.Alerted["neighbour"] = true
	in.Trust["neighbour"] = 0.9
	in.FirstHand["neighbour"] = true

	goal, ok := selectGoal(in)
	if !ok {
		t.Fatal("a trusted, first-hand-confirmed alerting neighbour satisfied no goal at all")
	}
	if goal != GoalStaySound {
		t.Errorf("goal = %s, want stay_sound", goal)
	}
}

func TestUnconfirmedTroubleNextDoorDoesNotRaiseStaySound(t *testing.T) {
	// The widened predicate must not become a backdoor: it requires the
	// same two conditions the escalation gates impose, so an untrusted
	// or purely second-hand alert still must not raise it.
	now := time.Now()

	t.Run("untrusted peer", func(t *testing.T) {
		in := planInputsFor("self", now, "liar")
		in.SelfStatus = StatusCalm
		in.Advisories["liar"] = Advisory{AdviseEscalate, "liar is currently ALERT"}
		in.Alerted["liar"] = true
		in.Trust["liar"] = minTrust
		in.FirstHand["liar"] = true

		if in.unsatisfied(GoalStaySound) {
			t.Error("an untrusted peer's alert raised stay_sound")
		}
	})

	t.Run("no first-hand evidence", func(t *testing.T) {
		in := planInputsFor("self", now, "rumour")
		in.SelfStatus = StatusCalm
		in.Advisories["rumour"] = Advisory{AdviseEscalate, "rumour is currently ALERT"}
		in.Alerted["rumour"] = true
		in.Trust["rumour"] = 0.95
		in.FirstHand["rumour"] = false

		if in.unsatisfied(GoalStaySound) {
			t.Error("a second-hand claim raised stay_sound")
		}
	})
}

func TestCalmNetworkRaisesNoGoal(t *testing.T) {
	// The steady state: nothing wrong anywhere, so nothing to do. If
	// this ever starts raising a goal, every agent is burning budget for
	// no reason.
	now := time.Now()
	in := planInputsFor("self", now, "b", "c")
	for _, id := range []EntityID{"b", "c"} {
		in.Advisories[id] = Advisory{AdviseIgnore, "fine"}
		in.Trust[id] = 0.9
	}

	if goal, ok := selectGoal(in); ok {
		t.Errorf("a fully calm network raised goal %s", goal)
	}
}

func TestGoalPriorityOrderIsStrict(t *testing.T) {
	// The declaration order IS the priority order, and several rules
	// (strict escalation, tie-keeps-incumbent) depend on it being a
	// strict total order with no duplicates.
	seen := map[int]Goal{}
	for _, g := range allGoals {
		if other, dup := seen[g.Priority()]; dup {
			t.Errorf("%s and %s share priority %d", g, other, g.Priority())
		}
		seen[g.Priority()] = g
	}
	if len(allGoals) != len(seen) {
		t.Error("goal priorities are not unique")
	}
	if GoalStaySound.Priority() >= GoalResolveUncertainty.Priority() {
		t.Error("stay_sound must outrank resolve_uncertainty")
	}
}

func TestHigherPriorityGoalWinsSelection(t *testing.T) {
	now := time.Now()
	in := planInputsFor("self", now, "b")
	// Make BOTH stay_sound and resolve_uncertainty unsatisfied.
	in.SelfStatus = StatusAlert
	in.Advisories["b"] = Advisory{AdviseVerify, "b uncertain"}

	goal, ok := selectGoal(in)
	if !ok {
		t.Fatal("no goal selected")
	}
	if goal != GoalStaySound {
		t.Errorf("goal = %s, want the highest-priority unsatisfied goal (stay_sound)", goal)
	}
}

// ── Uncertainty is resolved by asking, not by staring ───────────────

func TestUncertaintyIsResolvedByAskingNotWatching(t *testing.T) {
	// A 30-node live run showed the whole action budget under
	// GoalResolveUncertainty going to ActObserveCloser — which resolves
	// nothing, since a direct peer already sends every heartbeat it has
	// and trust moves through cooperation regardless of attention —
	// while ActRequestCorroboration, the rung that actually gathers new
	// evidence, fired only when ObserveCloser happened to be on
	// cooldown.
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.Advisories["b"] = Advisory{AdviseVerify, "b trust below cooperation threshold"}

	plan := p.Plan(in)["b"]
	if plan.Goal != GoalResolveUncertainty {
		t.Fatalf("goal = %s, want resolve_uncertainty", plan.Goal)
	}
	if plan.Action == ActObserveCloser {
		t.Fatal("watching a peer was chosen to resolve uncertainty about it — there is no 'closer' to observe, and trust does not move faster for being stared at")
	}
	if plan.Action != ActRequestCorroboration {
		t.Errorf("action = %s, want request_corroboration", plan.Action)
	}
}

func TestObserveCloserRemainsAvailableForSelfVigilance(t *testing.T) {
	// The complement: removing ObserveCloser from resolve_uncertainty
	// must not remove it from the goal where it IS coherent — "I am in
	// trouble, pay more attention."
	if !goalPermits(GoalStaySound, ActObserveCloser) {
		t.Error("stay_sound must still permit observe_closer")
	}
	if goalPermits(GoalResolveUncertainty, ActObserveCloser) {
		t.Error("resolve_uncertainty must not permit observe_closer")
	}
}

func TestEveryGoalPermitsAtLeastOneApplicableAction(t *testing.T) {
	// Guards the failure mode the fix could have introduced: narrowing a
	// goal's permitted set until it can never act at all, leaving the
	// planner able to notice a problem but never respond to it.
	for _, g := range allGoals {
		permitted := 0
		for _, a := range actionLadder {
			if a != ActNone && goalPermits(g, a) {
				permitted++
			}
		}
		if permitted == 0 {
			t.Errorf("goal %s permits no action at all — it can be unsatisfied forever with no way to respond", g)
		}
	}
}

// ── Action metadata ─────────────────────────────────────────────────

func TestActionOrderingAndProperties(t *testing.T) {
	// Cost order must match declaration order, exactly one action is
	// irreversible, and exactly one touches peers.
	irreversible, peerTouching := 0, 0
	for i, a := range actionLadder {
		if a.Cost() != i {
			t.Errorf("%s has cost %d at ladder position %d", a, a.Cost(), i)
		}
		if !a.Reversible() {
			irreversible++
		}
		if a.TouchesPeers() {
			peerTouching++
		}
		if a.String() == "unknown" {
			t.Errorf("action at position %d has no name", i)
		}
	}
	if irreversible != 1 {
		t.Errorf("%d irreversible actions, want exactly 1 (escalate)", irreversible)
	}
	if peerTouching != 1 {
		t.Errorf("%d peer-touching actions, want exactly 1 (request_corroboration)", peerTouching)
	}
	if ActEscalate.Reversible() {
		t.Error("escalate must be the irreversible one")
	}
	if ActEscalate != actionLadder[len(actionLadder)-1] {
		t.Error("the irreversible action must sit last on the ladder")
	}
}

func TestEveryRealActionHasARetryCooldownExceedingItsEffect(t *testing.T) {
	// The property that makes the ladder a progression: a rung may not
	// be retried while its effect is still running, nor immediately
	// after. Getting this wrong once already made ActEscalate
	// unreachable.
	for _, a := range actionLadder {
		if a == ActNone {
			if a.RetryCooldown() != 0 {
				t.Error("ActNone must never be rate-limited")
			}
			continue
		}
		if a.RetryCooldown() <= a.Duration() {
			t.Errorf("%s retry cooldown (%s) does not exceed its effect duration (%s) — the rung can re-fire the instant it lapses",
				a, a.RetryCooldown(), a.Duration())
		}
	}
}
