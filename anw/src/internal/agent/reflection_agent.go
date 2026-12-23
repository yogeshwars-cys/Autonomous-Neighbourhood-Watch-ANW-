package agent

import (
	"math"
	"sort"
	"time"
)

// ── Milestone 10: wiring reflection into the agent ──────────────────
//
// reflection.go and reflection_metrics.go are leaves — they hold no
// pointer to any live subsystem and every input arrives as a value.
// This file is the only place that reads State, Neighbors, TrustTable
// and WorldModel on reflection's behalf, and it is deliberately the
// only place that COULD write anything.
//
// It writes nothing. That is the milestone's central claim and
// TestReflectionChangesNoBehaviour asserts it end to end.

// WithReflection (Milestone 10 / Objective 12) opts this agent into
// self-evaluation and returns it for chaining, matching the additive
// pattern of every capability before it.
//
// Most useful with WithPlanner() also in effect — reflection judges
// COMMITMENTS, and without a planner there are none. It is deliberately
// not an error to enable it alone: an agent with no planner simply
// keeps an empty ledger and still reports cluster health, which is the
// half of this milestone that needs no commitments at all.
func (a *Agent) WithReflection() *Agent {
	a.Reflector = NewReflector(EntityID(a.State.ID))
	return a
}

// WithReflectionWindow sets how long a commitment is watched before it
// is judged (default verdictWindow), for deployments whose anomalies
// play out faster or slower than a minute.
func (a *Agent) WithReflectionWindow(w time.Duration) *Agent {
	if a.Reflector != nil && w > 0 {
		a.Reflector.Window = w
	}
	return a
}

// reflectTick runs the per-tick half of reflection: sample first-hand
// facts about live commitments, and record when advisories changed.
//
// Called from the tick path AFTER plan(), so a commitment made this
// tick is already in the ledger and starts accumulating observations
// immediately.
func (a *Agent) reflectTick(now time.Time) {
	if a.Reflector == nil {
		return
	}

	alerted := make(map[EntityID]bool)
	stale := make(map[EntityID]bool)
	known := make(map[EntityID]bool)

	if a.Neighbors != nil {
		for _, nb := range a.Neighbors.All() {
			id := EntityID(nb.ID)
			known[id] = true
			alerted[id] = nb.Affordances.Has(Alerted)
			stale[id] = !a.peerAlive(nb.ID, now)
		}
	}

	// This agent counts as observable about itself — a commitment whose
	// subject is self is judged against its own Status, which is the
	// most first-hand evidence there is.
	self := EntityID(a.State.ID)
	known[self] = true
	alerted[self] = a.State.Status == StatusAlert

	a.Reflector.Observe(alerted, stale, known)

	// A peer's DangerScore is its own sensor's opinion, before any
	// cooperation, so unlike Status it cannot be this agent's alarm
	// coming back around.
	if a.Neighbors != nil {
		danger := make(map[EntityID]float64)
		for _, nb := range a.Neighbors.All() {
			if a.peerAlive(nb.ID, now) {
				danger[EntityID(nb.ID)] = nb.DangerScore
			}
		}
		a.Reflector.ObserveSensors(danger)
	}

	// Advisory onset feeds the timestamp gate. Recorded here rather
	// than inside Advise so that Advise stays pure — a property
	// TestAdvisoryNeverMutatesAgentState already pins down.
	for id, adv := range a.AdviseAll() {
		a.Reflector.NoteAdvisory(id, adv.Recommendation, now)
	}
}

// reflect runs the per-window half: resolve every expired commitment
// exactly once. Driven by its own ticker in Run(), at
// reflectionInterval.
func (a *Agent) reflect(now time.Time) int {
	if a.Reflector == nil {
		return 0
	}
	resolved := a.Reflector.Resolve(reflectInputs{
		Now:             now,
		Substantiations: a.substantiations(now),
		Linked:          a.entitiesLinked,
	})
	if resolved > 0 && a.Explainer != nil {
		nowAuto := a.clusterHealth().Autoimmune()
		for _, pv := range a.Reflector.Resolved() {
			a.Explainer.ResolveOutcome(pv.Subject, pv.Action, pv.CommittedAt, pv.Verdict, nowAuto)
		}
	}
	return resolved
}

// ── The echo guards (decision 2 and 7) ──────────────────────────────

// substantiations gathers, per subject, the evidence that a concern
// about it was real — with every echo guard applied BEFORE anything
// reaches the Reflector.
//
// This is where the milestone earns its scepticism. LocalWeight = 0.6
// means 40% of every peer's danger score comes from ITS peers,
// including this agent. Cooperation exists to make belief spread; that
// is exactly what disqualifies it as a validator of belief. Unguarded,
// the loop is:
//
//	I alarm → I broadcast → neighbours' cooperative scores rise →
//	their advisories shift → they "independently confirm" me
//
// The more effective the alarm-spreading, the stronger the false
// confirmation. Four guards, all locally computed, none requiring a
// wire change beyond the one timestamp Corroboration already carries:
//
//	(a) VERIFY IS THE NULL HYPOTHESIS; ONLY ESCALATE IS SIGNAL.
//	    Live runs show advisories reading `verify` for essentially every
//	    peer, reason "trust below cooperation threshold" — a 29-node run
//	    was `verify` or `unknown` on all 481 decisions, nothing else.
//	    Counting `verify` as corroboration would yield a ~100%
//	    confirmation rate independent of reality.
//
//	(b) TIMESTAMP GATE. A reply counts only if the responder's belief
//	    PREDATES this agent's commitment. Applied in
//	    independentOrigins, using the Since the responder stamped.
//
//	(c) HOPS == 0 ONLY. maxRelayHops = 3 gives an alarm three hops to
//	    launder itself into apparent third-party news, and
//	    SelectForGossip compounds it by preferring high-importance
//	    digests — which tracks danger, so returning digests are
//	    preferentially the high-alarm ones, precisely the population
//	    most likely to be echoes. Relayed evidence is context, never
//	    substantiation.
//
//	(d) STRUCTURAL INDEPENDENCE. Applied downstream in
//	    independentOrigins, from this agent's OWN WorldModel — never
//	    from a responder's claim about itself, which
//	    TestReceivedCorroborationCannotSatisfyFirstHand already forbids
//	    from satisfying local gates. Reflection must not reintroduce
//	    what the planner rejected.
func (a *Agent) substantiations(now time.Time) map[EntityID][]substantiation {
	out := make(map[EntityID][]substantiation)

	// Guard (a) + (b): corroboration replies, escalate-grade only, with
	// the responder's own onset timestamp carried for the gate.
	for subject, replies := range a.Corroborations {
		for _, c := range replies {
			if c.Recommendation != AdviseEscalate {
				continue // verify/unknown/watch/ignore are not signal
			}
			if c.From == a.State.ID {
				continue // never corroborate yourself
			}
			at := c.Since
			if at.IsZero() {
				// A responder that did not stamp its belief cannot pass
				// the timestamp gate. Treating an unstamped reply as
				// "arbitrarily old" would let the oldest guard be
				// bypassed by simply omitting a field.
				continue
			}
			out[subject] = append(out[subject], substantiation{
				Origin: EntityID(c.From),
				At:     at,
			})
		}
	}

	// Guard (c): a subject's OWN first-hand, unrelayed alarm digest.
	// Hops == 0 means it arrived directly from the origin, so it has
	// had no opportunity to be laundered through the relay path.
	for originID, digests := range a.PeerEvents {
		origin := EntityID(originID)
		for _, d := range digests {
			if d.Hops != 0 {
				continue
			}
			if d.OriginID == a.State.ID {
				continue
			}
			// Only genuinely alarming episodes substantiate a concern;
			// a RECOVERY digest is evidence the concern resolved, not
			// that it was real.
			if d.Kind != EpisodeSpike && d.Kind != EpisodeSustained {
				continue
			}
			if d.DangerScore < alertThreshold {
				continue
			}
			out[origin] = append(out[origin], substantiation{
				Origin: origin,
				At:     d.Timestamp,
			})
		}
	}

	return out
}

// entitiesLinked reports whether this agent's own WorldModel places two
// entities in contact — the structural-independence test.
//
// Two origins that are linked would plausibly have heard the claim from
// each other, which makes them ONE voice rather than two. Computed from
// the Milestone 8 graph at zero wire cost, and only from relations this
// agent recorded itself.
func (a *Agent) entitiesLinked(x, y EntityID) bool {
	if a.World == nil || x == y {
		return x == y
	}
	for _, rel := range []Relation{RelReachableVia, RelSameSegment} {
		if _, ok := a.World.Get(x, y, rel); ok {
			return true
		}
		if _, ok := a.World.Get(y, x, rel); ok {
			return true
		}
	}
	return false
}

// ── Cluster health ──────────────────────────────────────────────────

// median of a slice of readings. Sorts a copy — the caller's slice is
// built fresh per call, but mutating an argument to a read-only
// measurement would be exactly the kind of downward write this whole
// layer exists not to do.
func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	mid := len(s) / 2
	if len(s)%2 == 1 {
		return s[mid]
	}
	return (s[mid-1] + s[mid]) / 2
}

// clusterHealth measures the neighbourhood, attributed to nothing.
func (a *Agent) clusterHealth() ClusterHealth {
	var h ClusterHealth
	if a.Neighbors == nil {
		return h
	}

	all := a.Neighbors.All()
	h.Peers = len(all)
	if h.Peers == 0 {
		return h
	}

	now := timeNow()
	staleN, alertedN := 0, 0
	peerDangers := make([]float64, 0, len(all))
	for _, nb := range all {
		if !a.peerAlive(nb.ID, now) {
			staleN++
		}
		if nb.Affordances.Has(Alerted) {
			alertedN++
		}
		peerDangers = append(peerDangers, nb.DangerScore)
	}
	h.StaleFraction = float64(staleN) / float64(h.Peers)
	h.AlertedFraction = float64(alertedN) / float64(h.Peers)
	h.MeanCooperativeDanger = a.State.CooperativeDanger

	// Self-divergence: am I the one out of step? Measured against the
	// MEDIAN peer rather than the mean, deliberately — the mean is
	// dragged by exactly the noisy minority this check exists to tell
	// apart from a noisy self, so a single screaming peer would make a
	// perfectly ordinary agent look divergent.
	//
	// Compared against CooperativeDanger rather than the raw
	// DangerScore because CooperativeDanger is precisely what
	// Reinforce measures every peer's gap against — this reading has
	// to describe the quantity that actually moves trust, not a
	// related one.
	if len(peerDangers) > 0 {
		gap := math.Abs(a.State.CooperativeDanger - median(peerDangers))
		h.SelfDivergence = math.Min(gap/maxExpectedDangerGap, 1.0)
		h.SelfDivergenceKnown = true
	}

	if a.Trust != nil {
		snap := a.Trust.Snapshot()
		if n := len(snap); n > 0 {
			var sum, belowN float64
			for _, v := range snap {
				sum += v
				if v < initialTrust {
					belowN++
				}
			}
			mean := sum / float64(n)
			var variance float64
			for _, v := range snap {
				d := v - mean
				variance += d * d
			}
			h.TrustVariance = variance / float64(n)
			h.TrustBelowInitialFraction = belowN / float64(n)
		}
	}

	for _, digests := range a.PeerEvents {
		h.GossipVolume += len(digests)
	}

	return h
}

// ClusterHealth returns the current neighbourhood health snapshot, or a
// zero value when reflection is not enabled.
func (a *Agent) ClusterHealth() ClusterHealth {
	if a.Reflector == nil {
		return ClusterHealth{}
	}
	return a.clusterHealth()
}

// ReflectionSummary renders reflection for NetworkPicture. Empty when
// reflection was never enabled, so Milestone 1-9 output stays
// byte-for-byte unchanged.
func (a *Agent) ReflectionSummary() string {
	if a.Reflector == nil {
		return ""
	}
	return a.Reflector.Summary(a.clusterHealth(), timeNow())
}
