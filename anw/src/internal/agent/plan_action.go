package agent

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

// ── Milestone 9: turning intent into effect ─────────────────────────
//
// planner.go decides; this file applies. The split is not cosmetic —
// the Planner deliberately holds no pointer to State, WorldModel,
// TrustTable or NeighborList, so the only code that CAN write anything
// is here, in the agent, where the write is visible next to the thing
// being written.
//
// Every effect below is one of exactly two kinds:
//
//  1. A change to this agent's own posture (an episodic record, a log
//     line, its own outbound rate).
//  2. A read of a planner-owned expiring set at the point where it
//     matters (quarantine at cooperation time, throttle at broadcast
//     time).
//
// Nothing here writes a threshold, edits a trust score, mutates the
// WorldModel, or touches the monitored system. Those four exclusions
// are decision 7 and the "what this does NOT do" list, enforced by
// TestPlannerNeverWritesThresholds, TestWithholdTrustDoesNotEditTrustTable
// and TestPlanNeverMutatesWorldModelOrAdvisory.

// plan runs one planning pass and applies whatever it commits. Called
// once per sense tick, immediately after cooperate() and act() — after,
// because the planner reads the conclusions those two produce, and the
// pipeline only ever flows one way.
func (a *Agent) plan() {
	if a.Planner == nil {
		return
	}
	now := timeNow()
	in := a.planInputs(now)
	plans := a.Planner.Plan(in)

	subjects := make([]EntityID, 0, len(plans))
	for id := range plans {
		subjects = append(subjects, id)
	}
	sort.Slice(subjects, func(i, j int) bool { return subjects[i] < subjects[j] })

	var health ClusterHealth
	if a.Explainer != nil {
		health = a.ClusterHealth()
	}

	for _, id := range subjects {
		p := plans[id]
		a.applyPlan(p, now)

		// Milestone 10: file freshly-committed plans into the reflection
		// ledger, capturing the concern AS IT WAS AT COMMIT TIME. Only
		// on the tick a plan is first committed — the same guard
		// applyPlan uses — so a four-second commitment is judged once,
		// not once per tick it remains in force.
		if a.Reflector != nil && p.Action != ActNone && p.Committed.Equal(now) {
			a.Reflector.Record(p, p.Eligible, a.Advise(p.Subject), now)
		}

		if a.Explainer != nil && p.Action != ActNone {
			bp := a.projectTickBitplane(p, in, health, now)
			if p.Committed.Equal(now) {
				treeLog := a.buildDecisionTreeLog(p, in, bp, now)
				a.Explainer.RecordDecision(p, bp, treeLog, health.Autoimmune(), health.AlertedFraction)
			} else {
				a.Explainer.NoteTickBitplane(bp)
			}
		}
	}
}

func (a *Agent) projectTickBitplane(p Plan, in planInputs, health ClusterHealth, now time.Time) uint64 {
	var aff AffordanceFlags
	if a.Neighbors != nil {
		if nb, ok := a.Neighbors.Get(string(p.Subject)); ok {
			aff = nb.Affordances
		}
	}
	evType := EventNormal
	if a.State.ActiveEvent != nil {
		evType = a.State.ActiveEvent.Type
	}
	rawAdv := in.Advisories[p.Subject]
	effAdv, _ := in.effectiveAdvisory(p.Subject)

	shStats := a.SelfHealStats()
	return ProjectBitplane(BitplaneInputs{
		SelfStatus:        a.State.Status,
		EventType:         evType,
		LocalUncertainty:  a.State.LocalUncertainty,
		SubjectAffordance: aff,
		Goal:              p.Goal,
		Action:            p.Action,
		FirstHand:         in.FirstHand[p.Subject],
		Probation:         a.onProbation(string(p.Subject)),
		Quarantined:       a.Planner != nil && a.Planner.Quarantined(p.Subject, now),
		Autoimmune:        health.Autoimmune(),
		SelfOutlier:       health.SelfOutlier(),
		SilentPeers:       shStats.Silences,
		DeadPeers:         shStats.Deaths,
		RawAdvisory:       rawAdv.Recommendation,
		EffectiveAdvisory: effAdv.Recommendation,
		Throttled:         a.Planner != nil && a.Planner.Throttled(now),
	})
}

func (a *Agent) buildDecisionTreeLog(p Plan, in planInputs, bp uint64, now time.Time) string {
	rawAdv := in.Advisories[p.Subject]
	effAdv, _ := in.effectiveAdvisory(p.Subject)
	trust := in.Trust[p.Subject]
	trustTrace := "no trust table"
	peerU := 1.0
	if a.Trust != nil {
		trustTrace = a.Trust.ReputationTrace(string(p.Subject))
		peerU = a.Trust.Uncertainty(string(p.Subject))
	}
	liveness := "UNKNOWN"
	if a.Neighbors != nil {
		if a.peerAlive(string(p.Subject), now) {
			liveness = "ALIVE"
		} else {
			liveness = "SILENT/DEAD"
		}
	}
	matchSummary := "match=none"
	if m, dist, ok := a.Explainer.NearestMatch([]uint64{bp}); ok {
		matchSummary = fmt.Sprintf("match=#%d dist=%d outcome=%s", m.ID, dist, m.Outcome)
	}
	return FormatDecisionTree(TreeLogInputs{
		AgentID:      a.State.ID,
		Plan:         p,
		RawAdv:       rawAdv,
		EffAdv:       effAdv,
		Trust:        trust,
		TrustTrace:   trustTrace,
		PeerU:        peerU,
		Liveness:     liveness,
		Probation:    a.onProbation(string(p.Subject)),
		FirstHand:    in.FirstHand[p.Subject],
		Throttled:    a.Planner != nil && a.Planner.Throttled(now),
		Quarantined:  a.Planner != nil && a.Planner.Quarantined(p.Subject, now),
		LocalU:       a.State.LocalUncertainty,
		LocalW:       a.State.EffectiveLocalWeight,
		ActionBias:   a.Explainer.ActionBias(p.Action),
		Bitplane:     bp,
		MatchSummary: matchSummary,
	})
}

// planInputs extracts the read-only snapshot the planner reasons over.
// This is the ONLY point where live subsystems are read on the planning
// path, and everything crossing the boundary is a copy.
func (a *Agent) planInputs(now time.Time) planInputs {
	self := EntityID(a.State.ID)

	in := planInputs{
		Self:               self,
		Now:                now,
		SelfStatus:         a.State.Status,
		SelfHasActiveEvent: a.State.ActiveEvent != nil,
		Advisories:         make(map[EntityID]Advisory),
		Trust:              make(map[EntityID]float64),
		FirstHand:          make(map[EntityID]bool),
		Alerted:            make(map[EntityID]bool),
		EvidenceGap:        a.evidenceGap(now),
		OutboundInWindow:   a.outboundInWindow(now),
	}

	// The entity set is self plus everything Advise can say anything
	// about — which, thanks to Milestone 8, includes peers no heartbeat
	// ever arrived from.
	seen := map[EntityID]bool{self: true}
	in.Entities = append(in.Entities, self)
	for id := range a.AdviseAll() {
		if !seen[id] {
			seen[id] = true
			in.Entities = append(in.Entities, id)
		}
	}
	sort.Slice(in.Entities, func(i, j int) bool { return in.Entities[i] < in.Entities[j] })

	for _, id := range in.Entities {
		in.Advisories[id] = a.Advise(id)
		in.FirstHand[id] = a.firstHandEvidence(id)
		if a.Trust != nil {
			in.Trust[id] = a.Trust.TrustOf(string(id))
		} else {
			in.Trust[id] = initialTrust
		}
		if a.onProbation(string(id)) && in.Trust[id] > initialTrust {
			in.Trust[id] = initialTrust
		}
		if nb, ok := a.Neighbors.Get(string(id)); ok {
			in.Alerted[id] = nb.Affordances.Has(Alerted)
		}
	}
	if a.State.Status == StatusAlert {
		in.Alerted[self] = true
	}
	if a.Board != nil && a.Board.Rate > 0 {
		in.OffDuty = make(map[EntityID]bool)
		for _, id := range in.Entities {
			if id != self && !a.onDuty(id, now) {
				in.OffDuty[id] = true
			}
		}
	}

	return in
}

// evidenceGap is GoalPreserveEvidence's predicate: an abnormal event is
// active, and episodic memory holds no record of that event type yet.
//
// Note the asymmetry with recordMemory (agent.go), which files an
// Episode only when an event RESOLVES. That is correct for memory — a
// lived moment becomes a memory once it is over — but it means a long-
// running event is entirely unrecorded while it is happening, which is
// exactly the window in which an agent might crash, partition, or be
// restarted and lose the fact that anything happened at all. This goal
// exists to close that window.
func (a *Agent) evidenceGap(now time.Time) bool {
	if a.State.ActiveEvent == nil || a.Memory == nil {
		return false
	}
	want := a.State.ActiveEvent.Type
	since := a.State.ActiveEvent.StartTime

	// A bounded scan of the most recent episodes rather than the whole
	// log: the record being looked for, if it exists, was written during
	// THIS event, so it is necessarily recent. Same bounded-work
	// discipline as everything else on the per-tick path.
	for _, ep := range a.Memory.Recent(evidenceScanDepth) {
		if ep.OriginType == want && !ep.Timestamp.Before(since) {
			return false
		}
	}
	return true
}

// evidenceScanDepth bounds evidenceGap's backward scan. 20 is
// comfortably more than the number of episodes a single event can
// produce, so the scan is exhaustive in practice while staying constant
// in cost regardless of how much the agent remembers.
const evidenceScanDepth = 20

// outboundInWindow counts heartbeats sent within planBudgetWindow —
// GoalConserveBandwidth's predicate. Trimmed here rather than at send
// time so the cost falls on the (once-per-tick) reader, not on the
// (potentially bursty) writer.
func (a *Agent) outboundInWindow(now time.Time) int {
	cut := now.Add(-planBudgetWindow)
	a.outboundLog = trimBefore(a.outboundLog, cut)
	return len(a.outboundLog)
}

// applyPlan performs the one effect a committed plan implies.
//
// The switch is exhaustive over the ladder on purpose: a future author
// adding an Action gets a compile-time-adjacent reminder here (the
// default branch logs loudly) rather than silently shipping a rung that
// decides but never does anything.
func (a *Agent) applyPlan(p Plan, now time.Time) {
	if p.Action == ActNone {
		// ActNone is a real plan, not the absence of one — but logging
		// every no-op every tick for every peer would drown the log it
		// is supposed to make auditable. It is recorded in the planner
		// and rendered by PlanSummary; that is where inaction is
		// auditable. TestActNoneIsLoggedAsAPlan asserts against the
		// planner's record, not against stdout.
		return
	}

	// Only act on the tick a plan is first committed. Without this, a
	// four-second ObserveCloser would re-fire its effect on every tick
	// it remained in force.
	if !p.Committed.Equal(now) {
		return
	}

	switch p.Action {
	case ActRecordEvidence:
		a.recordPlanEvidence(p, now)

	case ActObserveCloser:
		// The effect IS the planner's attention set, which
		// commitLocked already updated. Deliberately nothing else:
		// every available way to make attention change sampling today
		// would mean writing a threshold, which decision 7 forbids.
		log.Printf("[%s] plan: attending closely to %s for %s (%s)",
			a.State.ID, p.Subject, p.Action.Duration(), p.Explanation)

	case ActRequestCorroboration:
		// Queued by the planner; the actual send happens on the next
		// heartbeat, so a plan never blocks on the network.
		log.Printf("[%s] plan: will ask peers about %s (%s)",
			a.State.ID, p.Subject, p.Explanation)

	case ActWithholdTrust:
		// The quarantine set is the effect. Trust itself is untouched —
		// this suppresses a peer's INFLUENCE, not this agent's stated
		// opinion of it.
		log.Printf("[%s] plan: withholding %s's signal from cooperation for %s (%s)",
			a.State.ID, p.Subject, p.Action.Duration(), p.Explanation)

	case ActThrottleGossip:
		log.Printf("[%s] plan: throttling own gossip for %s (%s)",
			a.State.ID, p.Action.Duration(), p.Explanation)

	case ActEscalate:
		a.escalate(p, now)

	default:
		log.Printf("[%s] plan: committed unhandled action %s for %s",
			a.State.ID, p.Action, p.Subject)
	}
}

// recordPlanEvidence snapshots why the agent currently believes what it
// believes, into the same episodic memory Milestone 7 already reads.
//
// This action exists mainly so Milestone 10's reflection has something
// honest to read — which is why it records the ADVISORY and the plan's
// own reasoning, not just a danger number. A reflection layer that can
// only see scores cannot tell a good decision from a lucky one.
func (a *Agent) recordPlanEvidence(p Plan, now time.Time) {
	if a.Memory == nil {
		return
	}
	adv := a.Advise(p.Subject)
	danger := a.State.DangerScore
	if a.State.CooperativeDanger > 0 {
		danger = a.State.CooperativeDanger
	}

	a.Memory.Record(Episode{
		Timestamp:   now,
		Kind:        EpisodeSpike,
		DangerScore: danger,
		OriginType:  a.currentEventType(),
		Note: fmt.Sprintf("evidence for %s: advisory=%s (%s); plan goal=%s",
			p.Subject, adv.Recommendation, adv.Explanation, p.Goal),
	})
	log.Printf("[%s] plan: recorded evidence about %s (%s)", a.State.ID, p.Subject, p.Explanation)
}

// escalate is the one irreversible act: mark something for operator
// attention. It writes a log line and an episodic record, and does
// nothing else — in particular it does not touch the monitored system,
// because nothing in this milestone does.
//
// By the time control reaches here the plan has already passed both
// gates: the subject was trusted at or above CooperationThreshold
// (decision 3) and this agent holds first-hand evidence (decision 4).
func (a *Agent) escalate(p Plan, now time.Time) {
	log.Printf("[%s] ⚑ ESCALATION: %s — %s", a.State.ID, p.Subject, p.Explanation)
	if a.Memory != nil {
		a.Memory.Record(Episode{
			Timestamp:   now,
			Kind:        EpisodeSustained,
			DangerScore: a.State.DangerScore,
			OriginType:  a.currentEventType(),
			Note:        fmt.Sprintf("escalated %s for operator attention: %s", p.Subject, p.Explanation),
		})
	}
}

// ── Observability ───────────────────────────────────────────────────

// PlanSummary renders every committed plan, sorted, in the same shape
// AdvisorySummary uses — folded into NetworkPicture so a running
// network shows plans forming over time with no call site instrumenting
// it by hand.
func (a *Agent) PlanSummary() string {
	if a.Planner == nil {
		return ""
	}
	plans := a.Planner.Plans()
	if len(plans) == 0 {
		return "  plans: none (nothing to plan about yet)"
	}

	now := timeNow()
	var b strings.Builder
	b.WriteString("  plans:")
	for _, p := range plans {
		fmt.Fprintf(&b, "\n    %s -> %s", p.Subject, p.String(now))
	}
	return b.String()
}
