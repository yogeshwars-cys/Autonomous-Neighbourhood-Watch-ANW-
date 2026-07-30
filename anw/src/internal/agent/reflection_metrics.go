package agent

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ── Milestone 10: the two metrics that must never merge ─────────────
//
// The single most common failure available to a reflection layer is
// conflating these two. They answer different questions, about
// different subjects, from different evidence:
//
//	                 PREDICTION ACCURACY        ACTION EFFICACY
//	Question         Was the concern justified? Did acting change anything?
//	Subject          the BELIEF                 the PLAN
//	Evidence         independent substantiation contrast: fired vs
//	                                            eligible-and-withheld
//
// Why the split is load-bearing rather than tidy: ActObserveCloser IS
// CURRENTLY A NO-OP — nothing consumes the attention set (planner.go
// says so plainly). If a suspicion is confirmed after an ObserveCloser
// commitment, the identical outcome would have occurred had the agent
// done nothing at all. Merging the two metrics would let the
// least-effective rung on the ladder harvest credit for every good
// outcome in the network while contributing zero.
//
// So: ActionEfficacy for a no-op action MUST come out near zero, and if
// it does not, THE METRIC IS BROKEN — not the action vindicated. That
// is this milestone's sharpest self-test, and
// TestNoOpActionMeasuresNearZeroEfficacy asserts it.

// ── Efficacy is computed from THIS AGENT'S OWN choices, never across agents ──
//
// Stated explicitly because the motivating observation invites the
// opposite reading. A 29-node run showed one node firing
// RequestCorroboration where every other node fired ObserveCloser on
// the same subject, purely because a cooldown happened to be active —
// which looks like a cross-agent A/B test and is NOT the metric.
//
// The contrast here is strictly local: one agent, comparing its OWN
// outcomes when it fired an action against its OWN outcomes when that
// action applied and lost. Nothing is compared between agents, and no
// verdict, reward or endorsement ever crosses the wire — decision 6's
// "propagate evidence, never reward" would be void the moment one
// agent's efficacy number depended on another's. Transmitted reward is
// transmitted trust, and transmissible trust is forgeable trust: a
// Sybil cluster would mint reputation for its own members at zero cost.
//
// The free control group is real, but it comes from THIS agent's own
// budget exhaustion, cooldowns and dwell — which deny it actions it
// wanted often enough to populate the withheld arm without any
// coordination.

// EfficacyScore is one action's measured contribution for one concern
// class.
type EfficacyScore struct {
	Action  Action
	Concern string // the advisory recommendation at commit time

	FiredN       int
	FiredRate    float64 // P(BorneOut | this action fired)
	WithheldN    int
	WithheldRate float64 // P(BorneOut | applied but lost)

	// Delta is FiredRate - WithheldRate. Near zero means "acting made
	// no measurable difference," which for a no-op action is the
	// CORRECT reading.
	Delta float64

	// Sufficient reports whether both arms cleared minEfficacySamples.
	// An insufficient score is reported as such rather than silently
	// shown as 0.00, so a reader never mistakes "no data" for "no
	// effect".
	Sufficient bool
}

func (e EfficacyScore) String() string {
	if !e.Sufficient {
		return fmt.Sprintf("%-22s     n/a  (insufficient samples: %d fired / %d withheld, need %d each)",
			e.Action, e.FiredN, e.WithheldN, minEfficacySamples)
	}
	return fmt.Sprintf("%-22s %+.2f  (n=%d fired / %d withheld)",
		e.Action, e.Delta, e.FiredN, e.WithheldN)
}

// Efficacy computes the fired-vs-withheld contrast per action, pooled
// across concern classes.
//
// A note on what "eligible" means after Milestone 9's own fix: the
// eligible set is whatever ELSE goalPermits allowed and applies()
// accepted during the same ladder walk. Since ObserveCloser was removed
// from GoalResolveUncertainty, its contrast is now drawn against the
// other rungs available under GoalStaySound (RecordEvidence, Escalate)
// rather than against RequestCorroboration. The mechanism is unchanged
// — natural variation still supplies both arms — but the comparison set
// moved, and reading an efficacy table without knowing that would
// mislead.
func (r *Reflector) Efficacy() []EfficacyScore {
	r.mu.Lock()
	defer r.mu.Unlock()

	type arm struct{ n, borne int }
	fired := map[Action]*arm{}
	withheld := map[Action]*arm{}

	get := func(m map[Action]*arm, a Action) *arm {
		if _, ok := m[a]; !ok {
			m[a] = &arm{}
		}
		return m[a]
	}

	for _, p := range r.resolved {
		borne := 0
		if p.Verdict == VerdictBorneOut {
			borne = 1
		}

		f := get(fired, p.Action)
		f.n++
		f.borne += borne

		// Every action that applied but lost gets the SAME outcome
		// attributed to its withheld arm. That is the whole trick: the
		// outcome is what happened when this action was available and
		// not taken.
		for _, e := range p.Eligible {
			w := get(withheld, e)
			w.n++
			w.borne += borne
		}
	}

	seen := map[Action]bool{}
	var out []EfficacyScore
	for _, m := range []map[Action]*arm{fired, withheld} {
		for a := range m {
			if seen[a] {
				continue
			}
			seen[a] = true

			f, w := fired[a], withheld[a]
			s := EfficacyScore{Action: a}
			if f != nil {
				s.FiredN = f.n
				if f.n > 0 {
					s.FiredRate = float64(f.borne) / float64(f.n)
				}
			}
			if w != nil {
				s.WithheldN = w.n
				if w.n > 0 {
					s.WithheldRate = float64(w.borne) / float64(w.n)
				}
			}
			s.Delta = s.FiredRate - s.WithheldRate
			s.Sufficient = s.FiredN >= minEfficacySamples && s.WithheldN >= minEfficacySamples
			out = append(out, s)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Action < out[j].Action })
	return out
}

// ── Prediction accuracy ─────────────────────────────────────────────

// Accuracy summarizes resolved verdicts.
type Accuracy struct {
	BorneOut  int
	Falsified int
	Unknown   int

	// Dropped are commitments the ledger had no room for. Folded into
	// the abstention denominator so a saturated ledger cannot make the
	// honesty check read better than the truth.
	Dropped int

	// AbstentionRate is (unknown + dropped) / everything.
	//
	// A FIRST-CLASS METRIC, not a diagnostic. A reflection system whose
	// abstention rate is near zero is lying: with no oracle, a synthetic
	// sensor and echo guards this strict, most commitments genuinely
	// cannot be judged. A LOW rate here is evidence the substantiation
	// gates are too loose and are reading echo, not evidence that
	// reflection is working well.
	AbstentionRate float64
}

// Judged is everything the abstention rate is computed over. Zero means
// the rate is undefined rather than zero — see Summary.
func (a Accuracy) Judged() int {
	return a.BorneOut + a.Falsified + a.Unknown + a.Dropped
}

func (r *Reflector) Accuracy() Accuracy {
	r.mu.Lock()
	defer r.mu.Unlock()

	a := Accuracy{Dropped: r.dropped}
	for _, p := range r.resolved {
		switch p.Verdict {
		case VerdictBorneOut:
			a.BorneOut++
		case VerdictFalsified:
			a.Falsified++
		default:
			a.Unknown++
		}
	}
	total := a.BorneOut + a.Falsified + a.Unknown + a.Dropped
	if total > 0 {
		a.AbstentionRate = float64(a.Unknown+a.Dropped) / float64(total)
	}
	return a
}

// ── Cluster metrics: unattributed on purpose ────────────────────────
//
// Watching the local cluster change after acting is the most valuable
// signal available and the most dangerous, for the same reason.
//
// ATTRIBUTION IS A CATEGORY ERROR AT THE MECHANISM LEVEL.
// ActWithholdTrust suppresses a peer's influence ON THIS AGENT — trust
// is never transmitted, and TrustTable's privacy is enforced down to
// TestCorroborationNeverDisclosesOpinionOfTheAsker. So local
// withholding CANNOT isolate a subject from anyone else. If a subject
// does become network-wide isolated, that is many agents independently
// reaching the same conclusion — which is corroboration, not efficacy.
// Crediting it to the local action would systematically over-credit
// whatever the agent happened to do.
//
// AND PER-ACTION ATTRIBUTION REINSTATES THE FORBIDDEN LOOP. plan.go
// enforces no-downward-writes structurally. Reading WorldModel DELTAS
// as per-action reward reinstates the cycle through the back door:
// actions → what this agent puts on the wire → peers' models → what
// they gossip back → read as "environmental feedback." The agent
// measures its own echo and calls it the world. That is verbatim the
// failure the planner was built to forbid.
//
// So cluster metrics are kept, aggregate-only, ATTRIBUTED TO NOTHING.

// ClusterHealth is the agent's read on its own neighbourhood — never on
// any single action's effect.
type ClusterHealth struct {
	Peers int

	// StaleFraction — peers past StaleThreshold.
	StaleFraction float64

	// TrustVariance — spread across the local trust table.
	TrustVariance float64

	// TrustBelowInitialFraction — peers now under initialTrust (0.5).
	TrustBelowInitialFraction float64

	// MeanCooperativeDanger — this agent's own blended score.
	MeanCooperativeDanger float64

	// AlertedFraction is the first-hand alarm indicator the
	// autoimmunity test reads against. Deliberately measured from the
	// Alerted affordance rather than from danger scores, because the
	// affordance bit is derived from what peers actually broadcast.
	AlertedFraction float64

	// GossipVolume — digests heard per window.
	GossipVolume int

	// SelfDivergence is how far THIS AGENT's own view sits from the
	// median of what its peers report, on the same normalized scale
	// Reinforce penalises with (gap / maxExpectedDangerGap, clamped to
	// 1). Zero means "I see what my neighbourhood sees."
	//
	// This is the missing term that made the first version of the
	// autoimmunity indicator unable to answer its own question, and
	// the flaw was found by running the demo rather than by reading it.
	// See SelfOutlier.
	SelfDivergence float64

	// SelfDivergenceKnown reports whether SelfDivergence could be
	// computed at all — a peer that has never broadcast a danger score
	// supplies no comparison, and an agent with no peers supplies
	// none either. Kept explicit so "not measurable" can never be read
	// as "measured, and zero", which is the same open-world discipline
	// VerdictUnknown and Sufficient already apply.
	SelfDivergenceKnown bool
}

// SelfOutlier reports whether this agent is the one out of step with
// its neighbourhood, rather than the other way round.
//
// ── Why this exists ─────────────────────────────────────────────────
//
// Reinforce penalises the GAP between a peer's danger score and this
// agent's own blended view — it has no idea which side of that gap is
// correct. So a single agent whose sensor is genuinely noisier than
// everyone else's disagrees with EVERY peer it has, loses trust in all
// of them at trustLoss per heartbeat, and drives its whole table to
// the floor within seconds.
//
// From the inside that is indistinguishable from the failure this
// indicator was built to catch: most of the table below initialTrust,
// nothing visibly alarming. An 8-node demo run made the ambiguity
// concrete — the ONLY two nodes that ever flagged autoimmunity were
// the two the script deliberately made 12x noisier than their peers,
// and every calm node sat at exactly 2/7 = 0.29 below initialTrust,
// those two noisy peers and nobody else.
//
// So the un-discriminated indicator answered a different question than
// the one it was asked. It could say "trust collapsed without visible
// cause" but not "and the cause is not me," which is precisely the
// distinction between an immune system attacking healthy tissue and a
// thermometer reading high.
//
// The check is deliberately available locally and costs no wire
// traffic: peers already broadcast their danger scores in every
// heartbeat, so the comparison is against evidence this agent was
// given rather than anything it asks for or infers.
//
// Compared against reputationCrossover — the exact normalized gap at
// which Reinforce's delta flips from reward to penalty — because that
// is the threshold that actually governs whether the disagreement is
// costing trust. Any other constant here would be a second, unanchored
// notion of "disagreement" in a codebase that already has one.
func (c ClusterHealth) SelfOutlier() bool {
	return c.SelfDivergenceKnown && c.SelfDivergence >= reputationCrossover
}

// Autoimmune reports whether this agent has quietly turned on its own
// healthy neighbourhood.
//
// This is the milestone's actual deliverable, and the instrument for a
// regulatory role the substrate currently lacks entirely: nothing today
// damps a false-alarm cascade, which is to say the system has an immune
// model with no analogue of tolerance.
//
// The reading Milestone 9 asked for, made mechanical: if most of the
// local table has fallen below "undecided" WHILE first-hand alarm
// indicators stay flat, then trustLoss's asymmetry is MALFUNCTION, not
// caution. A neighbourhood cannot be simultaneously untrustworthy and
// visibly fine.
//
// The SelfOutlier clause is the one this indicator shipped without and
// needed: without it, "my neighbourhood turned on me for no reason" and
// "I am the noisy one and disagree with everybody" produce the exact
// same reading, and the second is not autoimmunity at all — it is the
// trust system working as designed on an agent that is genuinely out
// of step. Autoimmunity is distrust without visible cause; a cause
// this agent can see in its OWN divergence is a visible cause.
func (c ClusterHealth) Autoimmune() bool {
	return c.Peers > 0 &&
		c.TrustBelowInitialFraction > autoimmunityFraction &&
		c.AlertedFraction == 0 &&
		c.MeanCooperativeDanger < watchThreshold &&
		!c.SelfOutlier()
}

// Explain renders the autoimmunity finding, or its absence, in one
// line — the README's explainability principle applied to a
// society-level reading rather than a per-agent one.
func (c ClusterHealth) Explain() string {
	if c.Autoimmune() {
		return fmt.Sprintf(
			"⚠ AUTOIMMUNITY: %.0f%% of peers below initialTrust while alerted=%.0f%% and mean cooperative danger=%.3f — distrust without visible cause",
			c.TrustBelowInitialFraction*100, c.AlertedFraction*100, c.MeanCooperativeDanger)
	}
	switch {
	case c.Peers == 0:
		return "no peers yet — nothing to assess"
	case c.AlertedFraction > 0:
		return fmt.Sprintf("distrust has visible cause (%.0f%% of peers currently alerted)", c.AlertedFraction*100)
	case c.TrustBelowInitialFraction > autoimmunityFraction && c.SelfOutlier():
		// Named separately from the generic "trust intact" branch
		// because it is a genuinely different finding, and the more
		// actionable of the two: the distrust is real, it just is not
		// the neighbourhood's fault.
		return fmt.Sprintf(
			"NOT autoimmunity: %.0f%% of peers below initialTrust, but THIS AGENT is the outlier (divergence %.2f from peer median, penalty threshold %.2f) — it disagrees with everyone, so trustLoss is working as designed",
			c.TrustBelowInitialFraction*100, c.SelfDivergence, reputationCrossover)
	case c.TrustBelowInitialFraction <= autoimmunityFraction:
		return fmt.Sprintf("trust broadly intact (%.0f%% below initialTrust, threshold %.0f%%)",
			c.TrustBelowInitialFraction*100, autoimmunityFraction*100)
	default:
		return fmt.Sprintf("mean cooperative danger %.3f is above watch threshold — distrust may be warranted",
			c.MeanCooperativeDanger)
	}
}

// ── Summary ─────────────────────────────────────────────────────────

// ReflectionSummary renders everything above as log-ready lines,
// appended to NetworkPicture rather than given a channel of its own —
// NetworkPicture is this codebase's single "what does this agent
// currently believe" surface, and two places to look for one answer is
// worse than one longer place.
func (r *Reflector) Summary(health ClusterHealth, now time.Time) string {
	acc := r.Accuracy()
	pending := len(r.Pending())

	var b strings.Builder
	fmt.Fprintf(&b, "REFLECTION (%s): %d pending, %d resolved",
		r.self, pending, acc.BorneOut+acc.Falsified+acc.Unknown)

	fmt.Fprintf(&b, "\n  prediction:  %d borne out / %d falsified / %d unknown",
		acc.BorneOut, acc.Falsified, acc.Unknown)
	if acc.Dropped > 0 {
		fmt.Fprintf(&b, " / %d dropped (ledger full)", acc.Dropped)
	}
	// "abstention 0.0%" on an empty tally reads as exactly the failure
	// this milestone warns about — a reflection layer confidently
	// resolving everything — when it in fact means nothing has been
	// judged yet. Never display "no data" as a rate.
	if acc.Judged() == 0 {
		b.WriteString("  (abstention n/a — nothing judged yet)")
	} else {
		fmt.Fprintf(&b, "  (abstention %.1f%%)", acc.AbstentionRate*100)
	}

	scores := r.Efficacy()
	if len(scores) == 0 {
		b.WriteString("\n  efficacy:    no commitments resolved yet")
	} else {
		for i, s := range scores {
			label := "efficacy:   "
			if i > 0 {
				label = "            "
			}
			fmt.Fprintf(&b, "\n  %s %s", label, s)
		}
	}

	divergence := "n/a"
	if health.SelfDivergenceKnown {
		divergence = fmt.Sprintf("%.2f", health.SelfDivergence)
	}
	fmt.Fprintf(&b, "\n  cluster:     peers=%d stale=%.2f trust_var=%.3f below_initial=%.2f alerted=%.2f mean_danger=%.3f self_divergence=%s gossip=%d",
		health.Peers, health.StaleFraction, health.TrustVariance,
		health.TrustBelowInitialFraction, health.AlertedFraction,
		health.MeanCooperativeDanger, divergence, health.GossipVolume)

	fmt.Fprintf(&b, "\n  society:     %s", health.Explain())

	return b.String()
}
