package agent

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// ── Milestone 9, Phases 1-3: the planner ────────────────────────────
//
// One pass per tick, never a fixed point. Plan selection is a single
// ordered ladder walk: highest unsatisfied goal → first matching action
// whose gates pass → commit. No iteration to convergence, no re-entry,
// no plan that triggers replanning within the same tick.
//
// This inherits Milestone 8's decision 5 without modification, and the
// reasoning transfers intact: bounded work per tick is what makes
// behavior predictable under load, and a fixed-point loop in an agent
// that also receives network input is an unbounded-work hazard wearing
// a correctness costume.
//
// ── How the one-way pipeline is enforced ────────────────────────────
//
// Plan() takes a planInputs VALUE, not the *Agent. The planner
// therefore holds no pointer to State, WorldModel, TrustTable or
// NeighborList and physically cannot write to any of them — the
// invariant is structural, not a convention a future edit could quietly
// break. TestPlanNeverMutatesWorldModelOrAdvisory still asserts it from
// the outside, but the type signature is the real guarantee.
//
// The planner produces INTENT. Applying that intent is the agent's job
// (plan_action.go), and every effect it applies is either to the
// agent's own posture or to a planner-owned expiring set.

// planInputs is everything the planner is allowed to know, extracted by
// the agent once per tick. Deliberately plain data: no interfaces, no
// pointers into live subsystems, nothing the planner could mutate even
// by accident.
type planInputs struct {
	Self EntityID
	Now  time.Time

	// SelfStatus / SelfHasActiveEvent drive GoalStaySound.
	SelfStatus         Status
	SelfHasActiveEvent bool

	// Entities is every entity worth planning about, INCLUDING self —
	// several actions (throttle, record-evidence-about-my-own-event) are
	// self-directed posture changes.
	Entities []EntityID

	// Advisories is the Milestone 8 recommendation per entity, before
	// this milestone's trust re-gate is applied.
	Advisories map[EntityID]Advisory

	// Trust is this agent's current score per entity, read from
	// TrustTable.Snapshot(). A copy, so the planner cannot edit trust
	// even if a future author forgets that it must not.
	Trust map[EntityID]float64

	// FirstHand records whether this agent has at least one LOCALLY
	// OBSERVED corroborating signal about the entity — decision 4's
	// gate. Computed by the agent (only it can see WorldModel), never
	// derived here from anything gossiped.
	FirstHand map[EntityID]bool

	// Alerted mirrors the affordance bit, so the planner can tell "this
	// peer is currently reporting trouble" from "this peer merely has a
	// low advisory."
	Alerted map[EntityID]bool

	// EvidenceGap is true when an abnormal event is active with no
	// episodic record yet — GoalPreserveEvidence's predicate.
	EvidenceGap bool

	// OutboundInWindow is how many heartbeats this agent has sent in the
	// last planBudgetWindow — GoalConserveBandwidth's predicate.
	OutboundInWindow int

	// OffDuty marks subjects another agent is responsible for looking
	// into (Milestone 12). Empty without a task board.
	OffDuty map[EntityID]bool
}

// ── Planner ─────────────────────────────────────────────────────────

// subjectAction keys the retry-cooldown map. A rung is rate-limited per
// SUBJECT, not globally: watching peer b closely says nothing about
// whether peer c also deserves a look.
type subjectAction struct {
	subject EntityID
	action  Action
}

// Planner owns the committed plans and the expiring sets their actions
// maintain. Everything here is planner-local state; nothing in this
// struct is shared with, or writable by, a subsystem below it in the
// pipeline.
type Planner struct {
	mu   sync.Mutex
	self EntityID

	// current is the committed plan per subject. At most one plan per
	// entity at a time — a second concurrent commitment about the same
	// subject would make "which plan is in force" unanswerable.
	current map[EntityID]Plan

	// tick counts Plan() calls, the basis for minDwellTicks. See
	// Plan.committedTick for why dwell uses ticks and expiry uses
	// wall-clock.
	tick int

	// triedUntil records, per (subject, action), when that rung may be
	// tried again — Action.RetryCooldown after it was last committed.
	// This is the single mechanism that makes the cheapest-first ladder
	// a progression rather than a loop; see applies().
	triedUntil map[subjectAction]time.Time

	// attention is ActObserveCloser's expiring set.
	//
	// Deliberately its OWN counter rather than a threshold write.
	// Objective 7's AdaptiveThresholds already owns watch/alert via
	// State.effectiveThresholds(), driven by a volatility estimate with
	// its own control law. A planner that also wrote thresholds would
	// mean two subsystems mutating one variable on different schedules
	// for different reasons — unreproducible by construction, and
	// exactly the hidden coupling the chainable-builder style exists to
	// avoid. Enforced by TestPlannerNeverWritesThresholds.
	//
	// Honest note on its current reach: nothing downstream CONSUMES
	// attention yet. It is recorded, queryable and logged, but it does
	// not change sampling — because every way to make it change sampling
	// available today would mean writing a threshold. This is the same
	// grace period Advisory got: observational first, consumed once
	// there is a consumer that does not violate decision 7.
	attention map[EntityID]time.Time

	// quarantine is ActWithholdTrust's expiring set, consulted at
	// cooperation time (Agent.cooperate). Separate from TrustTable on
	// purpose: trust reinforcement stays the sole author of trust
	// scores, and this suppresses a peer's INFLUENCE without rewriting
	// this agent's stated OPINION of it. Enforced by
	// TestWithholdTrustDoesNotEditTrustTable.
	quarantine map[EntityID]time.Time

	// throttledUntil is ActThrottleGossip's expiring self-limit.
	throttledUntil time.Time

	// pendingCorroboration are entities this agent wants peer views on,
	// drained into the next heartbeat (corroboration.go).
	pendingCorroboration map[EntityID]bool

	budget actionBudget

	// escalated remembers subjects already escalated, so the
	// irreversible action is not re-committed for the same subject when
	// its plan lapses. Irreversible means irreversible: saying it twice
	// does not make it more true.
	escalated map[EntityID]bool
}

func NewPlanner(self EntityID) *Planner {
	return &Planner{
		self:                 self,
		current:              make(map[EntityID]Plan),
		triedUntil:           make(map[subjectAction]time.Time),
		attention:            make(map[EntityID]time.Time),
		quarantine:           make(map[EntityID]time.Time),
		pendingCorroboration: make(map[EntityID]bool),
		escalated:            make(map[EntityID]bool),
		budget: actionBudget{
			window:        planBudgetWindow,
			limit:         planBudgetActions,
			escalateLimit: planEscalateBudget,
		},
	}
}

// ── Goal selection ──────────────────────────────────────────────────

// effectiveAdvisory is the advisory the planner will ACTUALLY act on:
// the Milestone 8 recommendation after decision 3's trust re-gate.
//
// Single source of truth for both goal selection and the ladder walk,
// and it exists because those two disagreeing was a real bug. Goal
// selection originally read the RAW advisory while the ladder read the
// re-gated one, which opened a hole for the most common situation a
// live network produces:
//
//	an alerting but untrusted peer yields a raw `escalate` →
//	GoalResolveUncertainty only fires on verify/unknown, so it stays
//	satisfied → GoalStaySound needs trusted + first-hand, so it stays
//	satisfied too → NO goal is unsatisfied → ActNone, forever.
//
// Decision 3's whole point is that an untrusted escalate becomes a
// VERIFY — something to go and check. Reading the raw advisory during
// goal selection meant the downgrade could never be reached, so the
// planner silently ignored precisely the peers it was most supposed to
// investigate. Re-gating here makes the downgrade the thing that drives
// everything downstream, which is what decision 3 always said.
func (in planInputs) effectiveAdvisory(id EntityID) (Advisory, bool) {
	adv := in.Advisories[id]
	trust, ok := in.Trust[id]
	if !ok {
		trust = initialTrust
	}
	return regateAdvisory(adv, trust, trustedAt(in.Trust, id))
}

// unsatisfied evaluates one goal's predicate against local state. A
// goal is unsatisfied when its predicate is FALSE — i.e. when there is
// work to do.
func (in planInputs) unsatisfied(g Goal) bool {
	switch g {
	case GoalStaySound:
		if in.SelfStatus == StatusAlert {
			return true
		}
		// A trusted neighbour, confirmed in trouble by THIS agent's own
		// observation, is a threat to this agent's soundness too — this
		// is a neighbourhood watch, and a confirmed problem next door is
		// not somebody else's business.
		//
		// Without this clause the goal set had a hole big enough to void
		// the milestone: an alerting, trusted peer produces an
		// AdviseEscalate advisory, which is neither "verify" nor
		// "unknown", so GoalResolveUncertainty ignored it — and
		// GoalStaySound, reading only SelfStatus, ignored it too. The
		// result was ActNone everywhere for precisely the situation the
		// whole system exists to notice, and ActEscalate was reachable
		// only when the agent was ALSO in trouble itself.
		//
		// The clause deliberately requires the SAME two conditions the
		// escalation gates already impose (trusted, first-hand), so it
		// widens what the agent will consider without widening what it
		// may ultimately do. An untrusted or merely-gossiped alert still
		// does not raise this goal.
		for _, id := range in.Entities {
			if id == in.Self {
				continue
			}
			// No re-gate needed here: this clause already requires the
			// peer to be trusted, and regateAdvisory only ever downgrades
			// an escalate from an UNTRUSTED peer — so raw and effective
			// necessarily agree on every entity that could satisfy it.
			if in.Advisories[id].Recommendation == AdviseEscalate &&
				in.FirstHand[id] && trustedAt(in.Trust, id) {
				return true
			}
		}
		return false
	case GoalResolveUncertainty:
		for _, id := range in.Entities {
			if id == in.Self {
				continue
			}
			// The EFFECTIVE advisory, so a downgraded escalate counts as
			// the verify it became — see effectiveAdvisory.
			adv, _ := in.effectiveAdvisory(id)
			switch adv.Recommendation {
			case AdviseVerify, AdviseUnknown:
				return true
			}
		}
		return false
	case GoalPreserveEvidence:
		return in.EvidenceGap
	case GoalConserveBandwidth:
		return in.OutboundInWindow > outboundBudgetPerWindow
	}
	return false
}

// selectGoal returns the highest-priority unsatisfied goal. The second
// return is false when everything is satisfied, which is the normal
// steady state and produces ActNone everywhere.
func selectGoal(in planInputs) (Goal, bool) {
	for _, g := range allGoals {
		if in.unsatisfied(g) {
			return g, true
		}
	}
	return 0, false
}

// goalPermits is the goal→action table: which rungs of the ladder are
// even eligible while working a given goal. Kept as one explicit switch
// rather than a field on Action, because the relationship is genuinely
// many-to-many and splitting it across seven action definitions would
// make it impossible to read the policy in one place.
func goalPermits(g Goal, a Action) bool {
	switch g {
	case GoalStaySound:
		// This agent is itself in ALERT. It may preserve why, watch
		// harder, or tell an operator — but it may not spend its budget
		// quarantining peers or going quiet, both of which would reduce
		// its own situational awareness at exactly the wrong moment.
		return a == ActRecordEvidence || a == ActObserveCloser || a == ActEscalate
	case GoalResolveUncertainty:
		// Escalation is deliberately NOT here: "I don't know what this
		// is" is not grounds for an irreversible act.
		//
		// ActObserveCloser is deliberately not here either, which is
		// less obvious and worth the paragraph. Uncertainty about a peer
		// in this architecture is uncertainty about its TRUSTWORTHINESS
		// (cue 2 of the advisory ladder fires on trust below
		// CooperationThreshold), and watching does not resolve that:
		//
		//   - There is no "closer" to observe. A direct peer already
		//     sends this agent every heartbeat it produces; attention
		//     cannot extract information the protocol never carried.
		//   - Trust moves through TrustTable.Reinforce, which runs on
		//     cooperation every tick regardless of any attention set.
		//     Watching changes nothing about how fast trust resolves.
		//
		// A 30-node live run made the cost of getting this wrong
		// visible: because both rungs applied to a `verify` subject and
		// ObserveCloser is cheaper, it won essentially every tie, and
		// the bounded action budget under a goal literally named
		// "resolve uncertainty" was spent almost entirely on the one
		// action that resolves nothing — while RequestCorroboration,
		// the action that actually goes and gets new evidence, fired
		// only in the rare gap when ObserveCloser happened to be on
		// cooldown.
		//
		// So ObserveCloser stays what it actually is: a SELF-DIRECTED
		// VIGILANCE posture, available under GoalStaySound where "I am
		// in trouble, pay more attention" is coherent. Resolving
		// uncertainty about someone else means asking, or — when they
		// are actively alerting without having earned trust — declining
		// to listen.
		return a == ActRequestCorroboration || a == ActWithholdTrust
	case GoalPreserveEvidence:
		return a == ActRecordEvidence
	case GoalConserveBandwidth:
		return a == ActThrottleGossip
	}
	return false
}

// ── The trust re-gate (decision 3) ──────────────────────────────────
//
// Advise returns AdviseEscalate on cue 1 (Alerted) BEFORE cue 2 ever
// consults Trusted. That ordering is correct for a recommendation, and
// advisory.go explains why: whatever else is true about a peer, it is
// currently reporting trouble, and a human reading a recommendation can
// weigh that themselves.
//
// It stops being sufficient the moment a planner ACTS on it. A peer
// that never earned trust — or was driven to the trust floor — can
// assert ALERT in a heartbeat and, unless something re-checks, drive
// the action layer of every agent that hears it, indefinitely and for
// free. The cost asymmetry is the problem: one forged UDP packet
// against an unbounded action response.
//
// This is not a defect being fixed in Milestone 8. It is precisely the
// gate Milestone 8 declined to build, on the stated grounds that
// building it there would be "Milestone 9's work done badly and early."
func regateAdvisory(adv Advisory, trust float64, trusted bool) (Advisory, bool) {
	if adv.Recommendation != AdviseEscalate {
		return adv, false
	}
	if trusted {
		return adv, false
	}
	return Advisory{
		Recommendation: AdviseVerify,
		Explanation: fmt.Sprintf("%s (downgraded from escalate: trust %.2f below %.2f)",
			adv.Explanation, trust, CooperationThreshold),
	}, true
}

// ── Action applicability ────────────────────────────────────────────

// applies decides whether a rung is meaningful for one subject right
// now, given the (already re-gated) advisory. Separate from
// goalPermits because "this goal allows this action" and "this action
// would accomplish anything for this subject" are different questions,
// and collapsing them would hide which one rejected a rung.
//
// ── The ladder is a PROGRESSION, not a fixed choice ─────────────────
//
// This function is also where a property that is easy to miss lives.
// The ladder is cheapest-first and first-match-wins, so taken naively
// the cheapest applicable rung would win FOREVER and every rung above
// it would be unreachable — ActEscalate in particular would be dead
// code, which would quietly void decisions 3 and 4 by making the thing
// they gate impossible to reach.
//
// What prevents that: every rung that has been taken makes ITSELF
// inapplicable for Action.RetryCooldown once committed (triedUntil),
// on top of whatever its own effect set already suppresses. So an
// unresolved situation WALKS UP the
// ladder over successive ticks — record what I know, then watch
// harder, then ask a peer, then quarantine, and only at the top,
// having exhausted every cheap reversible option, escalate.
//
// That is what the cost ordering was actually for: not "always do the
// cheapest thing," but "never reach for an expensive thing while a
// cheap one is still untried." An agent reaches the irreversible rung
// only by outlasting every reversible one.
// TestLadderProgressesRatherThanRepeating pins this down.
func (p *Planner) applies(a Action, subject EntityID, adv Advisory, in planInputs) bool {
	isSelf := subject == in.Self

	if a == ActNone {
		return true // always the fallback, never rate-limited
	}

	// The progression gate, applied uniformly to every real rung before
	// any rung-specific reasoning runs.
	if until, ok := p.triedUntil[subjectAction{subject, a}]; ok && in.Now.Before(until) {
		return false
	}

	switch a {

	case ActRecordEvidence:
		// Worth recording when something is actually going on: this
		// agent is in ALERT, or the subject is flagged as more than
		// "ignore".
		if isSelf {
			return in.SelfStatus == StatusAlert || in.SelfHasActiveEvent
		}
		return adv.Recommendation != AdviseIgnore

	case ActObserveCloser:
		if p.attendingLocked(subject, in.Now) {
			return false // already watching; re-committing buys nothing
		}
		switch adv.Recommendation {
		case AdviseEscalate, AdviseVerify, AdviseWatch:
			return true
		}
		return isSelf && in.SelfStatus == StatusAlert

	case ActRequestCorroboration:
		// Only ever about a THIRD party, and only when this agent
		// genuinely lacks a view. Asking about oneself is incoherent.
		if isSelf {
			return false
		}
		switch adv.Recommendation {
		case AdviseVerify, AdviseUnknown:
			return true
		}
		return false

	case ActWithholdTrust:
		// Reserved for the specific shape decision 3 exists to blunt: a
		// peer that is actively asserting trouble while sitting below
		// the cooperation threshold. Quarantining a merely-unknown peer
		// would punish it for being new.
		if isSelf || p.quarantinedLocked(subject, in.Now) {
			return false
		}
		return in.Alerted[subject] && !trustedAt(in.Trust, subject)

	case ActThrottleGossip:
		return isSelf && in.Now.After(p.throttledUntil)

	case ActEscalate:
		// Two hard gates, both required.
		if p.escalated[subject] {
			return false // irreversible; do not repeat
		}
		if adv.Recommendation != AdviseEscalate {
			return false // survived the trust re-gate?
		}
		return in.FirstHand[subject] // decision 4
	}
	return false
}

// trustedAt reports whether a subject sits at or above
// CooperationThreshold, defaulting an unseen entity to initialTrust —
// the same "undecided, not condemned" default TrustTable.TrustOf uses.
func trustedAt(trust map[EntityID]float64, id EntityID) bool {
	v, ok := trust[id]
	if !ok {
		v = initialTrust
	}
	return v >= CooperationThreshold
}

// ── Plan (the one pass) ─────────────────────────────────────────────

// Plan runs exactly one ladder walk per subject and returns the plan
// now in force for each. Safe to call with no entities; safe to call on
// a partitioned agent, which is invariant 5 — partition lowers
// confidence and narrows the action set, it never blocks planning.
// Degrade, never stall.
func (p *Planner) Plan(in planInputs) map[EntityID]Plan {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.tick++
	p.expireLocked(in.Now)

	goal, haveGoal := selectGoal(in)

	out := make(map[EntityID]Plan, len(in.Entities))
	for _, subject := range in.Entities {
		out[subject] = p.planForLocked(subject, goal, haveGoal, in)
	}

	// Subjects that vanished from the entity list keep no stale
	// commitment — a plan about an entity nobody can see any more is a
	// precondition falsification (decision 5, clause 2).
	live := make(map[EntityID]bool, len(in.Entities))
	for _, id := range in.Entities {
		live[id] = true
	}
	for id := range p.current {
		if !live[id] {
			delete(p.current, id)
		}
	}

	return out
}

func (p *Planner) planForLocked(subject EntityID, goal Goal, haveGoal bool, in planInputs) Plan {
	adv, downgraded := in.effectiveAdvisory(subject)

	incumbent, hasIncumbent := p.current[subject]

	// ── Decision 5: replanning is dwell-gated, not per-tick ─────────
	//
	// Reconsidering from scratch every tick is the obvious answer and
	// the wrong one: danger scores decay slowly and spend long stretches
	// hovering near watchThreshold, so an ungated planner would flip
	// commitments on noise and produce action churn that looks like
	// activity and accomplishes nothing.
	if hasIncumbent && incumbent.Action != ActNone && !incumbent.Expired(in.Now) {
		strictEscalation := haveGoal && goal.Priority() < incumbent.Goal.Priority()
		falsified := !haveGoal || !goalPermits(goal, incumbent.Action)

		switch {
		case strictEscalation:
			// Fall through and reconsider. Equal priority deliberately
			// does NOT preempt — ties keep the incumbent, or a planner
			// with two equally-urgent subjects would oscillate between
			// them forever.
		case falsified:
			// The goal that motivated this plan is satisfied, or no
			// longer permits this action. Drop to ActNone.
			return p.commitLocked(subject, Plan{
				Subject: subject, Executor: p.self,
				Goal: incumbent.Goal, Action: ActNone,
				Explanation: fmt.Sprintf("dropped %s: motivating goal %s no longer unsatisfied",
					incumbent.Action, incumbent.Goal),
			}, in.Now, incumbent)
		case p.tick-incumbent.committedTick < minDwellTicks:
			// Held. This is the hysteresis, and it is the same reasoning
			// StaleThreshold already uses to avoid declaring a peer dead
			// on one late packet.
			return incumbent
		}
	}

	if !haveGoal {
		return p.commitLocked(subject, Plan{
			Subject: subject, Executor: p.self, Action: ActNone,
			Explanation: fmt.Sprintf("advisory=%s, no unsatisfied goal", adv.Recommendation),
		}, in.Now, incumbent)
	}

	// ── The ladder: cheapest first, first match wins ────────────────
	//
	// The eligible set is collected in full BEFORE one is chosen, rather
	// than returning on the first match. Two reasons, and the second is
	// what changed in Milestone 10:
	//
	//  1. The chosen action is still simply the cheapest eligible one —
	//     identical behavior, since applies() depends only on state that
	//     does not change during a single walk.
	//  2. The rungs that applied and LOST are exactly the control group
	//     reflection needs to tell causing from preceding. Discarding
	//     them (as returning early did) threw away the denominator of
	//     every efficacy measurement for free.
	// Uncertainty about a quiet peer is shared work. An ALERT is not:
	// everyone who sees one keeps acting on it.
	if in.OffDuty[subject] && !in.Alerted[subject] {
		return p.commitLocked(subject, Plan{
			Subject: subject, Executor: p.self, Goal: goal, Action: ActNone,
			Explanation: "another agent is on duty for " + string(subject),
		}, in.Now, incumbent)
	}

	var eligible []Action
	for _, a := range actionLadder {
		if a == ActNone {
			continue // the fallback, not a candidate
		}
		if goalPermits(goal, a) && p.applies(a, subject, adv, in) {
			eligible = append(eligible, a)
		}
	}

	if len(eligible) > 0 {
		chosen := eligible[0] // cheapest, because actionLadder is cost-ordered
		withheld := append([]Action(nil), eligible[1:]...)

		// Continuing the SAME action across a dwell boundary is not a
		// new commitment and must not be charged to the budget again —
		// otherwise a stable, correct plan would bankrupt the agent just
		// by remaining correct.
		continuing := hasIncumbent && incumbent.Action == chosen && !incumbent.Expired(in.Now)
		if !continuing && !p.budget.spend(chosen, in.Now) {
			return p.commitLocked(subject, Plan{
				Subject: subject, Executor: p.self, Goal: goal, Action: ActNone,
				Explanation: fmt.Sprintf("BUDGET EXHAUSTED (%d/%d actions this window), wanted %s",
					p.budget.spentInWindow(in.Now), p.budget.limit, chosen),
			}, in.Now, incumbent)
		}

		why := fmt.Sprintf("goal=%s, advisory=%s", goal, adv.Recommendation)
		if downgraded {
			why += ", escalate downgraded on trust re-check"
		}
		if chosen == ActEscalate {
			why += ", first-hand evidence present"
		}
		return p.commitLocked(subject, Plan{
			Subject: subject, Executor: p.self, Goal: goal, Action: chosen,
			Eligible:    withheld,
			Explanation: why,
		}, in.Now, incumbent)
	}

	// Nothing on the ladder applied. ActNone is a real plan: "I
	// considered this and chose to do nothing, because X."
	reason := fmt.Sprintf("goal=%s, advisory=%s, no applicable action", goal, adv.Recommendation)
	if adv.Recommendation == AdviseEscalate && !in.FirstHand[subject] {
		reason = fmt.Sprintf("goal=%s, escalate withheld: no first-hand evidence about %s", goal, subject)
	} else if downgraded {
		reason = fmt.Sprintf("goal=%s, %s", goal, adv.Explanation)
	}
	return p.commitLocked(subject, Plan{
		Subject: subject, Executor: p.self, Goal: goal, Action: ActNone,
		Explanation: reason,
	}, in.Now, incumbent)
}

// commitLocked stamps timing onto a plan, records it, and maintains the
// expiring sets its action implies. Executor is forced to self here —
// the one place a Plan is ever created, so invariant 1 holds by
// construction rather than by every call site remembering.
func (p *Planner) commitLocked(subject EntityID, plan Plan, now time.Time, prev Plan) Plan {
	plan.Subject = subject
	plan.Executor = p.self
	plan.Committed = now
	plan.committedTick = p.tick
	if d := plan.Action.Duration(); d > 0 {
		plan.ExpiresAt = now.Add(d)
	}
	if plan.Explanation == "" {
		// Should be unreachable — every branch above sets one — but an
		// empty explanation would silently violate the explainability
		// principle, so it is repaired rather than trusted.
		plan.Explanation = fmt.Sprintf("committed %s for %s", plan.Action, subject)
	}

	// Maintain the expiring sets. Only on a genuine transition: a plan
	// merely being re-affirmed should not keep pushing its own deadline
	// out forever, which would make "expiring" a fiction.
	if prev.Action != plan.Action {
		p.triedUntil[subjectAction{subject, plan.Action}] = now.Add(plan.Action.RetryCooldown())

		switch plan.Action {
		case ActObserveCloser:
			p.attention[subject] = plan.ExpiresAt
		case ActWithholdTrust:
			p.quarantine[subject] = plan.ExpiresAt
		case ActThrottleGossip:
			p.throttledUntil = plan.ExpiresAt
		case ActRequestCorroboration:
			p.pendingCorroboration[subject] = true
		case ActEscalate:
			p.escalated[subject] = true
		}
	}

	p.current[subject] = plan
	return plan
}

// expireLocked drops lapsed entries from every expiring set. Called
// once at the top of each pass so the rest of the tick reasons about a
// consistent "now".
func (p *Planner) expireLocked(now time.Time) {
	for key, until := range p.triedUntil {
		if !now.Before(until) {
			delete(p.triedUntil, key)
		}
	}
	for id, until := range p.attention {
		if !now.Before(until) {
			delete(p.attention, id)
		}
	}
	for id, until := range p.quarantine {
		if !now.Before(until) {
			delete(p.quarantine, id)
		}
	}
	for id, plan := range p.current {
		if plan.Action != ActNone && plan.Expired(now) {
			// An expired plan reverts to ActNone with no cleanup step to
			// forget — the revert IS the cleanup.
			p.current[id] = Plan{
				Subject: id, Executor: p.self, Goal: plan.Goal, Action: ActNone,
				Committed: now, committedTick: p.tick,
				Explanation: fmt.Sprintf("%s expired", plan.Action),
			}
		}
	}
}

// ── Queries (read-only, for the agent and for tests) ────────────────

func (p *Planner) attendingLocked(id EntityID, now time.Time) bool {
	until, ok := p.attention[id]
	return ok && now.Before(until)
}

func (p *Planner) quarantinedLocked(id EntityID, now time.Time) bool {
	until, ok := p.quarantine[id]
	return ok && now.Before(until)
}

// Attending reports whether ActObserveCloser currently holds attention
// on an entity.
func (p *Planner) Attending(id EntityID, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attendingLocked(id, now)
}

// Quarantined reports whether a peer's signal is currently withheld
// from cooperation. Consulted by Agent.cooperate — the one place the
// quarantine set has a behavioral effect.
func (p *Planner) Quarantined(id EntityID, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.quarantinedLocked(id, now)
}

// Throttled reports whether this agent is currently limiting its own
// outbound heartbeat rate.
func (p *Planner) Throttled(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return now.Before(p.throttledUntil)
}

// Current returns the plan in force for one subject.
func (p *Planner) Current(id EntityID) (Plan, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	plan, ok := p.current[id]
	return plan, ok
}

// Plans returns every committed plan, sorted by subject for
// deterministic output — same reason sortFacts exists.
func (p *Planner) Plans() []Plan {
	p.mu.Lock()
	defer p.mu.Unlock()

	out := make([]Plan, 0, len(p.current))
	for _, plan := range p.current {
		out = append(out, plan)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject < out[j].Subject })
	return out
}

// EscalatedCount returns the number of distinct subjects escalated by this planner.
func (p *Planner) EscalatedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.escalated)
}

// ── Action budget (decision 6) ──────────────────────────────────────

// actionBudget bounds non-ActNone commitments over a rolling window,
// with a separate and much smaller allowance for the one irreversible
// action.
type actionBudget struct {
	window        time.Duration
	limit         int
	escalateLimit int

	spent      []time.Time
	escalation []time.Time
}

// spend charges one action against the budget, returning false when the
// relevant allowance is exhausted. ActEscalate draws from BOTH pools:
// it is an action like any other and additionally the scarce one.
func (b *actionBudget) spend(a Action, now time.Time) bool {
	if a == ActNone {
		return true
	}
	b.trim(now)

	if a == ActEscalate && len(b.escalation) >= b.escalateLimit {
		return false
	}
	if len(b.spent) >= b.limit {
		return false
	}

	b.spent = append(b.spent, now)
	if a == ActEscalate {
		b.escalation = append(b.escalation, now)
	}
	return true
}

func (b *actionBudget) trim(now time.Time) {
	cut := now.Add(-b.window)
	b.spent = trimBefore(b.spent, cut)
	b.escalation = trimBefore(b.escalation, cut)
}

func trimBefore(ts []time.Time, cut time.Time) []time.Time {
	i := 0
	for i < len(ts) && ts[i].Before(cut) {
		i++
	}
	if i == 0 {
		return ts
	}
	return append(ts[:0], ts[i:]...)
}

func (b *actionBudget) spentInWindow(now time.Time) int {
	b.trim(now)
	return len(b.spent)
}
