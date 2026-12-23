package agent

import (
	"fmt"
	"math/bits"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── Milestone 11: Explainability (Objective 13) ──────────────────────
//
// Combines two complementary views of every decision:
//   1. Machine view: chronological bitplane trace slices (inspired by
//      Wormhole's compact bitplane codes and PDV-SSE's mistake memory
//      with conflict masks), allowing an agent to compare current
//      situations against past decisions by Hamming distance and adjust
//      a bounded nuclear preference parameter without mutating organ
//      internals (thresholds or TrustTable).
//   2. Human view: deterministic decision tree traversal logs and a
//      per-peer autoimmunity audit trail (completing M10's handoff).
//
// Opt-in via Agent.WithExplainability(). When nil, M1-M10 behaviour is
// completely unchanged.

const (
	traceMemoryLimit = 64
	traceSliceLen    = 8
	traceMatchRadius = 4 // max Hamming distance per slice for nearest match

	maxActionBias = 0.25
	biasStep      = 0.05
)

// TraceOutcome classifies the measured environmental effect of a decision
// once its reflection window closes.
type TraceOutcome int

const (
	OutcomeNeutral TraceOutcome = iota
	OutcomePositive
	OutcomeNegative
)

func (o TraceOutcome) String() string {
	switch o {
	case OutcomePositive:
		return "positive"
	case OutcomeNegative:
		return "negative"
	default:
		return "neutral"
	}
}

// TraceMask mirrors PDV-SSE's mistake-memory drop masks so conflicting
// traces cancel out instead of oscillating the learnable preference.
type TraceMask int

const (
	TraceLive TraceMask = iota
	TraceConflict
)

func (m TraceMask) String() string {
	if m == TraceConflict {
		return "conflict"
	}
	return "live"
}

// BitplaneInputs captures the read-only pipeline state for one tick's
// bitplane projection.
type BitplaneInputs struct {
	SelfStatus        Status
	EventType         EventType
	LocalUncertainty  float64
	SubjectAffordance AffordanceFlags
	Goal              Goal
	Action            Action
	FirstHand         bool
	Probation         bool
	Quarantined       bool
	Autoimmune        bool
	SelfOutlier       bool
	SilentPeers       int
	DeadPeers         int
	RawAdvisory       string
	EffectiveAdvisory string
	Throttled         bool
}

func advisoryCode(rec string) uint64 {
	switch rec {
	case AdviseIgnore:
		return 1
	case AdviseWatch:
		return 2
	case AdviseVerify:
		return 3
	case AdviseEscalate:
		return 4
	default:
		return 0
	}
}

// ProjectBitplane packs one tick's decision context into a deterministic
// uint64 bitplane slice.
func ProjectBitplane(in BitplaneInputs) uint64 {
	var b uint64
	b |= uint64(in.SelfStatus&0x3) << 0
	b |= uint64(in.EventType&0x7) << 2
	uBucket := uint64(clamp(in.LocalUncertainty*4, 0, 3))
	b |= (uBucket & 0x3) << 5
	b |= uint64(in.SubjectAffordance&0xF) << 7
	b |= uint64(in.Goal&0x3) << 11
	b |= uint64(in.Action&0x7) << 13
	if in.FirstHand {
		b |= 1 << 16
	}
	if in.Probation {
		b |= 1 << 17
	}
	if in.Quarantined {
		b |= 1 << 18
	}
	if in.Autoimmune {
		b |= 1 << 19
	}
	if in.SelfOutlier {
		b |= 1 << 20
	}
	b |= uint64(minCap3(in.SilentPeers)) << 21
	b |= uint64(minCap3(in.DeadPeers)) << 23
	b |= (advisoryCode(in.RawAdvisory) & 0x7) << 25
	b |= (advisoryCode(in.EffectiveAdvisory) & 0x7) << 28
	if in.Throttled {
		b |= 1 << 31
	}
	return b
}

func minCap3(n int) int {
	if n <= 0 {
		return 0
	}
	if n >= 3 {
		return 3
	}
	return n
}

// DecisionTrace stores a chronological sequence of bitplane slices for a
// committed decision, its human-readable tree traversal, and its closed
// environmental outcome.
type DecisionTrace struct {
	ID          int
	CommittedAt time.Time
	Subject     EntityID
	Action      Action
	Goal        Goal
	Slices      []uint64
	TreeLog     string
	Outcome     TraceOutcome
	Mask        TraceMask
	Resolved    bool

	// Baseline environmental health at commit time for delta comparison.
	CommitAutoimmune bool
	CommitAlerted    float64
}

// HammingDistance computes the average per-slice Hamming distance between
// two chronological bitplane traces over their overlapping prefix.
func (d DecisionTrace) HammingDistance(other []uint64) int {
	n := len(d.Slices)
	if len(other) < n {
		n = len(other)
	}
	if n == 0 {
		return 64
	}
	total := 0
	for i := 0; i < n; i++ {
		total += bits.OnesCount64(d.Slices[i] ^ other[i])
	}
	return total / n
}

// Explainer maintains chronological bitplane traces, human tree logs,
// and a bounded learnable preference vector over Actions.
type Explainer struct {
	mu       sync.RWMutex
	self     EntityID
	nextID   int
	traces   []DecisionTrace
	bias     map[Action]float64
	recentBP []uint64
}

// NewExplainer creates an initialized Explainer for an agent.
func NewExplainer(self EntityID) *Explainer {
	return &Explainer{
		self: self,
		bias: make(map[Action]float64),
	}
}

// WithExplainability (Milestone 11 / Objective 13) opts this agent into
// bitplane trace slices, decision-tree traversal logs, and autoimmunity
// peer audits.
func (a *Agent) WithExplainability() *Agent {
	a.Explainer = NewExplainer(EntityID(a.State.ID))
	return a
}

// ActionBias returns the current learned preference weight for a.
func (e *Explainer) ActionBias(a Action) float64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.bias[a]
}

// NoteTickBitplane appends the current tick's bitplane slice to the
// rolling window and to any still-open traces up to traceSliceLen.
func (e *Explainer) NoteTickBitplane(bp uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.recentBP = append(e.recentBP, bp)
	if len(e.recentBP) > traceSliceLen {
		e.recentBP = e.recentBP[len(e.recentBP)-traceSliceLen:]
	}
	for i := range e.traces {
		if !e.traces[i].Resolved && len(e.traces[i].Slices) < traceSliceLen {
			e.traces[i].Slices = append(e.traces[i].Slices, bp)
		}
	}
}

// RecordDecision stores a new DecisionTrace seeded with the initial
// bitplane slice and its formatted tree traversal log.
func (e *Explainer) RecordDecision(p Plan, bp uint64, treeLog string, autoimmune bool, alertedFrac float64) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.nextID++
	tr := DecisionTrace{
		ID:               e.nextID,
		CommittedAt:      p.Committed,
		Subject:          p.Subject,
		Action:           p.Action,
		Goal:             p.Goal,
		Slices:           []uint64{bp},
		TreeLog:          treeLog,
		Mask:             TraceLive,
		CommitAutoimmune: autoimmune,
		CommitAlerted:    alertedFrac,
	}
	e.traces = append(e.traces, tr)
	if len(e.traces) > traceMemoryLimit {
		e.traces = e.traces[len(e.traces)-traceMemoryLimit:]
	}
	return tr.ID
}

// ResolveOutcome evaluates a closed commitment against environmental
// metrics, applies PDV-SSE conflict masking against similar past traces,
// and updates the bounded learnable action bias.
func (e *Explainer) ResolveOutcome(subject EntityID, act Action, committedAt time.Time, verdict Verdict, nowAutoimmune bool) TraceOutcome {
	e.mu.Lock()
	defer e.mu.Unlock()

	idx := -1
	for i := len(e.traces) - 1; i >= 0; i-- {
		if e.traces[i].Subject == subject && e.traces[i].Action == act && e.traces[i].CommittedAt.Equal(committedAt) && !e.traces[i].Resolved {
			idx = i
			break
		}
	}
	if idx < 0 {
		return OutcomeNeutral
	}

	tr := &e.traces[idx]
	tr.Resolved = true

	outcome := OutcomeNeutral
	switch verdict {
	case VerdictBorneOut:
		if !nowAutoimmune || tr.CommitAutoimmune {
			outcome = OutcomePositive
		} else {
			outcome = OutcomeNegative
		}
	case VerdictFalsified:
		outcome = OutcomeNegative
	case VerdictUnknown:
		if tr.CommitAutoimmune && !nowAutoimmune {
			outcome = OutcomePositive
		} else if !tr.CommitAutoimmune && nowAutoimmune {
			outcome = OutcomeNegative
		}
	}
	tr.Outcome = outcome

	if outcome == OutcomeNeutral {
		return outcome
	}

	// PDV-SSE conflict mask: if a live past trace with the same action
	// within traceMatchRadius had the opposite outcome, mask both and
	// skip updating the learnable bias.
	conflict := false
	for i := range e.traces {
		if i == idx || !e.traces[i].Resolved || e.traces[i].Mask == TraceConflict {
			continue
		}
		if e.traces[i].Action != act || e.traces[i].Outcome == OutcomeNeutral {
			continue
		}
		if e.traces[i].HammingDistance(tr.Slices) <= traceMatchRadius && e.traces[i].Outcome != outcome {
			e.traces[i].Mask = TraceConflict
			tr.Mask = TraceConflict
			conflict = true
		}
	}

	if !conflict {
		cur := e.bias[act]
		if outcome == OutcomePositive {
			cur += biasStep
		} else {
			cur -= biasStep
		}
		e.bias[act] = clamp(cur, -maxActionBias, maxActionBias)
	}

	return outcome
}

// NearestMatch finds the closest resolved, non-conflicted past trace to
// the current bitplane window within traceMatchRadius.
func (e *Explainer) NearestMatch(window []uint64) (DecisionTrace, int, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	bestDist := traceMatchRadius + 1
	var best DecisionTrace
	found := false
	for _, tr := range e.traces {
		if !tr.Resolved || tr.Mask == TraceConflict {
			continue
		}
		d := tr.HammingDistance(window)
		if d < bestDist {
			bestDist = d
			best = tr
			found = true
		}
	}
	return best, bestDist, found
}

// Traces returns a copy of recorded decision traces.
func (e *Explainer) Traces() []DecisionTrace {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]DecisionTrace, len(e.traces))
	copy(out, e.traces)
	return out
}

// TreeLogInputs bundles the exact context rendered into a human-readable
// decision tree traversal log.
type TreeLogInputs struct {
	AgentID       string
	Plan          Plan
	RawAdv        Advisory
	EffAdv        Advisory
	Trust         float64
	TrustTrace    string
	PeerU         float64
	Liveness      string
	Probation     bool
	FirstHand     bool
	Throttled     bool
	Quarantined   bool
	LocalU        float64
	LocalW        float64
	ActionBias    float64
	Bitplane      uint64
	MatchSummary  string
}

// FormatDecisionTree renders a deterministic, inspectable tree traversal
// log for human operators.
func FormatDecisionTree(in TreeLogInputs) string {
	var b strings.Builder
	fmt.Fprintf(&b, "DECISION TREE [%s @ %s]\n", in.AgentID, in.Plan.Committed.Format("15:04:05.000"))
	fmt.Fprintf(&b, "├─ Goal: %s (subject=%s)\n", in.Plan.Goal, in.Plan.Subject)
	fmt.Fprintf(&b, "├─ Advisory: raw=%s -> effective=%s (%s)\n", in.RawAdv.Recommendation, in.EffAdv.Recommendation, in.EffAdv.Explanation)
	fmt.Fprintf(&b, "├─ Peer: %s | peer_u=%.2f live=%s probation=%v\n", in.TrustTrace, in.PeerU, in.Liveness, in.Probation)
	fmt.Fprintf(&b, "├─ Gates: first_hand=%v throttled=%v quarantined=%v local_u=%.2f local_w=%.2f\n",
		in.FirstHand, in.Throttled, in.Quarantined, in.LocalU, in.LocalW)
	fmt.Fprintf(&b, "├─ Action: %s (withheld=%v, bias=%+.2f) — %s\n",
		in.Plan.Action, in.Plan.Eligible, in.ActionBias, in.Plan.Explanation)
	fmt.Fprintf(&b, "└─ Bitplane: 0x%08x (%s)", in.Bitplane, in.MatchSummary)
	return b.String()
}

// AutoimmunityAudit produces M10's inherited M11 deliverable: a per-peer
// trace showing exactly which disagreements pushed peers below initialTrust.
func (a *Agent) AutoimmunityAudit() string {
	if a.Trust == nil {
		return "autoimmunity audit: networking/trust disabled"
	}
	snap := a.Trust.Snapshot()
	if len(snap) == 0 {
		return "autoimmunity audit: no peers tracked"
	}
	ids := make([]string, 0, len(snap))
	for id := range snap {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var b strings.Builder
	health := a.ClusterHealth()
	fmt.Fprintf(&b, "AUTOIMMUNITY AUDIT (%s): %s\n", a.State.ID, health.Explain())
	for _, id := range ids {
		live := "ALIVE"
		if a.Neighbors != nil {
			if !a.peerAlive(id, timeNow()) {
				live = "SILENT/DEAD"
			}
		}
		prob := a.onProbation(id)
		fmt.Fprintf(&b, "  - %s | u=%.2f | %s | probation=%v\n",
			a.Trust.ReputationTrace(id), a.Trust.Uncertainty(id), live, prob)
	}
	return strings.TrimRight(b.String(), "\n")
}
