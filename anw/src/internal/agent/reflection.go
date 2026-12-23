package agent

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// ── Milestone 10: Reflection (Objective 12) ─────────────────────────
//
// Milestone 9 handed over two questions. This file answers both, and
// answers neither by making the agent smarter — it answers them by
// making it HONEST ABOUT WHAT IT DOES NOT KNOW.
//
//	once an agent has acted, how does it tell a plan that worked from a
//	plan that merely preceded a good outcome?
//
//	the observed trust collapse means trustLoss's asymmetry is currently
//	strong enough to make the network's most-gated action unreachable.
//	Reflection is the milestone that should decide whether that is
//	caution or malfunction.
//
// ── The prerequisite nobody had ─────────────────────────────────────
//
// Objective 12's first question is "what defines success?" — and until
// this milestone the substrate had no answer, not a weak one. There is
// no oracle. The sensor is synthetic. In live runs nobody reaches
// ALERT. ActEscalate has never fired outside a test fixture. Nothing
// anywhere says THAT WAS A REAL ANOMALY.
//
// Every reflection mechanism worth building assumes a reward signal
// already exists. Building the mechanisms before the signal does not
// stall — it CONFIDENTLY CONVERGES ON NOISE. So the first artifact
// here is not a learner. It is a predicate, and its default answer is
// "I don't know."
//
// ── This milestone changes NO behaviour. None. ──────────────────────
//
// No trust delta, no threshold move, no ladder reorder, no cooldown
// adjustment. Reflection computes and logs. That is the precedent this
// codebase has set twice and been right about twice (Advisory stayed
// observational for a full milestone; PictureInterval is documented as
// observability, not behavior), and the reason is sharper here than
// either: a system that starts learning from a broken measurement does
// not notice the measurement is broken. It gets very good at being
// wrong.

// Verdict is what reflection concluded about one resolved commitment.
type Verdict int

const (
	// VerdictUnknown — neither substantiated nor contradicted. THE
	// HONEST MAJORITY OUTCOME, and deliberately the zero value.
	//
	// Not a failure state and not an error path: it inherits directly
	// from WorldModel's open-world stance, where absence of evidence
	// means unknown and never false. A reflection system whose
	// abstention rate is near zero is lying, which is why
	// AbstentionRate is a first-class reported metric rather than a
	// diagnostic — it is the primary indicator of whether reflection is
	// measuring anything at all.
	VerdictUnknown Verdict = iota

	// VerdictBorneOut — the concern was independently substantiated by
	// enough mutually-unlinked origins, under the echo guards below.
	VerdictBorneOut

	// VerdictFalsified — the concern was actively CONTRADICTED by
	// first-hand observation: the subject stayed live, on-cadence and
	// calm for the whole window while nothing substantiated it.
	//
	// Deliberately a positive finding rather than an inference from
	// silence. Silence is unresolvable here by design — ignoring a
	// corroboration request is explicitly not a fault (no timeout, no
	// retry counter, no penalty), so absence of corroboration must
	// produce Unknown. A metric that can only move in one direction is
	// not a metric, which is why falsification needs its own grounds.
	VerdictFalsified
)

func (v Verdict) String() string {
	switch v {
	case VerdictBorneOut:
		return "borne_out"
	case VerdictFalsified:
		return "falsified"
	default:
		return "unknown"
	}
}

// ── Tuning constants ────────────────────────────────────────────────

const (
	// verdictWindow is how long a commitment waits for an outcome.
	// Matches escalationDuration — the longest-lasting action effect, so
	// no commitment outlives the window that judges it.
	verdictWindow = escalationDuration

	// ledgerLimit bounds commitments awaiting a verdict.
	// planBudgetActions (8) per planBudgetWindow (30s), over a 60s
	// verdictWindow, is at most 16 live commitments; 32 is 2x headroom,
	// bounded like every other structure in this codebase.
	ledgerLimit = 32

	// reflectionInterval is how often resolution runs. Reuses
	// reputationHalfLife so one pass covers exactly one plan-budget
	// window rather than introducing a fourth timescale.
	reflectionInterval = reputationHalfLife

	// minIndependentOrigins is how many mutually-unlinked origins must
	// substantiate a concern. 2 is the minimum at which "independent"
	// means anything; 3 is unreachable in the sparse topologies the demo
	// scripts build.
	minIndependentOrigins = 2

	// minEfficacySamples gates the efficacy contrast on BOTH arms.
	// Matches planBudgetActions: below one budget window's worth of
	// samples on each side, the difference is noise.
	minEfficacySamples = planBudgetActions

	// autoimmunityFraction is the share of the local trust table below
	// initialTrust that, combined with flat first-hand alarm indicators,
	// flags the network as turning on healthy peers. 0.5 is initialTrust
	// itself — more than half the table having fallen below "undecided"
	// is the threshold worth reporting.
	autoimmunityFraction = 0.5

	// minVerdictSamples is how many per-tick observations of a subject
	// are required before falsification may be claimed. Matches
	// sustainedTicks: at least as many observations as it takes to call
	// a status SUSTAINED rather than a blip. Below this, "stayed calm"
	// is an artifact of not having looked.
	minVerdictSamples = sustainedTicks
)

// ── PendingVerdict: the bounded ledger's entry ──────────────────────

// PendingVerdict is one commitment awaiting an outcome.
//
// Reflection needs outcomes that arrive after the acting agent would
// normally have forgotten the action. The tempting fix — give agents
// more memory — is wrong, and out of keeping with every other bound
// here (50 observations, 10 digests per origin, 12 facts per entity, 64
// entities, 3 relay hops). What is needed is not MORE memory but a
// DIFFERENT KIND: a narrow ledger of commitments awaiting a verdict.
type PendingVerdict struct {
	Action  Action
	Subject EntityID

	// Concern is what was believed AT COMMIT TIME — captured by value,
	// so a later change in the advisory cannot retroactively rewrite
	// what the agent was actually worried about when it acted.
	Concern Advisory

	// Goal is the disposition that motivated the commitment, kept so
	// efficacy can be reported per concern class without re-deriving it.
	Goal Goal

	CommittedAt time.Time
	ExpiresAt   time.Time

	// Eligible is what ELSE applied at commit time but did not fire.
	//
	// This is the quiet centrepiece of the milestone. It is the exact
	// denominator needed to separate CAUSING from PRECEDING: every
	// commitment records the actions that lost, so the agent can later
	// compare "outcomes when I did X" against "outcomes when X applied
	// and something else won." Cheap, local, and it turns the network's
	// own asynchrony into a free control group — see reflection_metrics.go.
	Eligible []Action

	// ── First-hand observation counters (decision 3) ────────────────
	//
	// Sampled once per tick while the commitment is live. Counters
	// rather than a remembered history, for the same reason everything
	// else here is bounded: a verdict should cost O(1) storage per
	// commitment however long the window is.
	Samples      int // ticks this subject was observed at all
	AlertedTicks int // ticks the subject carried the Alerted affordance
	StaleTicks   int // ticks the subject was past StaleThreshold

	// Sensor evidence: ticks the subject's own sensor was read, was at
	// least watch-grade, was alert-grade, and was alert-grade at the same
	// moment as each other peer's.
	SensorSamples int
	SensorWarm    int
	SensorHot     int
	Witnesses     map[EntityID]int

	// Resolved / Verdict are set once, by resolve, after ExpiresAt.
	Resolved bool
	Verdict  Verdict

	// Why records the one-line reason for the verdict — the same
	// explainability contract Advisory.Explanation and Plan.Explanation
	// already meet.
	Why string
}

// live reports whether the subject was continuously present and calm
// across the observation window, with enough samples to mean anything.
// This is the precise, field-anchored form of "stayed live, on-cadence
// and calm" — deliberately not left to prose, because every other
// threshold in this codebase names the exact predicate it tests.
func (p PendingVerdict) steadyAndCalm() bool {
	return p.Samples >= minVerdictSamples && p.AlertedTicks == 0 && p.StaleTicks == 0
}

// falsifiable reports whether this commitment's concern ASSERTED that
// something was wrong. Only an assertion can be contradicted.
//
// This distinction was missing at first, and the abstention rate caught
// it — which is the strongest argument for making that rate a
// first-class metric rather than a diagnostic. A live 6-node run
// reported "0 borne out / 15 falsified / 0 unknown, abstention 0.0%",
// and by this milestone's own standard a near-zero abstention rate
// means the measurement is lying.
//
// It was. Almost every concern in this substrate reads `verify`
// ("trust below cooperation threshold"), which is a statement of
// IGNORANCE about a peer's trustworthiness — not a claim that anything
// is wrong with it. A peer staying live, on-cadence and calm does not
// contradict uncertainty about whether to trust it: trust moves
// through Reinforce on agreement over time, and behaving calmly is not
// the same as having earned it. Counting calm as disconfirmation
// converted "I still don't know" into a confident verdict on every
// single commitment.
//
// So falsification is reserved for concerns that actually claimed
// trouble — escalate and watch. verify and unknown can only ever come
// out BorneOut (if independently substantiated) or Unknown, which is
// the honest pair of outcomes for a question the agent never had the
// evidence to settle.
func (p PendingVerdict) falsifiable() bool {
	switch p.Concern.Recommendation {
	case AdviseEscalate, AdviseWatch:
		return true
	default:
		return false
	}
}

// ── Reflector ───────────────────────────────────────────────────────

// Reflector owns the ledger, the resolved-verdict tallies, and the
// advisory-onset timestamps the echo guards need.
//
// Like Planner, it is a leaf: it holds no pointer to State, WorldModel,
// TrustTable or NeighborList, and every input arrives as a value. It
// therefore cannot write to anything below it in the pipeline even by
// accident — the same structural guarantee, extended one layer further
// up, and the reason "reflection changes no behaviour" is a property of
// the type signature rather than a promise in a comment.
type Reflector struct {
	mu   sync.Mutex
	self EntityID

	// Window is how long a commitment is watched before it is judged.
	Window time.Duration

	pending  []PendingVerdict
	resolved []PendingVerdict // bounded tally window, most recent first

	// dropped counts commitments the ledger had no room for.
	//
	// Overflow policy, stated rather than left to chance: a FULL LEDGER
	// REJECTS THE NEW COMMITMENT rather than evicting a live one.
	// Evicting mid-flight would discard observation counters already
	// accumulated and silently convert a nearly-resolved verdict into
	// nothing. Rejections are counted here and folded into the
	// abstention denominator, so a saturated ledger cannot make
	// AbstentionRate — the milestone's own honesty check — read better
	// than the truth.
	dropped int

	// advisoryOnset records when each subject's CURRENT advisory
	// recommendation first held. This is the timestamp gate's raw
	// material (decision 2b): a peer's agreement counts only if the
	// belief predates this agent's request, because a belief formed
	// afterwards may be this agent's own alarm returning.
	advisoryOnset map[EntityID]advisoryStamp

	// counted deduplicates substantiating origins across resolutions, so
	// one peer repeating itself cannot look like independent voices.
	sightings map[EntityID]map[EntityID]time.Time // subject → origin → first seen
}

// advisoryStamp is one subject's current recommendation and when it
// started.
type advisoryStamp struct {
	Recommendation string
	Since          time.Time
}

// resolvedTallyLimit bounds the resolved-verdict window efficacy and
// the summary read from. 4x ledgerLimit keeps several verdict windows
// of history without unbounded growth — the same "bounded like
// everything else" discipline.
const resolvedTallyLimit = 4 * ledgerLimit

func NewReflector(self EntityID) *Reflector {
	return &Reflector{
		self:          self,
		Window:        verdictWindow,
		advisoryOnset: make(map[EntityID]advisoryStamp),
		sightings:     make(map[EntityID]map[EntityID]time.Time),
	}
}

// Record files a committed plan into the ledger. Called by the agent
// immediately after a plan is committed, with the eligible-but-not-
// chosen set the planner computed during the same ladder walk.
//
// Returns false when the ledger was full — the caller does not need to
// care, but tests do.
func (r *Reflector) Record(p Plan, eligible []Action, concern Advisory, now time.Time) bool {
	if p.Action == ActNone {
		return false // an explicit no-op has no outcome to await
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.pending) >= ledgerLimit {
		r.dropped++
		return false
	}

	elig := make([]Action, len(eligible))
	copy(elig, eligible)

	r.pending = append(r.pending, PendingVerdict{
		Action:      p.Action,
		Subject:     p.Subject,
		Concern:     concern,
		Goal:        p.Goal,
		CommittedAt: now,
		ExpiresAt:   now.Add(r.Window),
		Eligible:    elig,
	})
	return true
}

// Observe samples first-hand facts about every live commitment's
// subject. Called once per tick from the agent loop, which is the only
// place that can see Neighbors and their affordances.
//
// alerted / stale are passed as plain values rather than looked up, so
// the Reflector keeps holding no reference to any live subsystem.
func (r *Reflector) Observe(alerted map[EntityID]bool, stale map[EntityID]bool, known map[EntityID]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i := range r.pending {
		p := &r.pending[i]
		if p.Resolved {
			continue
		}
		if !known[p.Subject] {
			// Subject is not in the neighbour table at all — nothing
			// first-hand to sample. Deliberately NOT counted as a
			// sample: an unobserved tick must never look like evidence
			// of calm.
			continue
		}
		p.Samples++
		if alerted[p.Subject] {
			p.AlertedTicks++
		}
		if stale[p.Subject] {
			p.StaleTicks++
		}
	}
}

// ObserveSensors samples what each live peer's OWN sensor reports.
//
// The echo guards below exist because belief spreads through
// cooperation, and in a fully connected mesh they reject everything:
// every pair of origins is linked. A peer's local DangerScore is not
// spread by cooperation, so two elevated sensors are two independent
// observations however well their owners know each other.
func (r *Reflector) ObserveSensors(danger map[EntityID]float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.pending {
		p := &r.pending[i]
		d, ok := danger[p.Subject]
		if !ok {
			continue
		}
		p.SensorSamples++
		if d >= watchThreshold {
			p.SensorWarm++
		}
		// Substantiation takes alert-grade readings from both sensors at
		// the same moment. Anything weaker is met by ordinary noise: two
		// quiet nodes each see a stray spike in most windows.
		if d < alertThreshold {
			continue
		}
		p.SensorHot++
		for id, od := range danger {
			if id != p.Subject && od >= alertThreshold {
				if p.Witnesses == nil {
					p.Witnesses = make(map[EntityID]int)
				}
				p.Witnesses[id]++
			}
		}
	}
}

// sensorOrigins lists who first-hand measured trouble: the subject,
// then any peer elevated in the same window. A peer's trouble says
// nothing about the subject unless the subject measured some too.
func (p PendingVerdict) sensorOrigins() []string {
	if p.SensorHot < minVerdictSamples {
		return nil
	}
	out := []string{string(p.Subject)}
	for id, n := range p.Witnesses {
		if n >= minVerdictSamples {
			out = append(out, string(id))
		}
	}
	sort.Strings(out)
	return out
}

// NoteAdvisory records when a subject's advisory recommendation last
// changed, feeding the timestamp gate. Called every tick from the agent
// with the current advisory per entity.
func (r *Reflector) NoteAdvisory(id EntityID, rec string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if cur, ok := r.advisoryOnset[id]; ok && cur.Recommendation == rec {
		return // unchanged; keep the ORIGINAL onset, not the latest tick
	}
	r.advisoryOnset[id] = advisoryStamp{Recommendation: rec, Since: now}
}

// AdvisoryOnset reports when this agent's current view of a subject
// began. Used to stamp outgoing corroboration replies so a RECIPIENT
// can apply its own timestamp gate — this agent tells peers when it
// formed the opinion, and they decide whether that predates their own
// alarm.
func (r *Reflector) AdvisoryOnset(id EntityID) (string, time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.advisoryOnset[id]
	return s.Recommendation, s.Since, ok
}

// Pending returns a copy of the live ledger, for tests and reporting.
func (r *Reflector) Pending() []PendingVerdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]PendingVerdict, len(r.pending))
	copy(out, r.pending)
	return out
}

// Resolved returns the bounded tally of judged commitments.
func (r *Reflector) Resolved() []PendingVerdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]PendingVerdict, len(r.resolved))
	copy(out, r.resolved)
	return out
}

// Dropped reports how many commitments the ledger had no room for.
func (r *Reflector) Dropped() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped
}

// ── Substantiation evidence ─────────────────────────────────────────

// substantiation is one piece of evidence that a concern about a
// subject was real, already filtered by the echo guards before it
// reaches the Reflector.
type substantiation struct {
	Origin EntityID
	At     time.Time
}

// reflectInputs is the read-only snapshot resolution runs against —
// same discipline as planInputs.
type reflectInputs struct {
	Now time.Time

	// Substantiations are per-subject evidence that survived the echo
	// guards in the agent (see Agent.substantiationsFor).
	Substantiations map[EntityID][]substantiation

	// Linked reports whether two origins are connected in this agent's
	// own WorldModel — the structural-independence test, computed
	// locally at zero wire cost and never from a peer's claim about
	// itself.
	Linked func(a, b EntityID) bool
}

// Resolve judges every expired commitment exactly once and returns how
// many it resolved.
//
// One pass, over expired commitments only, no re-litigation and no
// fixed-point iteration — the same single-pass discipline as
// pattern.go, advisory.go and the planner's ladder walk.
func (r *Reflector) Resolve(in reflectInputs) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	var stillPending []PendingVerdict
	resolvedCount := 0

	for _, p := range r.pending {
		if in.Now.Before(p.ExpiresAt) {
			stillPending = append(stillPending, p)
			continue
		}

		p.Verdict, p.Why = r.judgeLocked(p, in)
		p.Resolved = true
		resolvedCount++

		r.resolved = append([]PendingVerdict{p}, r.resolved...)
		if len(r.resolved) > resolvedTallyLimit {
			r.resolved = r.resolved[:resolvedTallyLimit]
		}
	}

	r.pending = stillPending
	return resolvedCount
}

// judgeLocked applies the three-valued predicate to one expired
// commitment.
func (r *Reflector) judgeLocked(p PendingVerdict, in reflectInputs) (Verdict, string) {
	// ── Borne out: enough MUTUALLY UNLINKED origins substantiated it ──
	origins := independentOrigins(in.Substantiations[p.Subject], p.CommittedAt, in.Linked)
	if len(origins) >= minIndependentOrigins {
		names := make([]string, 0, len(origins))
		for _, o := range origins {
			names = append(names, string(o))
		}
		sort.Strings(names)
		return VerdictBorneOut, fmt.Sprintf(
			"%d independent origin(s) substantiated the concern about %s (%v)",
			len(origins), p.Subject, names)
	}

	if sensors := p.sensorOrigins(); len(sensors) >= minIndependentOrigins {
		return VerdictBorneOut, fmt.Sprintf(
			"%d sensors were elevated while the concern about %s was live (%v)",
			len(sensors), p.Subject, sensors)
	}

	// ── Falsified: first-hand contradiction, not inferred from silence ──
	// Only a concern that ASSERTED trouble can be contradicted — see
	// falsifiable().
	if p.falsifiable() && p.steadyAndCalm() {
		return VerdictFalsified, fmt.Sprintf(
			"%s stayed live, on-cadence and calm across %d observed tick(s) and nothing substantiated the concern",
			p.Subject, p.Samples)
	}

	// An alarm the subject's own sensor never backed, through a whole
	// window of live contact, was borrowed from someone else.
	if p.falsifiable() && p.SensorSamples >= minVerdictSamples && p.SensorWarm == 0 && p.StaleTicks == 0 {
		return VerdictFalsified, fmt.Sprintf(
			"%s's own sensor stayed calm across %d sample(s), so the alarm had no first-hand basis",
			p.Subject, p.SensorSamples)
	}

	// ── Unknown: the honest majority outcome ────────────────────────
	switch {
	case !p.falsifiable():
		return VerdictUnknown, fmt.Sprintf(
			"concern about %s was %q — a statement of uncertainty, which calm behaviour cannot contradict; nothing substantiated it either",
			p.Subject, p.Concern.Recommendation)
	case p.Samples < minVerdictSamples:
		return VerdictUnknown, fmt.Sprintf(
			"only %d first-hand observation(s) of %s (need %d) — not enough to judge",
			p.Samples, p.Subject, minVerdictSamples)
	case len(origins) > 0:
		return VerdictUnknown, fmt.Sprintf(
			"%d origin(s) substantiated %s but %d independent are required",
			len(origins), p.Subject, minIndependentOrigins)
	default:
		return VerdictUnknown, fmt.Sprintf(
			"%s was neither substantiated nor steadily calm (%d alerted / %d stale of %d ticks)",
			p.Subject, p.AlertedTicks, p.StaleTicks, p.Samples)
	}
}

// independentOrigins filters substantiations down to a mutually
// unlinked set, applying the timestamp gate on the way.
//
// Decision 7's hop discipline and decision 2's echo guards have already
// been applied upstream (the agent only builds substantiations from
// Hops==0, escalate-grade evidence). What remains here is the part that
// needs the graph: two origins that this agent's own WorldModel says
// are connected would have heard it from each other, so they are ONE
// voice, not two.
func independentOrigins(subs []substantiation, committedAt time.Time, linked func(a, b EntityID) bool) []EntityID {
	var kept []EntityID

	// Deterministic order so the chosen independent set never varies
	// between two identical runs — same reason sortFacts exists.
	ordered := make([]substantiation, len(subs))
	copy(ordered, subs)
	sort.Slice(ordered, func(i, j int) bool {
		if !ordered[i].At.Equal(ordered[j].At) {
			return ordered[i].At.Before(ordered[j].At)
		}
		return ordered[i].Origin < ordered[j].Origin
	})

	for _, s := range ordered {
		// Timestamp gate (decision 2b): a belief formed AFTER this agent
		// committed may be this agent's own alarm coming back around.
		if s.At.After(committedAt) {
			continue
		}
		independent := true
		for _, k := range kept {
			if k == s.Origin || (linked != nil && linked(k, s.Origin)) {
				independent = false
				break
			}
		}
		if independent {
			kept = append(kept, s.Origin)
		}
	}
	return kept
}
