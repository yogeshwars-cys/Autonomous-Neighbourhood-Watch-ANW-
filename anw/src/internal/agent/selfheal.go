package agent

import (
	"log"
	"math"
	"time"
)

// ── Self-healing layer (Autonomous DTN Self-Healing Architecture) ───
//
// Extends Milestones 1-10 strictly within their existing invariants:
//   - Sense (§6, ANW tree need n4): tiered liveness (Alive -> Silent -> Dead)
//     with per-peer adaptive stale windows so slow-but-alive peers are not
//     falsely declared dead and missing evidence is not treated as guilt.
//   - Judge (§7.1, §7.2): bounded local-uncertainty-dependent peer influence
//     instead of fixed LocalWeight, plus per-peer epistemic uncertainty.
//   - Re-admit (§10): a peer returning from Dead enters probation with reduced
//     influence until it demonstrates consistent heartbeats and consensus
//     agreements.
//
// Opt-in via Agent.WithSelfHealing(). When nil, every code path executes
// the legacy Milestone 1-10 logic unchanged.

const (
	// uncertaintyWindow is the sample window for estimating local observation
	// sparsity and noise (§7.1). Matches the recent-window scale of State.History.
	uncertaintyWindow = 20

	// uncertaintyCVRef normalizes robust coefficient of variation (1.4826*MAD/|med|)
	// into [0, 1] local uncertainty (§7.1).
	uncertaintyCVRef = 0.3

	// LocalWeightMin and LocalWeightMax bound self-weight across [0.4, 0.8] (§7.2):
	// even at maximum local uncertainty, peers never exceed 60% combined influence
	// (influence without authority).
	LocalWeightMin = 0.4
	LocalWeightMax = 0.8

	// gapEWMAAlpha and minGapSamples govern the per-peer inter-arrival EWMA
	// for adaptive stale windows (§6, tree need n4).
	gapEWMAAlpha  = 0.2
	minGapSamples = 3

	// silentGapFactor, maxSilentFactor, and deadFactor define the tiered
	// liveness thresholds (§6):
	//   silentAfter = clamp(silentGapFactor*meanGap, StaleThreshold, maxSilentFactor*StaleThreshold)
	//   deadAfter   = deadFactor * silentAfter
	silentGapFactor = 3
	maxSilentFactor = 10
	deadFactor      = 5

	// probationHeartbeats, probationAgreements, and probationWeight govern
	// re-admission after Dead recovery (§10): returning peers must deliver
	// consecutive on-time heartbeats AND earn consensus agreements while
	// capped at 0.25x cooperation weight and initialTrust in the planner.
	probationHeartbeats = 5
	probationAgreements = 3
	probationWeight     = 0.25

	// peerUncertaintyK sets the prior pseudo-count for per-peer epistemic
	// uncertainty k / (k + agreements + disagreements) (§7.1).
	peerUncertaintyK = 10
)

// LivenessState represents the tiered reachability state of a peer (§6).
type LivenessState int

const (
	LiveAlive LivenessState = iota
	LiveSilent
	LiveDead
)

func (s LivenessState) String() string {
	switch s {
	case LiveAlive:
		return "ALIVE"
	case LiveSilent:
		return "SILENT"
	case LiveDead:
		return "DEAD"
	default:
		return "UNKNOWN"
	}
}

type peerHealth struct {
	lastTS            time.Time
	meanGap           float64 // seconds
	gaps              int
	state             LivenessState
	probation         bool
	probationLeft     int
	agreementsAtStart int
	probationStart    time.Time
}

// SelfHealStats records liveness and re-admission transitions observed
// by the self-healing layer.
type SelfHealStats struct {
	Silences            int
	Deaths              int
	Resumes             int
	Readmissions        int
	ProbationsStarted   int
	ProbationsCompleted int
	ReadmitTotal        time.Duration
}

// SelfHealing holds per-peer liveness tracking and re-admission state.
type SelfHealing struct {
	peers map[string]*peerHealth
	stats SelfHealStats
}

// NewSelfHealing creates an initialized SelfHealing tracker.
func NewSelfHealing() *SelfHealing {
	return &SelfHealing{
		peers: make(map[string]*peerHealth),
	}
}

// WithSelfHealing opts this agent into tiered liveness, re-admission
// probation, and uncertainty-weighted cooperation, returning the agent
// for chaining.
func (a *Agent) WithSelfHealing() *Agent {
	a.SelfHeal = NewSelfHealing()
	return a
}

// SelfHealStats returns a snapshot of self-healing counters, or a zero
// value if self-healing is not enabled.
func (a *Agent) SelfHealStats() SelfHealStats {
	if a.SelfHeal == nil {
		return SelfHealStats{}
	}
	return a.SelfHeal.stats
}

// staleFor returns the adaptive silent threshold for a peer, or
// a.StaleThreshold when self-healing is disabled or too few gaps have
// been observed.
func (a *Agent) staleFor(id string) time.Duration {
	if a.SelfHeal == nil {
		return a.StaleThreshold
	}
	ph, ok := a.SelfHeal.peers[id]
	if !ok || ph.gaps < minGapSamples {
		return a.StaleThreshold
	}
	adaptive := time.Duration(silentGapFactor * ph.meanGap * float64(time.Second))
	maxStale := time.Duration(maxSilentFactor) * a.StaleThreshold
	if adaptive < a.StaleThreshold {
		return a.StaleThreshold
	}
	if adaptive > maxStale {
		return maxStale
	}
	return adaptive
}

// deadAfter returns how long a peer may remain silent before it is
// declared Dead.
func (a *Agent) deadAfter(id string) time.Duration {
	return time.Duration(deadFactor) * a.staleFor(id)
}

// peerAlive reports whether id is considered currently alive at now.
// When SelfHeal is nil this delegates directly to Neighbors.IsAlive.
func (a *Agent) peerAlive(id string, now time.Time) bool {
	if a.SelfHeal == nil {
		return a.Neighbors.IsAlive(id, a.StaleThreshold)
	}
	if a.Neighbors == nil {
		return false
	}
	nb, ok := a.Neighbors.Get(id)
	if !ok {
		return false
	}
	return !nb.LastSeen.IsZero() && now.Sub(nb.LastSeen) <= a.staleFor(id)
}

// PeerAlive reports whether id is considered alive right now.
func (a *Agent) PeerAlive(id string) bool {
	if a.Neighbors == nil {
		return false
	}
	return a.peerAlive(id, timeNow())
}

// onProbation reports whether id is currently in post-recovery probation.
func (a *Agent) onProbation(id string) bool {
	if a.SelfHeal == nil {
		return false
	}
	ph, ok := a.SelfHeal.peers[id]
	return ok && ph.probation
}

// noteHeartbeat updates inter-arrival statistics, classifies Silent/Dead
// returns, and advances or resets re-admission probation. Must be called
// before Neighbors.Update overwrites prevLastSeen.
func (sh *SelfHealing) noteHeartbeat(a *Agent, id string, hbTimestamp, prevLastSeen, now time.Time) {
	ph, ok := sh.peers[id]
	if !ok {
		ph = &peerHealth{
			lastTS: hbTimestamp,
			state:  LiveAlive,
		}
		sh.peers[id] = ph
		if prevLastSeen.IsZero() {
			return
		}
	}

	refTS := prevLastSeen
	if refTS.IsZero() {
		refTS = ph.lastTS
	}
	if refTS.IsZero() {
		ph.lastTS = hbTimestamp
		ph.state = LiveAlive
		return
	}

	stale := a.staleFor(id)
	dead := a.deadAfter(id)
	gap := hbTimestamp.Sub(refTS)

	if gap > 0 && gap <= 2*stale {
		sec := gap.Seconds()
		if ph.gaps == 0 {
			ph.meanGap = sec
		} else {
			ph.meanGap = gapEWMAAlpha*sec + (1-gapEWMAAlpha)*ph.meanGap
		}
		ph.gaps++
	}

	agreements := 0
	if a.Trust != nil {
		agreements = a.Trust.Agreements(id)
	}

	startedNow := false
	if ph.state == LiveDead || gap > dead {
		delete(a.lastKnownDead, id)
		ph.probation = true
		ph.probationLeft = probationHeartbeats
		ph.agreementsAtStart = agreements
		ph.probationStart = now
		sh.stats.ProbationsStarted++
		sh.stats.Readmissions++
		startedNow = true
		log.Printf("[%s] ✓ peer %s RECOVERED — on probation", a.State.ID, id)
	} else if ph.state == LiveSilent {
		sh.stats.Resumes++
		log.Printf("[%s] peer %s resumed (was silent; no penalty)", a.State.ID, id)
	}

	if ph.probation && !startedNow {
		if gap <= stale {
			if ph.probationLeft > 0 {
				ph.probationLeft--
			}
		} else {
			ph.probationLeft = probationHeartbeats
		}
		if ph.probationLeft == 0 && agreements-ph.agreementsAtStart >= probationAgreements {
			ph.probation = false
			sh.stats.ProbationsCompleted++
			elapsed := now.Sub(ph.probationStart)
			if elapsed > 0 {
				sh.stats.ReadmitTotal += elapsed
			}
			log.Printf("[%s] ✓ peer %s re-admitted after %s", a.State.ID, id, elapsed.Round(time.Millisecond))
		}
	}

	ph.state = LiveAlive
	ph.lastTS = hbTimestamp
}

// checkNeighborLivenessTiered transitions peers through Alive -> Silent -> Dead
// using per-peer adaptive windows. Silent clears direct reachability in WorldModel
// as expired evidence without declaring the peer dead.
func (a *Agent) checkNeighborLivenessTiered(now time.Time) {
	if a.Neighbors == nil || a.SelfHeal == nil {
		return
	}
	sh := a.SelfHeal
	for _, nb := range a.Neighbors.All() {
		id := nb.ID
		if nb.LastSeen.IsZero() {
			continue
		}
		age := now.Sub(nb.LastSeen)
		stale := a.staleFor(id)
		dead := a.deadAfter(id)

		ph, ok := sh.peers[id]
		if !ok {
			ph = &peerHealth{
				lastTS: nb.LastSeen,
				state:  LiveAlive,
			}
			sh.peers[id] = ph
		}

		switch {
		case age > dead:
			if ph.state != LiveDead {
				ph.state = LiveDead
				sh.stats.Deaths++
				a.lastKnownDead[id] = true
				if a.World != nil {
					a.World.Forget(EntityID(a.State.ID), EntityID(id), RelReachableVia)
				}
				log.Printf("[%s] ☠ peer %s is UNREACHABLE (last seen %.1fs ago)", a.State.ID, id, age.Seconds())
				a.refreshAffordances(id, now)
			}
		case age > stale:
			if ph.state == LiveAlive {
				ph.state = LiveSilent
				sh.stats.Silences++
				if a.World != nil {
					a.World.Forget(EntityID(a.State.ID), EntityID(id), RelReachableVia)
				}
				log.Printf("[%s] peer %s is SILENT (missing evidence, not adverse; last seen %.1fs ago)", a.State.ID, id, age.Seconds())
				a.refreshAffordances(id, now)
			}
		}
	}
}

// localUncertainty estimates [0, 1] uncertainty over this agent's own
// observations from both sample sparsity and robust dispersion (MAD/median).
// Robust to single spikes by using medians rather than sample standard deviation.
func (s *State) localUncertainty() float64 {
	n := len(s.History)
	if n == 0 {
		return 1.0
	}
	samples := n
	if samples > uncertaintyWindow {
		samples = uncertaintyWindow
	}
	uSample := 1.0 - float64(samples)/float64(uncertaintyWindow)

	// Noise is measured on readings that looked normal. Including an
	// anomaly would make an agent doubt its sensor exactly when the
	// sensor is reporting something, and let calm peers outvote it.
	vals := append([]float64(nil), s.calmValues...)
	if len(vals) < uncertaintyWindow {
		vals = vals[:0]
		for _, obs := range s.History[n-samples:] {
			vals = append(vals, obs.Value)
		}
	}
	med := median(vals)
	devs := make([]float64, len(vals))
	for i, v := range vals {
		devs[i] = math.Abs(v - med)
	}
	mad := median(devs)
	denom := math.Abs(med)
	if denom < 1e-6 {
		denom = 1e-6
	}
	cv := 1.4826 * mad / denom
	uNoise := clamp(cv/uncertaintyCVRef, 0, 1)
	if uSample > uNoise {
		return uSample
	}
	return uNoise
}

// effectiveLocalWeight maps local uncertainty [0, 1] linearly into
// [LocalWeightMax, LocalWeightMin], bounded so peers never exceed 60% weight.
func effectiveLocalWeight(u float64) float64 {
	return LocalWeightMax - (LocalWeightMax-LocalWeightMin)*clamp(u, 0, 1)
}

// PeerLiveness reports the tier this agent currently places a peer in.
// Without the self-healing layer there are only two tiers.
func (a *Agent) PeerLiveness(id string) LivenessState {
	if a.PeerAlive(id) {
		return LiveAlive
	}
	if a.SelfHeal != nil {
		if ph, ok := a.SelfHeal.peers[id]; ok && ph.state != LiveDead {
			return LiveSilent
		}
	}
	return LiveDead
}
