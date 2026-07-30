package agent

import (
	"fmt"
	"time"
)

// ── Milestone 9, Phase 0: the vocabulary of planning (Objective 11) ──
//
// Milestone 8 ended by naming the question this file answers:
//
//	once a recommendation exists, what does an agent do with it, and
//	does acting on it change what Objective 4's cooperation already
//	handles, or does it need its own decision path entirely?
//
// Its own decision path entirely. Cooperation (Objective 4) answers
// "what do I believe" and returns a scalar. Planning answers "what do I
// do" and returns a bounded, expiring, self-directed commitment.
// Folding the second into the first would make DangerScore
// simultaneously a belief AND a control signal, which means every action
// an agent takes silently edits the evidence that justified it. That
// feedback path is the single easiest way to make a distributed system
// unreproducible, and the one-way pipeline is here to forbid it
// structurally rather than by convention:
//
//	sensor → State/decision → cooperation → WorldModel → Advisory → Planner → Action
//	         (Obj 1-2)        (Obj 4)       (Obj 10)     (M8 P2)    (Obj 11)
//
// NO LAYER WRITES DOWNWARD. The planner reads Advisory, Neighbors,
// TrustTable and WorldModel; it mutates none of them. This is the same
// restraint advisory.go already practices, extended one layer up and
// promoted from a comment to a tested property
// (TestPlanNeverMutatesWorldModelOrAdvisory).

// ── Goals ───────────────────────────────────────────────────────────

// Goal is a standing disposition, not a synthesized objective.
//
// Objective 11 asks how goals are generated. The honest answer for a
// substrate this size: they aren't generated, they're DECLARED — a
// small closed set, each a predicate over local state, each with a
// fixed priority. The planner works the highest-priority UNSATISFIED
// goal, and that's the whole of goal selection.
//
// Rejected on the way here: dynamic goal synthesis, and any
// STRIPS/PDDL-shaped planner. Both need a model of what actions DO to
// the world, and this agent has no such model — it has a knowledge
// graph of relationships, not an effect model. A planner searching a
// space it cannot evaluate would produce confident nonsense, which is
// worse than a short fixed ladder that is right for stated reasons.
//
// Declaration order IS priority order: lower value wins. Same
// convention as the ordered ladders in pattern.go and advisory.go,
// where the order is itself the design decision.
type Goal int

const (
	// GoalStaySound — this agent's own Status is not ALERT. Highest
	// priority because an agent that is itself in trouble has no
	// business spending its bounded action budget on anyone else.
	GoalStaySound Goal = iota

	// GoalResolveUncertainty — no entity sits at AdviseVerify or
	// AdviseUnknown. Second because unresolved uncertainty is what the
	// cheap, reversible half of the action ladder exists to attack.
	GoalResolveUncertainty

	// GoalPreserveEvidence — every abnormal event has an episodic
	// record. Third: important, but it is a bookkeeping duty rather
	// than a response to anything happening now.
	GoalPreserveEvidence

	// GoalConserveBandwidth — outbound rate is under budget. Lowest
	// because it is a courtesy to the network, and the three goals
	// above are all about this agent doing its actual job.
	GoalConserveBandwidth
)

// String uses the same snake_case spelling as EventType and Relation.
func (g Goal) String() string {
	switch g {
	case GoalStaySound:
		return "stay_sound"
	case GoalResolveUncertainty:
		return "resolve_uncertainty"
	case GoalPreserveEvidence:
		return "preserve_evidence"
	case GoalConserveBandwidth:
		return "conserve_bandwidth"
	default:
		return "unknown"
	}
}

// Priority is the goal's fixed rank; LOWER is more urgent. Exposed as a
// method rather than left implicit in the iota so a caller comparing
// two goals never has to know that the enum happens to be ordered.
func (g Goal) Priority() int { return int(g) }

// allGoals is the closed set, in priority order. Ranged over by
// selectGoal (planner.go) — never reordered at runtime.
var allGoals = [...]Goal{
	GoalStaySound,
	GoalResolveUncertainty,
	GoalPreserveEvidence,
	GoalConserveBandwidth,
}

// ── Actions ─────────────────────────────────────────────────────────

// Action is one rung of the planner's fast-and-frugal ladder — the same
// shape as DefaultPatternLibrary and Advise: an ordered list where the
// first match wins and THE ORDER IS THE DESIGN DECISION. Cheapest
// first, so an agent never spends a costly action on something a cheap
// one already resolves.
//
// Two properties are non-negotiable, and both are tested:
//
//   - EVERYTHING EXPIRES. A Plan carries ExpiresAt, and an expired plan
//     reverts to ActNone with no cleanup step to forget.
//   - EVERYTHING EXCEPT ActEscalate IS REVERSIBLE, and the one
//     irreversible action sits last, behind the strictest gates.
//
// Note what is deliberately NOT in this list: anything that acts on the
// monitored system itself. No blocking, no rate-limiting of observed
// traffic, no remediation. Actions adjust the AGENT'S OWN POSTURE,
// never the world it watches. That boundary is what keeps this a
// research substrate rather than an unreviewed control system.
type Action int

const (
	// ActNone is a real plan, not the absence of one. Logging "I
	// considered this and chose to do nothing, because X" is what makes
	// the ladder auditable; a planner that only logs when it acts is
	// unfalsifiable.
	ActNone Action = iota

	// ActRecordEvidence snapshots the current advisory and the graph
	// facts behind it into episodic memory. Changes no behavior at all
	// — it exists so Milestone 10's reflection has something honest to
	// read.
	ActRecordEvidence

	// ActObserveCloser raises this agent's own attention on one entity
	// for a bounded number of ticks. Critically NOT a threshold write —
	// see decision 7 and Planner.Attention.
	ActObserveCloser

	// ActRequestCorroboration asks peers for their own view of an
	// entity. The only rung that leaves this agent, and it is a
	// REQUEST: a recipient may ignore it, and ignoring is not a fault,
	// not a trust penalty, and not an error path (invariant 2).
	ActRequestCorroboration

	// ActWithholdTrust locally excludes a peer's signal from this
	// agent's own cooperation math for a bounded time. Maintains a
	// SEPARATE, EXPIRING quarantine set — it does not reach into
	// TrustTable to edit a score. Trust reinforcement stays the sole
	// author of trust (decision 7).
	ActWithholdTrust

	// ActThrottleGossip reduces this agent's own outbound heartbeat
	// rate. Self-limiting: the only peer it can inconvenience is
	// itself.
	ActThrottleGossip

	// ActEscalate marks something for operator attention. The single
	// irreversible rung, last on the ladder and gated hardest — it
	// requires both a trusted source (decision 3) and at least one
	// piece of FIRST-HAND evidence (decision 4).
	ActEscalate
)

// actionLadder is the closed set in cost order. planFor (planner.go)
// walks exactly this slice — there is no other path to an Action.
var actionLadder = [...]Action{
	ActNone,
	ActRecordEvidence,
	ActObserveCloser,
	ActRequestCorroboration,
	ActWithholdTrust,
	ActThrottleGossip,
	ActEscalate,
}

func (a Action) String() string {
	switch a {
	case ActNone:
		return "none"
	case ActRecordEvidence:
		return "record_evidence"
	case ActObserveCloser:
		return "observe_closer"
	case ActRequestCorroboration:
		return "request_corroboration"
	case ActWithholdTrust:
		return "withhold_trust"
	case ActThrottleGossip:
		return "throttle_gossip"
	case ActEscalate:
		return "escalate"
	default:
		return "unknown"
	}
}

// Cost is the ladder position — the enum order IS the cost order, so
// this is deliberately the identity rather than a second table that
// could drift out of agreement with the declaration above.
func (a Action) Cost() int { return int(a) }

// Reversible reports whether the action can be undone or simply
// allowed to expire. Exactly one action is not.
func (a Action) Reversible() bool { return a != ActEscalate }

// TouchesPeers reports whether performing this action puts anything on
// the wire. Used by the invariant-2 test to enumerate the peer-touching
// rungs without hard-coding a list that could fall out of date.
func (a Action) TouchesPeers() bool { return a == ActRequestCorroboration }

// Duration is how long this action's effect lasts once committed, and
// therefore how far out the resulting Plan's ExpiresAt sits.
//
// Every value below is anchored to a constant that already exists in
// this codebase rather than picked fresh, because an unexplained
// duration is exactly the kind of number nobody can defend later:
//
//   - ActObserveCloser: observeCloserDuration, 2x the window that
//     upgrades a spike to a sustained episode — long enough to see
//     whether the thing that drew attention actually persists.
//   - ActWithholdTrust: quarantineDuration, matching reputationHalfLife
//     (reputation.go), so a peer stays quarantined for about as long as
//     an unreinforced trust score takes to relax halfway back to
//     neutral. Quarantine and trust decay run on the same clock rather
//     than two clocks that have to be reasoned about together.
//   - ActThrottleGossip: throttleDuration, deliberately the shortest
//     non-trivial one — going quiet is the action most likely to make
//     an agent look dead to its peers, so it should end early and be
//     re-decided rather than linger.
//   - ActRecordEvidence / ActRequestCorroboration: one-shot. The plan
//     still expires (so it can be re-decided) but the act itself is
//     instantaneous, so it uses the shared oneShotPlanDuration.
//   - ActEscalate: escalationDuration. Longest, because an operator
//     needs a realistic window to notice; the escalation ITSELF is
//     irreversible regardless of when this plan expires.
func (a Action) Duration() time.Duration {
	switch a {
	case ActNone:
		return 0
	case ActObserveCloser:
		return observeCloserDuration
	case ActWithholdTrust:
		return quarantineDuration
	case ActThrottleGossip:
		return throttleDuration
	case ActEscalate:
		return escalationDuration
	default:
		return oneShotPlanDuration
	}
}

// RetryCooldown is how long this rung stays untriable for a given
// subject after it has been committed once: its own effect duration,
// plus a suppression window.
//
// This single rule is what makes the ladder a PROGRESSION instead of a
// loop, and it replaced three separate ad-hoc cooldowns that each got
// the arithmetic subtly wrong. The failure it exists to prevent is
// specific and was caught by a positive-control test rather than by
// inspection: ActObserveCloser's effect lasts observeCloserDuration, so
// the instant that elapsed the rung became applicable again, re-fired,
// and the ladder never advanced past it — leaving ActEscalate
// permanently unreachable and, with it, the two gates guarding it
// vacuous.
//
// "Effect duration + suppression" is the honest form of the rule: a
// rung may not be retried while it is still working, NOR immediately
// after, because a response that just finished deserves a moment to
// have mattered before it is repeated.
func (a Action) RetryCooldown() time.Duration {
	if a == ActNone {
		return 0
	}
	return a.Duration() + retrySuppression
}

// ── Tuning constants ────────────────────────────────────────────────

const (
	// minDwellTicks is how many ticks a committed plan is held before
	// the planner will reconsider it at all (absent expiry, precondition
	// falsification, or strict escalation — see decision 5).
	//
	// Matches sustainedTicks (agent.go), and the reasoning transfers
	// exactly: if a situation has not persisted long enough to be called
	// SUSTAINED rather than a one-off spike, then a plan about it has
	// not been standing long enough to be worth revising either. Both
	// constants are answering "how many ticks before I believe this is a
	// standing state and not noise."
	minDwellTicks = sustainedTicks

	// observeCloserDuration — 2x the sustained window at a 500ms default
	// tick. Long enough to watch whether the thing that drew attention
	// persists into a real event, short enough that attention is not
	// permanently pinned to one peer.
	observeCloserDuration = 4 * time.Second

	// quarantineDuration matches reputationHalfLife (reputation.go). See
	// Action.Duration for why.
	quarantineDuration = reputationHalfLife

	// throttleDuration is deliberately the shortest lasting effect. See
	// Action.Duration.
	throttleDuration = 10 * time.Second

	// retrySuppression is how long a rung stays untriable AFTER its
	// effect has finished — the second half of Action.RetryCooldown.
	//
	// Reuses throttleDuration rather than inventing a number: both are
	// answering "how long should this agent suppress a thing it just
	// did," and one short-suppression timescale is easier to reason
	// about than two that happen to be close.
	retrySuppression = throttleDuration

	// oneShotPlanDuration bounds plans whose action completes
	// instantly. Non-zero so even an instantaneous act leaves a plan
	// that visibly expires rather than one that has to be explicitly
	// cleared.
	oneShotPlanDuration = 5 * time.Second

	// escalationDuration is the longest, so an operator has a realistic
	// window to notice before the plan lapses back to ActNone.
	escalationDuration = 60 * time.Second

	// ── Action budget (decision 6) ─────────────────────────────────
	//
	// Without a budget, an adversary who can cheaply generate advisories
	// converts them into unbounded action churn — the denial-of-
	// attention path one tier up, where it costs real work instead of
	// just log lines. Rotating identities make it worse: each fresh
	// identity arrives with no trust history to hold against it.
	//
	// The budget is what makes the ATTACKER'S cost scale with the
	// DEFENDER'S, instead of the defender's scaling with the attacker's.

	// planBudgetWindow matches reputationHalfLife and quarantineDuration
	// — one rolling window, reused, rather than a third independent
	// timescale a reader would have to hold separately in their head.
	planBudgetWindow = reputationHalfLife

	// planBudgetActions is how many non-ActNone actions may be committed
	// per window. 8 is comfortably above what a healthy agent in the
	// demo networks actually spends (most ticks resolve to ActNone), so
	// the cap binds under flood and is invisible otherwise.
	planBudgetActions = 8

	// planEscalateBudget is the separate, much smaller allowance for the
	// one irreversible action. 1 per window: an agent that has already
	// told the operator something is wrong does not make that more true
	// by saying it again.
	planEscalateBudget = 1

	// outboundBudgetPerWindow is the rate GoalConserveBandwidth watches,
	// counted over planBudgetWindow. At the 1s default heartbeat that is
	// ~30 sends per window, so 120 leaves room for the fast heartbeats
	// the demo scripts use (300ms → ~100) while still catching an agent
	// that has genuinely run away.
	outboundBudgetPerWindow = 120
)

// ── Plan ────────────────────────────────────────────────────────────

// Plan is one bounded, expiring, self-directed commitment.
//
// "Self-directed" is structural, not advisory: Executor is always this
// agent, and nothing in this package provides a way to set it to
// anything else. An agent plans only for itself (invariant 1). There is
// no command channel in this system and this milestone does not
// introduce one — the single peer-touching action is a request the
// recipient is free to ignore at no cost to itself (invariant 2).
type Plan struct {
	// Subject is what the plan is ABOUT — a peer, or this agent itself
	// for self-directed posture changes. Never an instruction to the
	// subject.
	Subject EntityID

	// Executor is who carries the plan out. Always this agent. Present
	// as an explicit field rather than left implicit precisely so
	// TestPlanNeverNamesAnotherExecutor has something to assert on.
	Executor EntityID

	// Goal is the unsatisfied disposition that motivated this plan, kept
	// so the explanation can name it and so decision 5's strict-
	// escalation rule has something to compare.
	Goal   Goal
	Action Action

	// Eligible is what ELSE applied during this ladder walk but lost to
	// a cheaper rung (Milestone 10). Empty when nothing else applied.
	//
	// Carried on the Plan rather than recomputed later because it is a
	// fact about the MOMENT OF CHOICE: the same subject a tick later may
	// have a different eligible set (cooldowns, budget, dwell), so
	// reconstructing it after the fact would answer a different
	// question. Reflection uses it as the control group that separates
	// causing from preceding — see reflection_metrics.go.
	Eligible []Action

	// Explanation is one line saying WHY, honoring the README's
	// explainability principle. Never empty — mirrors
	// Advisory.Explanation exactly, including the name, so a reader
	// moving between the two layers is not made to learn a second word
	// for the same idea.
	Explanation string

	Committed time.Time
	ExpiresAt time.Time

	// committedTick is the planner's tick counter at commit time, the
	// basis for minDwellTicks. Ticks rather than wall-clock because
	// dwell is a RECONSIDERATION CADENCE ("how many chances to change my
	// mind have I passed up"), while ExpiresAt is an EFFECT DURATION
	// ("how long does this actually do something") — genuinely two
	// different quantities, so they use two different clocks on purpose.
	committedTick int
}

// Expired reports whether this plan has outlived its ExpiresAt. An
// expired plan is treated as ActNone; there is deliberately no cleanup
// step that has to remember to run.
func (p Plan) Expired(now time.Time) bool {
	return !p.ExpiresAt.IsZero() && !now.Before(p.ExpiresAt)
}

// Remaining is how much of the plan's effect window is left, floored at
// zero — the "expires 12s" half of the PlanSummary line.
func (p Plan) Remaining(now time.Time) time.Duration {
	if p.ExpiresAt.IsZero() {
		return 0
	}
	d := p.ExpiresAt.Sub(now)
	if d < 0 {
		return 0
	}
	return d
}

// String is the one-line, log-ready rendering used by PlanSummary.
func (p Plan) String(now time.Time) string {
	if p.Action == ActNone {
		return fmt.Sprintf("none: %s", p.Explanation)
	}
	return fmt.Sprintf("%s (expires %s): %s",
		p.Action, p.Remaining(now).Round(time.Second), p.Explanation)
}
