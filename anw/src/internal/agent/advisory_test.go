package agent

import (
	"strings"
	"testing"
	"time"
)

// ── Milestone 8, Phase 2: the Advisory ladder ───────────────────────

func TestAdvisoryLadderOrdersCuesByCost(t *testing.T) {
	now := time.Now()

	cases := []struct {
		name  string
		setup func(a *Agent)
		want  string
	}{
		{
			name: "cue 1: an alerting peer escalates, whatever else is true",
			setup: func(a *Agent) {
				a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: now})
			},
			want: AdviseEscalate,
		},
		{
			name: "cue 2: a calm but untrusted peer is worth verifying",
			setup: func(a *Agent) {
				a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
			},
			want: AdviseVerify,
		},
		{
			name: "cue 3: a trusted, calm, correlated peer is watched",
			setup: func(a *Agent) {
				a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
				trustPeer(a, "b", 0.9)
				a.World.Assert(Fact{
					Subject: "self", Object: "b", Relation: RelSameSegment,
					Confidence: 0.8, Source: SourceInferred,
				}, now)
			},
			want: AdviseWatch,
		},
		{
			name: "cue 4: a trusted, calm, uncorrelated but reachable peer is ignored",
			setup: func(a *Agent) {
				a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
				trustPeer(a, "b", 0.9)
			},
			want: AdviseIgnore,
		},
		{
			name:  "terminal: no evidence at all",
			setup: func(a *Agent) {},
			want:  AdviseUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := worldTestAgent("self")
			tc.setup(a)

			got := a.Advise("b")
			if got.Recommendation != tc.want {
				t.Errorf("Advise(b) = %q, want %q (explanation: %s)",
					got.Recommendation, tc.want, got.Explanation)
			}
			if got.Explanation == "" {
				t.Error("every advisory must carry an explanation — the README's explainability principle")
			}
			if !strings.Contains(got.Explanation, "b") {
				t.Errorf("explanation %q does not name the entity it is about", got.Explanation)
			}
		})
	}
}

// trustPeer pushes a peer's trust above CooperationThreshold and
// refreshes the affordance bits that depend on it, mirroring what a
// cooperation cycle does.
func trustPeer(a *Agent, id string, score float64) {
	a.Trust.mu.Lock()
	a.Trust.scores[id] = score
	a.Trust.mu.Unlock()
	a.refreshAffordances(id, time.Now())
}

func TestAdvisoryReachesPeersNoHeartbeatEverCameFrom(t *testing.T) {
	// The payoff of the whole milestone. Affordances structurally cannot
	// say anything about a peer this agent has never heard from; the
	// graph can.
	a := worldTestAgent("self")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "CALM", Timestamp: now,
		KnownPeers: map[string]string{"c": "127.0.0.1:9003"},
	})
	a.updateWorld(now)

	if _, ok := a.Neighbors.Get("c"); ok {
		t.Fatal("test premise broken: c should never have been a direct neighbor")
	}
	if got := a.Advise("c"); got.Recommendation != AdviseIgnore {
		t.Errorf("Advise(c) = %q (%s), want %q — a transitively-reached peer should resolve on the graph cue",
			got.Recommendation, got.Explanation, AdviseIgnore)
	}
}

func TestAdvisorySurvivesMissingStructure(t *testing.T) {
	// Every tier is optional, so every combination of missing tiers must
	// degrade to "unknown" rather than panicking.
	t.Run("no networking and no graph", func(t *testing.T) {
		a := New("self", constantSensor(1), time.Millisecond)
		if got := a.Advise("b"); got.Recommendation != AdviseUnknown {
			t.Errorf("Advise = %q, want unknown", got.Recommendation)
		}
	})

	t.Run("graph but no networking", func(t *testing.T) {
		a := New("self", constantSensor(1), time.Millisecond).WithWorldModel()
		if got := a.Advise("b"); got.Recommendation != AdviseUnknown {
			t.Errorf("Advise = %q, want unknown", got.Recommendation)
		}
	})

	t.Run("networking but no graph", func(t *testing.T) {
		a := New("self", constantSensor(1), time.Millisecond)
		a.WithNetwork(nopCommunicator{}, nil, time.Millisecond)
		a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: time.Now()})
		// Cue 2 still resolves from the affordance tier alone — a cheaper
		// tier must never block on a more expensive one being present.
		if got := a.Advise("b"); got.Recommendation != AdviseVerify {
			t.Errorf("Advise = %q, want verify from the affordance tier alone", got.Recommendation)
		}
	})
}

func TestAdvisoryNeverMutatesAgentState(t *testing.T) {
	// Advisory recommends and explains; it does not decide or act. That
	// remains Objective 11.
	a := worldTestAgent("self")
	now := time.Now()
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.95, Timestamp: now})
	a.updateWorld(now)

	beforeDanger := a.State.DangerScore
	beforeCoop := a.State.CooperativeDanger
	beforeStatus := a.State.Status
	beforeFacts := a.World.Len()
	beforeTrust := a.Trust.TrustOf("b")

	for i := 0; i < 5; i++ {
		a.Advise("b")
		a.AdviseAll()
		a.AdvisorySummary()
	}

	if a.State.DangerScore != beforeDanger || a.State.CooperativeDanger != beforeCoop {
		t.Error("Advise must not touch danger scores")
	}
	if a.State.Status != beforeStatus {
		t.Error("Advise must not touch Status")
	}
	if a.World.Len() != beforeFacts {
		t.Error("Advise must not modify the graph it reads")
	}
	if a.Trust.TrustOf("b") != beforeTrust {
		t.Error("Advise must not modify trust")
	}
}

func TestAdvisoryAllCoversNeighborsAndGraphOnlyEntities(t *testing.T) {
	a := worldTestAgent("self")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "CALM", Timestamp: now,
		KnownPeers: map[string]string{"c": "127.0.0.1:9003"},
	})
	a.updateWorld(now)

	all := a.AdviseAll()
	if _, ok := all["b"]; !ok {
		t.Error("AdviseAll missing direct neighbor b")
	}
	if _, ok := all["c"]; !ok {
		t.Error("AdviseAll missing graph-only entity c — the entities only the graph knows about are the point")
	}
	if _, ok := all["self"]; ok {
		t.Error("an agent should not be advising itself about itself")
	}

	summary := a.AdvisorySummary()
	for _, want := range []string{"advisories:", "b ->", "c ->"} {
		if !strings.Contains(summary, want) {
			t.Errorf("AdvisorySummary missing %q:\n%s", want, summary)
		}
	}
}

func TestAdvisorySummaryIsDeterministic(t *testing.T) {
	a := worldTestAgent("self")
	now := time.Now()
	for _, id := range []string{"d", "b", "e", "c"} {
		a.receiveHeartbeat(Heartbeat{ID: id, Status: "CALM", Timestamp: now})
	}
	a.updateWorld(now)

	first := a.AdvisorySummary()
	for i := 0; i < 20; i++ {
		if got := a.AdvisorySummary(); got != first {
			t.Fatalf("AdvisorySummary varies between identical calls:\n%s\n---\n%s", first, got)
		}
	}
}
