package agent

import (
	"strings"
	"testing"
	"time"
)

// ── Milestone 10 end-to-end ─────────────────────────────────────────
//
// reflection_test.go exercises the verdict and efficacy maths against a
// hand-built Reflector. These drive the REAL agent, to confirm
// reflection is actually wired into the tick loop, the heartbeat path
// and the plan-commit path — and, above all, that it changes nothing.

func reflectTestAgent(id string) *Agent {
	a := New(id, constantSensor(1), 10*time.Millisecond)
	a.WithNetwork(nopCommunicator{}, nil, 10*time.Millisecond)
	a.WithWorldModel()
	a.WithPlanner()
	a.WithReflection()
	a.StaleThreshold = time.Minute
	return a
}

// ── The central claim: reflection changes NO behaviour ──────────────

func TestReflectionChangesNoBehaviour(t *testing.T) {
	// Two identical agents fed identical input, one reflecting and one
	// not, must reach identical conclusions. If reflection ever gains a
	// write path, this is what catches it.
	withRef := reflectTestAgent("self")
	noRef := New("self", constantSensor(1), 10*time.Millisecond)
	noRef.WithNetwork(nopCommunicator{}, nil, 10*time.Millisecond)
	noRef.WithWorldModel()
	noRef.WithPlanner()
	noRef.StaleThreshold = time.Minute

	base := time.Now()
	for i := 0; i < 30; i++ {
		at := base.Add(time.Duration(i) * 100 * time.Millisecond)
		for _, peer := range []string{"b", "c", "d"} {
			hb := Heartbeat{
				ID: peer, Status: "ALERT", DangerScore: 0.9, Timestamp: at,
				KnownPeers: map[string]string{"e": "127.0.0.1:9005"},
			}
			withRef.receiveHeartbeat(hb)
			noRef.receiveHeartbeat(hb)
		}
		obs := Observation{Timestamp: at, Value: 40}
		withRef.State.Observe(obs)
		noRef.State.Observe(obs)
		withRef.cooperate()
		noRef.cooperate()
		withRef.updateWorld(at)
		noRef.updateWorld(at)
		withRef.plan()
		noRef.plan()
		withRef.reflectTick(at)
	}

	// Floats are compared with a tolerance, and the reason is a real
	// finding rather than a fudge: CooperativeDangerScore sums peer
	// contributions in NeighborList.All() order, which is Go map
	// iteration order, which is randomised per run. Floating-point
	// addition is not associative, so two agents fed byte-identical
	// input legitimately differ in the last few ULPs.
	//
	// Verified to be PRE-EXISTING (Milestone 5) by running two agents
	// that BOTH have reflection disabled — they diverge by the same
	// magnitude, and more so under -race, which perturbs map iteration
	// further.
	//
	// The tolerance is set against the SMALLEST REAL behavioural
	// difference rather than guessed: the least reflection could
	// possibly do is cause one extra or missing Reinforce call, worth
	// trustGain = 0.02. 1e-3 is 20x below that floor and roughly 500x
	// above the observed accumulation (~2e-6 over 30 ticks), so this
	// still fails loudly if reflection ever gains a write path while
	// not failing on arithmetic noise.
	const tol = 1e-3
	if !floatsClose(withRef.State.DangerScore, noRef.State.DangerScore, tol) {
		t.Errorf("danger diverged: %.9f vs %.9f", withRef.State.DangerScore, noRef.State.DangerScore)
	}
	if !floatsClose(withRef.State.CooperativeDanger, noRef.State.CooperativeDanger, tol) {
		t.Errorf("cooperative danger diverged: %.9f vs %.9f",
			withRef.State.CooperativeDanger, noRef.State.CooperativeDanger)
	}
	if withRef.State.Status != noRef.State.Status {
		t.Errorf("status diverged: %s vs %s", withRef.State.Status, noRef.State.Status)
	}
	if withRef.World.Len() != noRef.World.Len() {
		t.Errorf("graph diverged: %d vs %d facts", withRef.World.Len(), noRef.World.Len())
	}
	for _, id := range []string{"b", "c", "d"} {
		if !floatsClose(withRef.Trust.TrustOf(id), noRef.Trust.TrustOf(id), tol) {
			t.Errorf("trust in %s diverged: %.9f vs %.9f",
				id, withRef.Trust.TrustOf(id), noRef.Trust.TrustOf(id))
		}
		pa, oka := withRef.Planner.Current(EntityID(id))
		pb, okb := noRef.Planner.Current(EntityID(id))
		if oka != okb || pa.Action != pb.Action {
			t.Errorf("plan for %s diverged: %s vs %s", id, pa.Action, pb.Action)
		}
	}
}

func TestReflectionIsFullyOptional(t *testing.T) {
	a := New("self", constantSensor(1), time.Millisecond)
	if a.Reflector != nil {
		t.Error("Reflector must be nil until WithReflection is called")
	}
	a.WithNetwork(nopCommunicator{}, nil, time.Millisecond)
	a.WithWorldModel()
	a.WithPlanner()
	if a.Reflector != nil {
		t.Error("no earlier capability may create a reflector")
	}

	// The whole tick path must run without one.
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", Timestamp: time.Now()})
	a.State.Observe(Observation{Timestamp: time.Now(), Value: 1})
	a.cooperate()
	a.plan()
	a.reflectTick(time.Now()) // no-op, not a nil dereference
	if n := a.reflect(time.Now()); n != 0 {
		t.Errorf("reflect resolved %d without a reflector", n)
	}

	if a.ReflectionSummary() != "" {
		t.Error("ReflectionSummary must be empty without a reflector")
	}
	if strings.Contains(a.NetworkPicture(), "REFLECTION") {
		t.Error("NetworkPicture leaked reflection output for an agent that never opted in")
	}
}

func TestReflectionAppearsInNetworkPictureWhenEnabled(t *testing.T) {
	a := reflectTestAgent("self")
	now := time.Now()
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
	a.updateWorld(now)
	a.plan()
	a.reflectTick(now)

	pic := a.NetworkPicture()
	for _, want := range []string{"REFLECTION", "prediction:", "cluster:", "society:"} {
		if !strings.Contains(pic, want) {
			t.Errorf("NetworkPicture missing %q:\n%s", want, pic)
		}
	}
}

// ── The ledger fills from real planning ─────────────────────────────

func TestCommitmentsReachTheLedgerFromRealPlanning(t *testing.T) {
	a := reflectTestAgent("self")
	base := time.Now()

	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		for _, peer := range []string{"b", "c"} {
			a.receiveHeartbeat(Heartbeat{ID: peer, Status: "CALM", Timestamp: at})
		}
		a.State.Observe(Observation{Timestamp: at, Value: 1})
		a.cooperate()
		a.updateWorld(at)
		a.plan()
		a.reflectTick(at)
	}

	pending := a.Reflector.Pending()
	if len(pending) == 0 {
		t.Fatal("real planning produced no ledger entries")
	}
	for _, p := range pending {
		if p.Action == ActNone {
			t.Error("an ActNone commitment reached the ledger")
		}
		if p.Concern.Recommendation == "" {
			t.Error("commitment recorded without the concern that motivated it")
		}
		if p.ExpiresAt.Sub(p.CommittedAt) != verdictWindow {
			t.Errorf("commitment window = %s, want %s", p.ExpiresAt.Sub(p.CommittedAt), verdictWindow)
		}
	}
}

func TestEligibleSetIsCapturedForTheControlGroup(t *testing.T) {
	// Without the eligible set, every efficacy measurement loses its
	// denominator. This checks the planner actually reports the rungs
	// that applied and lost.
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.SelfStatus = StatusAlert // GoalStaySound permits several rungs
	in.Advisories["b"] = Advisory{AdviseEscalate, "b is currently ALERT"}
	in.Alerted["b"] = true
	in.Trust["b"] = 0.95
	in.FirstHand["b"] = true

	plan := p.Plan(in)["b"]
	if plan.Action == ActNone {
		t.Fatal("test premise broken: expected a real commitment")
	}
	if len(plan.Eligible) == 0 {
		t.Fatal("no eligible-but-withheld actions captured — the efficacy control group is empty")
	}
	for _, e := range plan.Eligible {
		if e == plan.Action {
			t.Error("the chosen action must not also appear as withheld")
		}
		if e.Cost() <= plan.Action.Cost() {
			t.Errorf("withheld action %s is not more expensive than chosen %s — the ladder is not cost-ordered",
				e, plan.Action)
		}
	}
}

func TestCapturingEligibleDidNotChangeWhichActionIsChosen(t *testing.T) {
	// The refactor that collects the eligible set before choosing must
	// be behaviour-preserving: the cheapest eligible rung still wins.
	p := NewPlanner("self")
	base := time.Now()

	in := planInputsFor("self", base, "b")
	in.SelfStatus = StatusAlert
	in.Advisories["b"] = Advisory{AdviseEscalate, "b alert"}
	in.Alerted["b"] = true
	in.Trust["b"] = 0.95
	in.FirstHand["b"] = true

	plan := p.Plan(in)["b"]
	cheapest := plan.Action
	for _, e := range plan.Eligible {
		if e.Cost() < cheapest.Cost() {
			t.Errorf("chose %s while cheaper %s was eligible", plan.Action, e)
		}
	}
}

// ── Echo guards, end to end ─────────────────────────────────────────

func TestVerifyRepliesAreNotSubstantiation(t *testing.T) {
	// Live runs show advisories reading `verify` for essentially every
	// peer. Counting verify as corroboration would yield a ~100%
	// confirmation rate independent of reality.
	a := reflectTestAgent("self")
	now := time.Now()

	a.ingestCorroborations([]Corroboration{
		{About: "b", From: "x", Recommendation: AdviseVerify, Since: now.Add(-time.Hour)},
		{About: "b", From: "y", Recommendation: AdviseVerify, Since: now.Add(-time.Hour)},
		{About: "b", From: "z", Recommendation: AdviseVerify, Since: now.Add(-time.Hour)},
	})

	if subs := a.substantiations(now); len(subs["b"]) != 0 {
		t.Errorf("%d verify replies counted as substantiation — verify is the null hypothesis", len(subs["b"]))
	}
}

func TestUnstampedRepliesCannotBypassTheTimestampGate(t *testing.T) {
	a := reflectTestAgent("self")
	now := time.Now()

	a.ingestCorroborations([]Corroboration{
		{About: "b", From: "x", Recommendation: AdviseEscalate}, // no Since
		{About: "b", From: "y", Recommendation: AdviseEscalate}, // no Since
	})

	if subs := a.substantiations(now); len(subs["b"]) != 0 {
		t.Error("unstamped replies were accepted — the gate could be bypassed by omitting a field")
	}
}

func TestRelayedDigestsAreContextNotEvidence(t *testing.T) {
	// maxRelayHops = 3 gives an alarm three hops to launder itself into
	// apparent third-party news.
	a := reflectTestAgent("self")
	now := time.Now()

	a.PeerEvents["b"] = []EpisodeDigest{
		{OriginID: "b", Kind: EpisodeSpike, DangerScore: 0.95, Timestamp: now.Add(-time.Minute), Hops: 2},
		{OriginID: "b", Kind: EpisodeSpike, DangerScore: 0.95, Timestamp: now.Add(-time.Minute), Hops: 1},
	}

	if subs := a.substantiations(now); len(subs["b"]) != 0 {
		t.Errorf("%d relayed digests counted as evidence — only Hops==0 is first-hand", len(subs["b"]))
	}

	// Hops == 0 from the same origin does count.
	a.PeerEvents["b"] = append(a.PeerEvents["b"], EpisodeDigest{
		OriginID: "b", Kind: EpisodeSpike, DangerScore: 0.95,
		Timestamp: now.Add(-time.Minute), Hops: 0,
	})
	if subs := a.substantiations(now); len(subs["b"]) != 1 {
		t.Errorf("unrelayed digest count = %d, want 1", len(subs["b"]))
	}
}

func TestRecoveryDigestsDoNotSubstantiateAConcern(t *testing.T) {
	a := reflectTestAgent("self")
	now := time.Now()

	a.PeerEvents["b"] = []EpisodeDigest{
		{OriginID: "b", Kind: EpisodeRecovery, DangerScore: 0.95, Timestamp: now, Hops: 0},
	}
	if subs := a.substantiations(now); len(subs["b"]) != 0 {
		t.Error("a recovery digest is evidence the concern RESOLVED, not that it was real")
	}
}

func TestStructuralIndependenceUsesOwnGraphOnly(t *testing.T) {
	a := reflectTestAgent("self")
	now := time.Now()

	// This agent's own graph says x and y are in contact.
	a.World.Assert(Fact{
		Subject: "x", Object: "y", Relation: RelSameSegment,
		Confidence: 0.9, Source: SourceInferred,
	}, now)

	if !a.entitiesLinked("x", "y") {
		t.Error("linked entities not detected from this agent's own graph")
	}
	if !a.entitiesLinked("y", "x") {
		t.Error("link detection must be symmetric")
	}
	if a.entitiesLinked("x", "unrelated") {
		t.Error("unrelated entities reported as linked")
	}
}

// ── Cluster health / society reading ────────────────────────────────

func TestClusterHealthMeasuresTheNeighbourhood(t *testing.T) {
	a := reflectTestAgent("self")
	now := time.Now()

	for _, peer := range []string{"b", "c", "d", "e"} {
		a.receiveHeartbeat(Heartbeat{ID: peer, Status: "CALM", Timestamp: now})
	}
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.cooperate()

	h := a.clusterHealth()
	if h.Peers != 4 {
		t.Errorf("peers = %d, want 4", h.Peers)
	}
	if h.AlertedFraction != 0 {
		t.Errorf("alerted fraction = %.2f, want 0 for a calm network", h.AlertedFraction)
	}
	if h.StaleFraction != 0 {
		t.Errorf("stale fraction = %.2f, want 0", h.StaleFraction)
	}
	if h.Explain() == "" {
		t.Error("cluster health must always be explainable")
	}
}

func TestAutoimmunityDetectedOnRealTrustCollapse(t *testing.T) {
	// The milestone's actual deliverable, driven through the real trust
	// table: peers that persistently disagree get driven below
	// initialTrust while nothing is visibly alarming.
	a := reflectTestAgent("self")
	now := time.Now()

	for _, peer := range []string{"b", "c", "d", "e"} {
		a.receiveHeartbeat(Heartbeat{ID: peer, Status: "CALM", DangerScore: 0.0, Timestamp: now})
		// Drive trust down the way sustained disagreement would.
		for i := 0; i < 40; i++ {
			a.Trust.Reinforce(peer, 0.0, 0.9)
		}
	}
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.State.CooperativeDanger = 0.05

	h := a.clusterHealth()
	if h.TrustBelowInitialFraction <= autoimmunityFraction {
		t.Fatalf("test premise broken: only %.2f of peers below initialTrust", h.TrustBelowInitialFraction)
	}
	if !h.Autoimmune() {
		t.Errorf("real trust collapse with a calm network was not flagged: %s", h.Explain())
	}
	t.Logf("society reading: %s", h.Explain())
}

func TestTheNoisyAgentIsDiagnosedAsTheOutlierNotTheVictim(t *testing.T) {
	// The case an 8-node demo run produced on every single run, and
	// which the first version of this indicator got exactly backwards.
	//
	// This agent's own view is far above its neighbourhood's. Reinforce
	// penalises the GAP without knowing which side is right, so it
	// distrusts every peer it has within seconds — producing a reading
	// indistinguishable from autoimmunity unless divergence is checked.
	a := reflectTestAgent("self")
	now := time.Now()

	for _, peer := range []string{"b", "c", "d", "e"} {
		a.receiveHeartbeat(Heartbeat{ID: peer, Status: "CALM", DangerScore: 0.02, Timestamp: now})
		for i := 0; i < 40; i++ {
			a.Trust.Reinforce(peer, 0.02, 0.55) // sustained disagreement
		}
	}
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.State.CooperativeDanger = 0.28 // noisy self, still under watchThreshold

	h := a.clusterHealth()
	if h.TrustBelowInitialFraction <= autoimmunityFraction {
		t.Fatalf("test premise broken: only %.2f of peers below initialTrust", h.TrustBelowInitialFraction)
	}
	if h.AlertedFraction != 0 {
		t.Fatalf("test premise broken: neighbourhood is visibly alarming (%.2f alerted)", h.AlertedFraction)
	}
	if !h.SelfOutlier() {
		t.Fatalf("self divergence %.2f not recognised as outlier behaviour", h.SelfDivergence)
	}
	if h.Autoimmune() {
		t.Errorf("the noisy agent was diagnosed as the victim of its neighbourhood: %s", h.Explain())
	}
	t.Logf("society reading: %s", h.Explain())
}

func TestSelfDivergenceIsRobustToASingleScreamingPeer(t *testing.T) {
	// Why the median and not the mean: one peer at maximum danger drags
	// a mean far enough to make an entirely ordinary agent look like
	// the outlier, which would suppress exactly the findings this
	// indicator exists to report.
	a := reflectTestAgent("self")
	now := time.Now()

	for _, peer := range []string{"b", "c", "d", "e"} {
		a.receiveHeartbeat(Heartbeat{ID: peer, Status: "CALM", DangerScore: 0.05, Timestamp: now})
	}
	a.receiveHeartbeat(Heartbeat{ID: "loud", Status: "ALERT", DangerScore: 1.0, Timestamp: now})

	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.State.CooperativeDanger = 0.06 // in step with the calm majority

	h := a.clusterHealth()
	if !h.SelfDivergenceKnown {
		t.Fatal("peers broadcast danger scores, so divergence is measurable")
	}
	if h.SelfOutlier() {
		t.Errorf("an agent agreeing with the calm majority was called the outlier (divergence %.2f)", h.SelfDivergence)
	}

	// Sanity: the mean WOULD have called it divergent, which is the
	// whole reason the median is used.
	meanGap := (0.05*4 + 1.0) / 5
	if got := (meanGap - 0.06) / maxExpectedDangerGap; got < reputationCrossover {
		t.Fatalf("test premise broken: the mean would not have misfired either (%.2f)", got)
	}
}

func TestDivergenceIsUnknownWithNoPeersRatherThanZero(t *testing.T) {
	a := reflectTestAgent("self")
	a.State.Observe(Observation{Timestamp: time.Now(), Value: 1})

	h := a.clusterHealth()
	if h.SelfDivergenceKnown {
		t.Error("an agent with no peers has nothing to diverge from")
	}
	if h.SelfOutlier() {
		t.Error("no peers must never produce an outlier verdict")
	}
}

// ── The seed: what makes the two-arm comparison an actual comparison ──

func TestSeededSensorsObserveIdenticalSequences(t *testing.T) {
	// TestReflectionChangesNoBehaviour proves the claim in-process. The
	// demo script proves it across two real networks — but could only
	// claim "order of magnitude" agreement while each arm watched its
	// own random world. A seed is what upgrades that to a real A/B.
	x := NewSeededSyntheticSensor(10, 1, 0.3, 8, 42)
	y := NewSeededSyntheticSensor(10, 1, 0.3, 8, 42)
	z := NewSeededSyntheticSensor(10, 1, 0.3, 8, 43)

	var sawDifference bool
	for i := 0; i < 200; i++ {
		a, b, c := x.Read(), y.Read(), z.Read()
		if a != b {
			t.Fatalf("same seed diverged at reading %d: %v vs %v", i, a, b)
		}
		if a != c {
			sawDifference = true
		}
	}
	if !sawDifference {
		t.Error("different seeds produced identical streams — the seed is not reaching the RNG")
	}
}

// ── Bounded under load ──────────────────────────────────────────────

func TestReflectionStaysBoundedUnderSustainedLoad(t *testing.T) {
	a := reflectTestAgent("self")
	base := time.Now()

	for round := 0; round < 80; round++ {
		at := base.Add(time.Duration(round) * time.Second)
		for p := 0; p < 12; p++ {
			a.receiveHeartbeat(Heartbeat{
				// An echo: alarmed status, calm sensor. (Alert-grade
				// DangerScore on many peers is real evidence; see
				// TestSensorEvidenceCanJudgeInAFullyConnectedMesh.)
				ID: "peer-" + string(rune('a'+p)), Status: "ALERT",
				DangerScore: 0.1, Timestamp: at,
			})
		}
		a.State.Observe(Observation{Timestamp: at, Value: 40})
		a.cooperate()
		a.updateWorld(at)
		a.plan()
		a.reflectTick(at)
		a.reflect(at)
	}

	if n := len(a.Reflector.Pending()); n > ledgerLimit {
		t.Errorf("ledger holds %d, limit %d", n, ledgerLimit)
	}
	if n := len(a.Reflector.Resolved()); n > resolvedTallyLimit {
		t.Errorf("resolved tally holds %d, limit %d", n, resolvedTallyLimit)
	}

	// An echo may be exposed as baseless or left undecided, but never
	// mistaken for confirmation.
	acc := a.Reflector.Accuracy()
	if acc.BorneOut > 0 {
		t.Error("alarms no sensor backed were counted as borne out: the gates are reading echo")
	}
	t.Logf("under load: %d borne / %d falsified / %d unknown / %d dropped (abstention %.1f%%)",
		acc.BorneOut, acc.Falsified, acc.Unknown, acc.Dropped, acc.AbstentionRate*100)
}
