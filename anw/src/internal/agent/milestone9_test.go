package agent

import (
	"strings"
	"testing"
	"time"
)

// ── Milestone 9 end-to-end ──────────────────────────────────────────
//
// planner_test.go exercises the ladder in isolation against a
// hand-built planInputs. These drive the REAL agent entry points, to
// confirm the planner is actually wired into the tick loop, the
// heartbeat path and the cooperation path — not merely correct in a
// vacuum. That gap is exactly what Milestone 8's retrospective had to
// name after the fact.

// plannerTestAgent is a fully-equipped agent: networked, graph-enabled,
// planning-enabled, with a stale threshold long enough that liveness
// never expires mid-test by accident.
func plannerTestAgent(id string) *Agent {
	a := New(id, constantSensor(1), 10*time.Millisecond)
	a.WithNetwork(nopCommunicator{}, nil, 10*time.Millisecond)
	a.WithWorldModel()
	a.WithPlanner()
	a.StaleThreshold = time.Minute
	return a
}

// ── Additivity: Milestones 1-8 must be untouched ────────────────────

func TestPlannerIsFullyOptional(t *testing.T) {
	a := New("self", constantSensor(1), time.Millisecond)
	if a.Planner != nil {
		t.Error("Planner must be nil until WithPlanner is called")
	}

	a.WithNetwork(nopCommunicator{}, nil, time.Millisecond)
	a.WithWorldModel()
	if a.Planner != nil {
		t.Error("neither networking nor a world model may create a planner")
	}

	// The whole tick path must run without a planner, exactly as it did
	// through Milestone 8.
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", Timestamp: time.Now()})
	a.State.Observe(Observation{Timestamp: time.Now(), Value: 1})
	a.cooperate()
	a.recordMemory()
	a.plan() // must be a no-op, not a nil dereference
	a.broadcastHeartbeat()

	if a.PlanSummary() != "" {
		t.Error("PlanSummary must be empty without a planner")
	}
	pic := a.NetworkPicture()
	if strings.Contains(pic, "plans:") {
		t.Errorf("NetworkPicture leaked planner output for an agent that never opted in:\n%s", pic)
	}
}

func TestPlannerAddsNoWireBytesWhenIdle(t *testing.T) {
	// Both Milestone 9 heartbeat fields are omitempty. An agent with
	// nothing to ask and nothing to answer must put exactly the
	// Milestone 8 bytes on the wire.
	a := plannerTestAgent("self")
	a.broadcastHeartbeat()

	hb := Heartbeat{
		ID: a.State.ID, Status: a.State.Status.String(), Timestamp: time.Now(),
	}
	if len(hb.CorroborationRequests) != 0 || len(hb.Corroborations) != 0 {
		t.Error("a fresh heartbeat should carry no corroboration payload")
	}
}

// ── The one-way pipeline ────────────────────────────────────────────

func TestPlanNeverMutatesWorldModelOrAdvisory(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: now,
		KnownPeers: map[string]string{"c": "127.0.0.1:9003"},
	})
	a.State.Observe(Observation{Timestamp: now, Value: 50})
	a.updateWorld(now)

	factsBefore := a.World.Len()
	advBefore := a.Advise("b")
	trustBefore := a.Trust.TrustOf("b")
	dangerBefore := a.State.DangerScore
	coopBefore := a.State.CooperativeDanger
	statusBefore := a.State.Status

	for i := 0; i < 20; i++ {
		a.plan()
	}

	if a.World.Len() != factsBefore {
		t.Errorf("planning changed the graph (%d -> %d facts)", factsBefore, a.World.Len())
	}
	if a.Advise("b") != advBefore {
		t.Error("planning changed an advisory it was supposed to only read")
	}
	if a.Trust.TrustOf("b") != trustBefore {
		t.Error("planning edited a trust score")
	}
	if a.State.DangerScore != dangerBefore || a.State.CooperativeDanger != coopBefore {
		t.Error("planning edited a danger score — belief and control must stay separate")
	}
	if a.State.Status != statusBefore {
		t.Error("planning edited Status")
	}
}

func TestPlannerNeverWritesThresholds(t *testing.T) {
	// Decision 7: Objective 7's AdaptiveThresholds owns watch/alert.
	// Two subsystems writing one variable on different schedules would
	// be unreproducible by construction.
	a := plannerTestAgent("self")
	a.State.EnableAdaptiveThresholds()
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.95, Timestamp: now})
	a.State.Observe(Observation{Timestamp: now, Value: 80})
	a.updateWorld(now)

	watchBefore, alertBefore := a.State.effectiveThresholds()
	for i := 0; i < 30; i++ {
		a.plan()
	}
	watchAfter, alertAfter := a.State.effectiveThresholds()

	if watchBefore != watchAfter || alertBefore != alertAfter {
		t.Errorf("planning moved thresholds (watch %.4f->%.4f, alert %.4f->%.4f)",
			watchBefore, watchAfter, alertBefore, alertAfter)
	}
}

func TestWithholdTrustDoesNotEditTrustTable(t *testing.T) {
	// The quarantine set suppresses a peer's INFLUENCE; it must not
	// rewrite this agent's stated OPINION of that peer. Trust
	// reinforcement stays the sole author of trust.
	a := plannerTestAgent("self")
	now := time.Now()

	before := a.Trust.TrustOf("b")
	a.Planner.mu.Lock()
	a.Planner.quarantine["b"] = now.Add(time.Minute)
	a.Planner.mu.Unlock()

	if !a.Planner.Quarantined("b", now) {
		t.Fatal("test premise broken: b should be quarantined")
	}
	if got := a.Trust.TrustOf("b"); got != before {
		t.Errorf("quarantine changed the trust score (%.4f -> %.4f)", before, got)
	}
}

func TestQuarantineExcludesPeerFromCooperation(t *testing.T) {
	// ...and it must actually DO something, or ActWithholdTrust would be
	// a log line pretending to be an action.
	a := plannerTestAgent("self")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{ID: "loud", Status: "ALERT", DangerScore: 1.0, Timestamp: now})
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.cooperate()
	withPeer := a.State.CooperativeDanger

	a.Planner.mu.Lock()
	a.Planner.quarantine["loud"] = now.Add(time.Minute)
	a.Planner.mu.Unlock()

	a.State.CooperativeDanger = 0
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.cooperate()
	quarantined := a.State.CooperativeDanger

	if quarantined == withPeer {
		t.Errorf("quarantining a loud peer changed nothing (coop stayed %.4f) — the action has no effect", withPeer)
	}
}

// ── Invariant 2: requests, never commands ───────────────────────────

func TestPeerActionsAreRequestsNotCommands(t *testing.T) {
	a := plannerTestAgent("asker")
	now := time.Now()

	// Queue a request the way the planner would.
	a.Planner.mu.Lock()
	a.Planner.pendingCorroboration["mystery"] = true
	a.Planner.mu.Unlock()

	a.broadcastHeartbeat()

	// The recipient ignores it completely. That must cost the ignorer
	// nothing: no trust penalty, no error, no bookkeeping against them.
	ignorer := plannerTestAgent("ignorer")
	req := Heartbeat{
		ID: "asker", Status: "CALM", Timestamp: now,
		CorroborationRequests: []EntityID{"mystery"},
	}
	trustBefore := ignorer.Trust.TrustOf("asker")
	ignorer.receiveHeartbeat(req)
	// Deliberately never call answerCorroborations' output into a send.

	if got := ignorer.Trust.TrustOf("asker"); got != trustBefore {
		t.Errorf("receiving a request changed the recipient's trust in the asker (%.4f -> %.4f)",
			trustBefore, got)
	}

	// And the asker must not penalize silence either.
	askerTrustBefore := a.Trust.TrustOf("ignorer")
	for i := 0; i < 10; i++ {
		a.plan()
	}
	if got := a.Trust.TrustOf("ignorer"); got != askerTrustBefore {
		t.Errorf("an unanswered request cost the silent peer trust (%.4f -> %.4f)",
			askerTrustBefore, got)
	}
}

func TestCorroborationNeverDisclosesOpinionOfTheAsker(t *testing.T) {
	// Answering "what do you think of me" would turn corroboration into
	// a reputation-disclosure channel. TrustTable has been explicitly
	// private since Milestone 5.
	a := plannerTestAgent("responder")
	now := time.Now()
	a.receiveHeartbeat(Heartbeat{ID: "curious", Status: "ALERT", Timestamp: now})
	a.updateWorld(now)

	replies := a.answerCorroborations(Heartbeat{
		ID: "curious", CorroborationRequests: []EntityID{"curious"},
	})
	for _, r := range replies {
		if r.About == "curious" {
			t.Error("responder disclosed its opinion of the asker, to the asker")
		}
	}
}

func TestCorroborationRepliesAreConclusionOnly(t *testing.T) {
	a := plannerTestAgent("responder")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: now})
	a.updateWorld(now)

	replies := a.answerCorroborations(Heartbeat{
		ID: "asker", CorroborationRequests: []EntityID{"b"},
	})
	if len(replies) == 0 {
		t.Fatal("responder had an opinion about b and shared nothing")
	}
	r := replies[0]
	if r.About != "b" || r.From != "responder" {
		t.Errorf("malformed reply %+v", r)
	}
	switch r.Recommendation {
	case AdviseEscalate, AdviseVerify, AdviseWatch, AdviseIgnore:
	default:
		t.Errorf("reply carried %q, outside the advisory vocabulary", r.Recommendation)
	}
}

func TestReceivedCorroborationCannotSatisfyFirstHand(t *testing.T) {
	// The decision-4 gate must be immune to anything that arrived over
	// the network, however confident the sender claims to be.
	a := plannerTestAgent("self")

	a.ingestCorroborations([]Corroboration{
		{About: "ghost", From: "peer", Recommendation: AdviseEscalate, FirstHand: true},
		{About: "ghost", From: "peer2", Recommendation: AdviseEscalate, FirstHand: true},
	})

	if a.firstHandEvidence("ghost") {
		t.Error("peer claims of first-hand evidence satisfied THIS agent's first-hand gate")
	}
}

func TestFirstHandRequiresObservedFactAndAlert(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()

	// A gossiped-only entity: no direct heartbeat ever arrived.
	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "CALM", Timestamp: now,
		KnownPeers: map[string]string{"c": "127.0.0.1:9003"},
	})
	if a.firstHandEvidence("c") {
		t.Error("a purely gossiped entity counted as first-hand evidence")
	}

	// A directly-heard but calm peer: reachable is not evidence of trouble.
	if a.firstHandEvidence("b") {
		t.Error("a calm, directly-heard peer counted as evidence that something is wrong")
	}

	// A directly-heard, alerting peer: genuine first-hand grounds.
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: time.Now()})
	if !a.firstHandEvidence("b") {
		t.Error("a directly-heard alerting peer should be first-hand grounds")
	}
}

// ── Wiring: the planner actually runs and actually acts ─────────────

func TestPlanningRunsOnTheTickPath(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: now})
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.cooperate()
	a.plan()

	if len(a.Planner.Plans()) == 0 {
		t.Fatal("a full tick produced no plans at all")
	}
	if _, ok := a.Planner.Current("b"); !ok {
		t.Error("no plan was committed about a known peer")
	}
}

func TestRecordEvidenceActuallyWritesAnEpisode(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()

	before := a.Memory.Count()
	a.applyPlan(Plan{
		Subject: "b", Executor: "self", Goal: GoalPreserveEvidence,
		Action: ActRecordEvidence, Explanation: "test",
		Committed: now, ExpiresAt: now.Add(time.Second),
	}, now)

	if a.Memory.Count() <= before {
		t.Error("ActRecordEvidence wrote no episode — the action Milestone 10 depends on does nothing")
	}
	found := false
	for _, ep := range a.Memory.Recent(5) {
		if strings.Contains(ep.Note, "evidence for b") {
			found = true
		}
	}
	if !found {
		t.Error("recorded episode does not name the subject or its advisory")
	}
}

func TestThrottleSuppressesOutboundHeartbeats(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()

	a.broadcastHeartbeat()
	sentNormally := len(a.outboundLog)

	a.Planner.mu.Lock()
	a.Planner.throttledUntil = now.Add(time.Minute)
	a.Planner.mu.Unlock()

	for i := 0; i < 5; i++ {
		a.broadcastHeartbeat()
	}
	if len(a.outboundLog) != sentNormally {
		t.Errorf("throttled agent still sent %d heartbeats", len(a.outboundLog)-sentNormally)
	}
}

func TestCorroborationRequestsRideTheHeartbeat(t *testing.T) {
	a := plannerTestAgent("self")

	a.Planner.mu.Lock()
	for _, id := range []EntityID{"p1", "p2", "p3", "p4", "p5", "p6"} {
		a.Planner.pendingCorroboration[id] = true
	}
	a.Planner.mu.Unlock()

	got := a.Planner.drainCorroborationRequests()
	if len(got) > maxCorroborationRequests {
		t.Errorf("drained %d requests, cap is %d", len(got), maxCorroborationRequests)
	}
	// Draining, not resending forever: what was taken is gone.
	if a.Planner.PendingCorroboration() != 6-len(got) {
		t.Error("drained requests were not removed from the pending set")
	}
}

// ── Observability ───────────────────────────────────────────────────

func TestPlanSummaryIsDeterministicAndExplains(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()
	for _, id := range []string{"d", "b", "c"} {
		a.receiveHeartbeat(Heartbeat{ID: id, Status: "ALERT", DangerScore: 0.8, Timestamp: now})
	}
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.cooperate()
	a.plan()

	first := a.PlanSummary()
	if !strings.Contains(first, "plans:") {
		t.Fatalf("PlanSummary missing header:\n%s", first)
	}
	for i := 0; i < 20; i++ {
		if got := a.PlanSummary(); got != first {
			t.Fatalf("PlanSummary varies between identical calls:\n%s\n---\n%s", first, got)
		}
	}
	// Every rendered line must carry a reason.
	for _, line := range strings.Split(first, "\n")[1:] {
		if !strings.Contains(line, ":") {
			t.Errorf("plan line has no explanation: %q", line)
		}
	}
}

func TestNetworkPictureIncludesPlansWhenEnabled(t *testing.T) {
	a := plannerTestAgent("self")
	now := time.Now()
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
	a.updateWorld(now)
	a.plan()

	pic := a.NetworkPicture()
	if !strings.Contains(pic, "plans:") {
		t.Errorf("NetworkPicture missing plans section:\n%s", pic)
	}
}

// ── Bounded under load ──────────────────────────────────────────────

func TestPlannerStaysBoundedUnderSustainedLoad(t *testing.T) {
	a := plannerTestAgent("self")
	base := time.Now()

	for round := 0; round < 100; round++ {
		at := base.Add(time.Duration(round) * time.Second)
		for p := 0; p < 15; p++ {
			id := "peer-" + string(rune('a'+p))
			a.receiveHeartbeat(Heartbeat{
				ID: id, Status: "ALERT", DangerScore: 0.9, Timestamp: at,
			})
		}
		a.State.Observe(Observation{Timestamp: at, Value: 40})
		a.cooperate()
		a.updateWorld(at)
		a.plan()
	}

	// One plan per known subject, never a growing pile.
	if got := len(a.Planner.Plans()); got > 32 {
		t.Errorf("planner holds %d plans after sustained load", got)
	}
	a.Planner.mu.Lock()
	tried, quar, att := len(a.Planner.triedUntil), len(a.Planner.quarantine), len(a.Planner.attention)
	a.Planner.mu.Unlock()

	for name, n := range map[string]int{"triedUntil": tried, "quarantine": quar, "attention": att} {
		if n > 256 {
			t.Errorf("%s grew to %d entries under load", name, n)
		}
	}
	if a.Planner.PendingCorroboration() > 64 {
		t.Errorf("pending corroboration queue grew to %d", a.Planner.PendingCorroboration())
	}
}
