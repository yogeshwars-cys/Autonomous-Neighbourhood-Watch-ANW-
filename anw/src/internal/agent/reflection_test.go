package agent

import (
	"strings"
	"testing"
	"time"
)

// ── Milestone 10 property tests ─────────────────────────────────────

func reflectorWith(t *testing.T, self EntityID) *Reflector {
	t.Helper()
	return NewReflector(self)
}

// commit files a resolved commitment directly, bypassing the agent, so
// verdict/efficacy maths can be exercised without a live network.
func commit(r *Reflector, action Action, subject EntityID, eligible []Action, now time.Time) {
	commitConcern(r, action, subject, eligible, Advisory{AdviseVerify, "test concern"}, now)
}

// commitAlarm files a commitment whose concern ASSERTED trouble — the
// only kind that calm behaviour can contradict. See falsifiable().
func commitAlarm(r *Reflector, action Action, subject EntityID, eligible []Action, now time.Time) {
	commitConcern(r, action, subject, eligible, Advisory{AdviseEscalate, "test alarm"}, now)
}

func commitConcern(r *Reflector, action Action, subject EntityID, eligible []Action, concern Advisory, now time.Time) {
	r.Record(Plan{
		Subject: subject, Executor: r.self, Action: action,
		Goal: GoalResolveUncertainty, Explanation: "test",
		Committed: now,
	}, eligible, concern, now)
}

// ── Verdicts: Unknown is the honest default ─────────────────────────

func TestVerdictUnknownIsTheZeroValueAndTheDefault(t *testing.T) {
	// A reflection system whose abstention rate is near zero is lying.
	// Unknown being the zero value is what makes "I don't know" the
	// outcome a bug falls into, rather than a confident wrong answer.
	var v Verdict
	if v != VerdictUnknown {
		t.Fatalf("zero Verdict = %v, want unknown", v)
	}

	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActObserveCloser, "b", nil, base)

	// No substantiation, no observations at all.
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	res := r.Resolved()
	if len(res) != 1 {
		t.Fatalf("resolved %d commitments, want 1", len(res))
	}
	if res[0].Verdict != VerdictUnknown {
		t.Errorf("verdict = %s, want unknown when nothing was learned", res[0].Verdict)
	}
	if res[0].Why == "" {
		t.Error("every verdict must carry a reason")
	}
}

func TestUnobservedTicksNeverLookLikeCalm(t *testing.T) {
	// The subtle failure this guards: if a subject is absent from the
	// neighbour table, counting the tick as a "sample" would let
	// never-having-looked masquerade as first-hand evidence of calm, and
	// falsify concerns the agent had no grounds to falsify.
	r := reflectorWith(t, "self")
	base := time.Now()
	commitAlarm(r, ActObserveCloser, "ghost", nil, base)

	for i := 0; i < 50; i++ {
		r.Observe(map[EntityID]bool{}, map[EntityID]bool{}, map[EntityID]bool{}) // ghost not known
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	res := r.Resolved()
	if res[0].Verdict == VerdictFalsified {
		t.Error("an unobserved subject was falsified — never having looked is not evidence of calm")
	}
	if res[0].Samples != 0 {
		t.Errorf("samples = %d, want 0 for a subject never in the neighbour table", res[0].Samples)
	}
}

func TestFalsifiedRequiresSustainedFirstHandCalm(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	commitAlarm(r, ActObserveCloser, "b", nil, base)

	known := map[EntityID]bool{"b": true}
	calm := map[EntityID]bool{}
	for i := 0; i < minVerdictSamples; i++ {
		r.Observe(calm, calm, known)
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	res := r.Resolved()
	if res[0].Verdict != VerdictFalsified {
		t.Errorf("verdict = %s (%s), want falsified after sustained first-hand calm",
			res[0].Verdict, res[0].Why)
	}
}

func TestOneAlertedTickBlocksFalsification(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	commitAlarm(r, ActObserveCloser, "b", nil, base)

	known := map[EntityID]bool{"b": true}
	for i := 0; i < 40; i++ {
		alerted := map[EntityID]bool{}
		if i == 20 {
			alerted["b"] = true // one blip anywhere in the window
		}
		r.Observe(alerted, map[EntityID]bool{}, known)
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	if v := r.Resolved()[0].Verdict; v == VerdictFalsified {
		t.Error("a subject that alerted mid-window must not be reported as contradicted")
	}
}

func TestTooFewSamplesCannotFalsify(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	commitAlarm(r, ActObserveCloser, "b", nil, base)

	known := map[EntityID]bool{"b": true}
	for i := 0; i < minVerdictSamples-1; i++ {
		r.Observe(map[EntityID]bool{}, map[EntityID]bool{}, known)
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	res := r.Resolved()
	if res[0].Verdict != VerdictUnknown {
		t.Errorf("verdict = %s with only %d samples, want unknown", res[0].Verdict, res[0].Samples)
	}
	if !strings.Contains(res[0].Why, "not enough") {
		t.Errorf("reason %q should name insufficient observation", res[0].Why)
	}
}

// ── The echo guards ─────────────────────────────────────────────────

func TestSubstantiationRequiresIndependentOrigins(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActRequestCorroboration, "b", nil, base)

	// One origin, however loudly, is not independent corroboration.
	r.Resolve(reflectInputs{
		Now: base.Add(2 * verdictWindow),
		Substantiations: map[EntityID][]substantiation{
			"b": {
				{Origin: "x", At: base.Add(-time.Second)},
				{Origin: "x", At: base.Add(-2 * time.Second)},
				{Origin: "x", At: base.Add(-3 * time.Second)},
			},
		},
		Linked: func(a, b EntityID) bool { return false },
	})

	if v := r.Resolved()[0].Verdict; v == VerdictBorneOut {
		t.Error("one origin repeating itself was counted as independent corroboration")
	}
}

func TestLinkedOriginsCountAsOneVoice(t *testing.T) {
	// Two origins this agent's own graph says are connected would
	// plausibly have heard it from each other — one voice, not two.
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActRequestCorroboration, "b", nil, base)

	r.Resolve(reflectInputs{
		Now: base.Add(2 * verdictWindow),
		Substantiations: map[EntityID][]substantiation{
			"b": {
				{Origin: "x", At: base.Add(-time.Second)},
				{Origin: "y", At: base.Add(-time.Second)},
			},
		},
		Linked: func(a, b EntityID) bool { return true }, // x and y are connected
	})

	if v := r.Resolved()[0].Verdict; v == VerdictBorneOut {
		t.Error("two structurally linked origins were counted as independent")
	}
}

func TestTimestampGateRejectsBeliefFormedAfterTheConcern(t *testing.T) {
	// The echo this milestone exists to refuse: I alarm, I broadcast,
	// neighbours' scores rise, they "confirm" me. A belief formed AFTER
	// the commitment may be this agent's own alarm coming back.
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActRequestCorroboration, "b", nil, base)

	r.Resolve(reflectInputs{
		Now: base.Add(2 * verdictWindow),
		Substantiations: map[EntityID][]substantiation{
			"b": {
				{Origin: "x", At: base.Add(time.Second)}, // AFTER the concern
				{Origin: "y", At: base.Add(2 * time.Second)},
			},
		},
		Linked: func(a, b EntityID) bool { return false },
	})

	if v := r.Resolved()[0].Verdict; v == VerdictBorneOut {
		t.Error("beliefs formed after the concern were counted as corroboration — that is the echo loop")
	}
}

func TestIndependentUnlinkedPriorOriginsDoSubstantiate(t *testing.T) {
	// The positive control. Without it, every guard test above could
	// pass simply because substantiation is impossible.
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActRequestCorroboration, "b", nil, base)

	r.Resolve(reflectInputs{
		Now: base.Add(2 * verdictWindow),
		Substantiations: map[EntityID][]substantiation{
			"b": {
				{Origin: "x", At: base.Add(-time.Minute)},
				{Origin: "y", At: base.Add(-time.Minute)},
			},
		},
		Linked: func(a, b EntityID) bool { return false },
	})

	res := r.Resolved()
	if res[0].Verdict != VerdictBorneOut {
		t.Fatalf("verdict = %s (%s), want borne_out — the gates are unreachable, making the guard tests vacuous",
			res[0].Verdict, res[0].Why)
	}
	if !strings.Contains(res[0].Why, "independent") {
		t.Errorf("reason %q should name the independent origins", res[0].Why)
	}
}

// ── Ledger bounds and overflow accounting (gap 4) ───────────────────

func TestLedgerIsBoundedAndOverflowIsCounted(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()

	for i := 0; i < ledgerLimit*3; i++ {
		commit(r, ActObserveCloser, EntityID("peer-"+string(rune('a'+i%26))+string(rune('a'+i/26))), nil, base)
	}

	if n := len(r.Pending()); n > ledgerLimit {
		t.Errorf("ledger holds %d commitments, limit is %d", n, ledgerLimit)
	}
	if r.Dropped() == 0 {
		t.Error("overflow was silent — dropped commitments must be counted")
	}
}

func TestDroppedCommitmentsInflateAbstentionRatherThanVanish(t *testing.T) {
	// A saturated ledger must not make the honesty check read better
	// than the truth.
	r := reflectorWith(t, "self")
	base := time.Now()

	for i := 0; i < ledgerLimit*2; i++ {
		commit(r, ActObserveCloser, EntityID("peer-"+string(rune('a'+i%26))+string(rune('a'+i/26))), nil, base)
	}
	// Resolve everything that fit, all as borne out, to push the
	// non-abstention count as high as it can go.
	subs := map[EntityID][]substantiation{}
	for _, p := range r.Pending() {
		subs[p.Subject] = []substantiation{
			{Origin: "x", At: base.Add(-time.Minute)},
			{Origin: "y", At: base.Add(-time.Minute)},
		}
	}
	r.Resolve(reflectInputs{
		Now: base.Add(2 * verdictWindow), Substantiations: subs,
		Linked: func(a, b EntityID) bool { return false },
	})

	acc := r.Accuracy()
	if acc.Dropped == 0 {
		t.Fatal("test premise broken: expected drops")
	}
	if acc.AbstentionRate == 0 {
		t.Error("every resolved commitment was confident and drops were ignored — abstention understated")
	}
}

func TestFullLedgerRejectsNewRatherThanEvictingLive(t *testing.T) {
	// Evicting mid-flight would discard observation counters already
	// accumulated and silently convert a nearly-resolved verdict into
	// nothing.
	r := reflectorWith(t, "self")
	base := time.Now()

	commit(r, ActObserveCloser, "first", nil, base)
	for i := 0; i < ledgerLimit*2; i++ {
		commit(r, ActObserveCloser, EntityID("flood-"+string(rune('a'+i%26))+string(rune('a'+i/26))), nil, base)
	}

	found := false
	for _, p := range r.Pending() {
		if p.Subject == "first" {
			found = true
		}
	}
	if !found {
		t.Error("the earliest live commitment was evicted by later arrivals")
	}
}

func TestActNoneIsNeverLedgered(t *testing.T) {
	r := reflectorWith(t, "self")
	now := time.Now()
	if r.Record(Plan{Subject: "b", Action: ActNone, Explanation: "nothing to do"}, nil, Advisory{}, now) {
		t.Error("an explicit no-op has no outcome to await and must not enter the ledger")
	}
	if len(r.Pending()) != 0 {
		t.Error("ActNone entered the ledger")
	}
}

// ── Efficacy: the sharpest self-test ────────────────────────────────

func TestNoOpActionMeasuresNearZeroEfficacy(t *testing.T) {
	// THE milestone self-test. ActObserveCloser is currently a no-op —
	// nothing consumes the attention set. If a suspicion is confirmed
	// after an ObserveCloser commitment, the identical outcome would
	// have occurred had the agent done nothing.
	//
	// So a no-op must measure ~0. If it measures high, THE METRIC IS
	// BROKEN — that reading would falsify the efficacy contrast, not
	// vindicate the action.
	r := reflectorWith(t, "self")
	base := time.Now()

	// Outcomes are decided by a coin that has nothing to do with the
	// action taken — exactly the situation a no-op is in.
	for i := 0; i < minEfficacySamples*4; i++ {
		subject := EntityID("peer-" + string(rune('a'+i%26)) + string(rune('a'+i/26)))
		borne := i%2 == 0

		// Half the time ObserveCloser fires with RecordEvidence eligible;
		// half the time the reverse. Same outcome distribution either way.
		if i%4 < 2 {
			commit(r, ActObserveCloser, subject, []Action{ActRecordEvidence}, base)
		} else {
			commit(r, ActRecordEvidence, subject, []Action{ActObserveCloser}, base)
		}

		subs := map[EntityID][]substantiation{}
		if borne {
			subs[subject] = []substantiation{
				{Origin: "x", At: base.Add(-time.Minute)},
				{Origin: "y", At: base.Add(-time.Minute)},
			}
		}
		r.Resolve(reflectInputs{
			Now: base.Add(2 * verdictWindow), Substantiations: subs,
			Linked: func(a, b EntityID) bool { return false },
		})
	}

	for _, s := range r.Efficacy() {
		if s.Action != ActObserveCloser {
			continue
		}
		if !s.Sufficient {
			t.Fatalf("no-op efficacy never reached sufficient samples (%d fired / %d withheld)",
				s.FiredN, s.WithheldN)
		}
		if s.Delta > 0.15 || s.Delta < -0.15 {
			t.Errorf("no-op action measured efficacy %+.3f — a no-op cannot have an effect, so THE METRIC is broken", s.Delta)
		}
		return
	}
	t.Fatal("ActObserveCloser never appeared in the efficacy table")
}

func TestEfficacyReportsInsufficientRatherThanZero(t *testing.T) {
	// "No data" must never be displayed as "no effect".
	r := reflectorWith(t, "self")
	base := time.Now()

	commit(r, ActRequestCorroboration, "b", []Action{ActWithholdTrust}, base)
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	for _, s := range r.Efficacy() {
		if s.Sufficient {
			t.Errorf("%s reported as sufficient on %d/%d samples", s.Action, s.FiredN, s.WithheldN)
		}
		if !strings.Contains(s.String(), "n/a") {
			t.Errorf("insufficient score rendered as %q, want an explicit n/a", s.String())
		}
	}
}

func TestEfficacyDetectsAGenuinelyEffectiveAction(t *testing.T) {
	// The positive control for the no-op test: if the contrast cannot
	// detect a real difference, a near-zero reading proves nothing.
	r := reflectorWith(t, "self")
	base := time.Now()

	for i := 0; i < minEfficacySamples*3; i++ {
		subject := EntityID("peer-" + string(rune('a'+i%26)) + string(rune('a'+i/26)))

		// RequestCorroboration fires and is ALWAYS borne out;
		// WithholdTrust is eligible-but-withheld on those, and when it
		// fires the outcome is never borne out.
		var borne bool
		if i%2 == 0 {
			commit(r, ActRequestCorroboration, subject, []Action{ActWithholdTrust}, base)
			borne = true
		} else {
			commit(r, ActWithholdTrust, subject, []Action{ActRequestCorroboration}, base)
			borne = false
		}

		subs := map[EntityID][]substantiation{}
		if borne {
			subs[subject] = []substantiation{
				{Origin: "x", At: base.Add(-time.Minute)},
				{Origin: "y", At: base.Add(-time.Minute)},
			}
		}
		r.Resolve(reflectInputs{
			Now: base.Add(2 * verdictWindow), Substantiations: subs,
			Linked: func(a, b EntityID) bool { return false },
		})
	}

	for _, s := range r.Efficacy() {
		if s.Action == ActRequestCorroboration && s.Sufficient {
			if s.Delta <= 0.3 {
				t.Errorf("a strongly effective action measured only %+.3f — the contrast cannot detect real effects", s.Delta)
			}
			return
		}
	}
	t.Fatal("request_corroboration never reached sufficient samples")
}

// ── Autoimmunity: the milestone's deliverable ───────────────────────

func TestAutoimmunityFiresOnDistrustWithoutVisibleCause(t *testing.T) {
	h := ClusterHealth{
		Peers:                     10,
		TrustBelowInitialFraction: 0.8,
		AlertedFraction:           0,
		MeanCooperativeDanger:     0.05,
	}
	if !h.Autoimmune() {
		t.Error("widespread distrust with no visible alarm should read as autoimmunity")
	}
	if !strings.Contains(h.Explain(), "AUTOIMMUNITY") {
		t.Errorf("explanation %q does not name the finding", h.Explain())
	}
}

func TestAutoimmunityStaysSilentWhenDistrustHasCause(t *testing.T) {
	// A neighbourhood cannot be simultaneously untrustworthy and
	// visibly fine — but when it IS visibly alarming, distrust is
	// warranted and must not be flagged as malfunction.
	cases := []struct {
		name string
		h    ClusterHealth
	}{
		{"peers are actually alerting", ClusterHealth{
			Peers: 10, TrustBelowInitialFraction: 0.9,
			AlertedFraction: 0.4, MeanCooperativeDanger: 0.05}},
		{"danger is genuinely elevated", ClusterHealth{
			Peers: 10, TrustBelowInitialFraction: 0.9,
			AlertedFraction: 0, MeanCooperativeDanger: 0.65}},
		{"trust is broadly intact", ClusterHealth{
			Peers: 10, TrustBelowInitialFraction: 0.1,
			AlertedFraction: 0, MeanCooperativeDanger: 0.05}},
		{"no peers at all", ClusterHealth{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.h.Autoimmune() {
				t.Errorf("autoimmunity flagged when %s", tc.name)
			}
			if tc.h.Explain() == "" {
				t.Error("every cluster reading must be explainable")
			}
		})
	}
}

// ── Self-outlier: the discrimination the indicator shipped without ──

func TestSelfOutlierIsNotAutoimmunity(t *testing.T) {
	// Identical on every field the original predicate read: most of the
	// table below initialTrust, nothing alerting, cooperative danger
	// below watchThreshold. The ONLY difference is that this agent
	// knows it disagrees with its own neighbourhood — which makes the
	// distrust caused rather than causeless.
	h := ClusterHealth{
		Peers:                     10,
		TrustBelowInitialFraction: 0.9,
		AlertedFraction:           0,
		MeanCooperativeDanger:     0.05,
		SelfDivergence:            0.95,
		SelfDivergenceKnown:       true,
	}
	if !h.SelfOutlier() {
		t.Fatal("divergence of 0.95 is far past the penalty threshold and must read as self-outlier")
	}
	if h.Autoimmune() {
		t.Error("an agent that disagrees with everyone is not being attacked by its neighbourhood")
	}
	if strings.Contains(h.Explain(), "⚠ AUTOIMMUNITY") {
		t.Errorf("explanation still claims autoimmunity: %s", h.Explain())
	}
	if !strings.Contains(h.Explain(), "THIS AGENT is the outlier") {
		t.Errorf("explanation does not name the real cause: %s", h.Explain())
	}
}

func TestSelfOutlierThresholdIsTheTrustPenaltyThreshold(t *testing.T) {
	// The divergence at which this reading flips must be the SAME
	// divergence at which Reinforce starts costing trust. Any other
	// constant would be a second, unanchored notion of "disagreement".
	below := ClusterHealth{Peers: 4, SelfDivergenceKnown: true,
		SelfDivergence: reputationCrossover - 0.01}
	atOrAbove := ClusterHealth{Peers: 4, SelfDivergenceKnown: true,
		SelfDivergence: reputationCrossover}

	if below.SelfOutlier() {
		t.Error("divergence below the penalty threshold is net-rewarded and is not outlier behaviour")
	}
	if !atOrAbove.SelfOutlier() {
		t.Error("divergence at the penalty threshold is where trust starts eroding and must count")
	}
}

func TestUnmeasurableDivergenceNeverMasqueradesAsAgreement(t *testing.T) {
	// Open-world discipline, the same rule VerdictUnknown and
	// EfficacyScore.Sufficient already follow: never read "could not
	// measure" as "measured, and fine". An unknown divergence must not
	// silently suppress the autoimmunity finding.
	h := ClusterHealth{
		Peers:                     10,
		TrustBelowInitialFraction: 0.9,
		AlertedFraction:           0,
		MeanCooperativeDanger:     0.05,
		SelfDivergence:            0.99, // set, but never measured
		SelfDivergenceKnown:       false,
	}
	if h.SelfOutlier() {
		t.Error("an unmeasured divergence must never satisfy the outlier test")
	}
	if !h.Autoimmune() {
		t.Error("with no divergence reading available the finding must stand, not be silently dropped")
	}
}

// ── Abstention: no data is not a rate ───────────────────────────────

func TestAbstentionIsNeverDisplayedAsZeroWhenNothingWasJudged(t *testing.T) {
	// "abstention 0.0%" reads as exactly the failure this milestone
	// warns about — reflection confidently resolving everything — when
	// it actually means nothing has been judged yet.
	r := reflectorWith(t, "self")
	out := r.Summary(ClusterHealth{Peers: 3}, time.Now())

	if strings.Contains(out, "abstention 0.0%") {
		t.Errorf("empty tally rendered as a 0%% abstention rate: %s", out)
	}
	if !strings.Contains(out, "abstention n/a") {
		t.Errorf("empty tally must say so explicitly: %s", out)
	}

	// And once something IS judged, the real rate comes back.
	now := time.Now()
	commit(r, ActObserveCloser, "b", nil, now)
	r.Resolve(reflectInputs{Now: now.Add(2 * verdictWindow)})
	if got := r.Summary(ClusterHealth{Peers: 3}, now); !strings.Contains(got, "abstention 100.0%") {
		t.Errorf("a judged tally must report its real rate: %s", got)
	}
}

// ── Summary and determinism ─────────────────────────────────────────

func TestReflectionSummaryIsExplainableAndDeterministic(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	for i := 0; i < 5; i++ {
		commit(r, ActRequestCorroboration, EntityID("peer-"+string(rune('a'+i))), []Action{ActWithholdTrust}, base)
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	h := ClusterHealth{Peers: 5, TrustBelowInitialFraction: 0.8, MeanCooperativeDanger: 0.05}
	first := r.Summary(h, base)

	for _, want := range []string{"REFLECTION", "prediction:", "abstention", "efficacy:", "cluster:", "society:"} {
		if !strings.Contains(first, want) {
			t.Errorf("summary missing %q:\n%s", want, first)
		}
	}
	for i := 0; i < 20; i++ {
		if got := r.Summary(h, base); got != first {
			t.Fatal("summary varies between identical calls")
		}
	}
}

func TestResolutionIsSinglePassAndNeverRelitigates(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActObserveCloser, "b", nil, base)

	if n := r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)}); n != 1 {
		t.Fatalf("first pass resolved %d, want 1", n)
	}
	if n := r.Resolve(reflectInputs{Now: base.Add(3 * verdictWindow)}); n != 0 {
		t.Errorf("second pass resolved %d — a commitment must be judged exactly once", n)
	}
	if len(r.Resolved()) != 1 {
		t.Errorf("resolved tally holds %d entries after two passes", len(r.Resolved()))
	}
}

func TestUnexpiredCommitmentsAreNotJudgedEarly(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActObserveCloser, "b", nil, base)

	if n := r.Resolve(reflectInputs{Now: base.Add(verdictWindow / 2)}); n != 0 {
		t.Errorf("resolved %d commitments before the window closed", n)
	}
	if len(r.Pending()) != 1 {
		t.Error("the commitment should still be pending")
	}
}

func TestResolvedTallyIsBounded(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()

	for round := 0; round < 20; round++ {
		at := base.Add(time.Duration(round) * 2 * verdictWindow)
		for i := 0; i < ledgerLimit; i++ {
			commit(r, ActObserveCloser, EntityID("p"+string(rune('a'+i%26))+string(rune('a'+i/26))), nil, at)
		}
		r.Resolve(reflectInputs{Now: at.Add(2 * verdictWindow)})
	}

	if n := len(r.Resolved()); n > resolvedTallyLimit {
		t.Errorf("resolved tally grew to %d, limit is %d", n, resolvedTallyLimit)
	}
}

// ── Advisory onset (the timestamp gate's raw material) ──────────────

func TestAdvisoryOnsetKeepsTheOriginalTimeWhileUnchanged(t *testing.T) {
	r := reflectorWith(t, "self")
	base := time.Now()

	r.NoteAdvisory("b", AdviseVerify, base)
	for i := 1; i < 10; i++ {
		r.NoteAdvisory("b", AdviseVerify, base.Add(time.Duration(i)*time.Second))
	}

	rec, since, ok := r.AdvisoryOnset("b")
	if !ok || rec != AdviseVerify {
		t.Fatalf("onset = %q (ok=%v), want verify", rec, ok)
	}
	if !since.Equal(base) {
		t.Errorf("onset drifted to %v — an unchanged opinion must keep its ORIGINAL start, or the timestamp gate always passes", since)
	}

	// A genuine change restarts the clock.
	r.NoteAdvisory("b", AdviseEscalate, base.Add(time.Minute))
	if _, since, _ := r.AdvisoryOnset("b"); !since.Equal(base.Add(time.Minute)) {
		t.Error("a changed recommendation must restart the onset clock")
	}
}

// ── Falsification is only for concerns that asserted trouble ────────

func TestUncertaintyConcernsAreNeverFalsifiedByCalm(t *testing.T) {
	// The bug the abstention rate caught: almost every concern in this
	// substrate reads `verify` ("trust below cooperation threshold"),
	// which is a statement of IGNORANCE. A peer behaving calmly does not
	// contradict uncertainty about whether to trust it — counting it as
	// disconfirmation turned every commitment into a confident verdict
	// and drove abstention to 0%.
	r := reflectorWith(t, "self")
	base := time.Now()
	commit(r, ActRequestCorroboration, "b", nil, base) // verify-grade concern

	known := map[EntityID]bool{"b": true}
	for i := 0; i < 40; i++ {
		r.Observe(map[EntityID]bool{}, map[EntityID]bool{}, known)
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	res := r.Resolved()
	if res[0].Verdict == VerdictFalsified {
		t.Error("a verify-grade concern was falsified by calm — calm does not contradict uncertainty")
	}
	if res[0].Verdict != VerdictUnknown {
		t.Errorf("verdict = %s, want unknown", res[0].Verdict)
	}
	if !strings.Contains(res[0].Why, "uncertainty") {
		t.Errorf("reason %q should explain why calm could not settle it", res[0].Why)
	}
}

func TestAbstentionStaysHighForUncertaintyConcerns(t *testing.T) {
	// The system-level consequence, asserted directly: a run made
	// entirely of verify-grade concerns against a calm network must
	// abstain, not report confidence.
	r := reflectorWith(t, "self")
	base := time.Now()

	known := map[EntityID]bool{}
	for i := 0; i < 12; i++ {
		id := EntityID("peer-" + string(rune('a'+i)))
		commit(r, ActRequestCorroboration, id, nil, base)
		known[id] = true
	}
	for i := 0; i < 40; i++ {
		r.Observe(map[EntityID]bool{}, map[EntityID]bool{}, known)
	}
	r.Resolve(reflectInputs{Now: base.Add(2 * verdictWindow)})

	acc := r.Accuracy()
	if acc.AbstentionRate < 0.9 {
		t.Errorf("abstention %.1f%% on an all-uncertainty workload — near-total abstention is the honest result here",
			acc.AbstentionRate*100)
	}
}
