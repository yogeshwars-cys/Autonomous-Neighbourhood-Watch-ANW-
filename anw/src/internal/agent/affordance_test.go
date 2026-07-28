package agent

import (
	"testing"
	"time"
)

// ── Milestone 8, Phase 0 ────────────────────────────────────────────

func TestAffordanceFlagsHasAndString(t *testing.T) {
	var f AffordanceFlags
	if f.String() != "none" {
		t.Errorf("zero flags String() = %q, want %q", f.String(), "none")
	}
	if f.Has(Reachable) {
		t.Error("zero flags should not report Reachable")
	}

	f = Reachable | Trusted
	if !f.Has(Reachable) || !f.Has(Trusted) {
		t.Error("expected Reachable and Trusted to be set")
	}
	if f.Has(Alerted) {
		t.Error("Alerted was never set")
	}

	// Has on a multi-bit mask means AND, HasAny means OR — the one
	// place these two could silently be confused.
	if !f.Has(Reachable | Trusted) {
		t.Error("Has(Reachable|Trusted) should be true when both are set")
	}
	if f.Has(Reachable | Alerted) {
		t.Error("Has() on a multi-bit mask must require ALL bits, not any")
	}
	if !f.HasAny(Reachable | Alerted) {
		t.Error("HasAny() should be true when at least one bit is set")
	}

	if got := f.String(); got != "reachable|trusted" {
		t.Errorf("String() = %q, want %q", got, "reachable|trusted")
	}
}

func TestAffordanceNilNeighborIsUnknown(t *testing.T) {
	// Open-world: no entry means UNKNOWN, and unknown is the zero value.
	// It must NOT come back looking like a confident "unreachable and
	// untrusted" verdict about a peer nothing is known about.
	if got := NeighborAffordances(nil, time.Now(), time.Second, 1.0); got != 0 {
		t.Errorf("nil neighbor affordances = %v, want none", got)
	}
}

func TestAffordanceNeighborComputation(t *testing.T) {
	now := time.Now()
	stale := 5 * time.Second

	cases := []struct {
		name  string
		nb    Neighbor
		trust float64
		want  AffordanceFlags
	}{
		{
			name:  "fresh calm untrusted peer",
			nb:    Neighbor{ID: "b", Status: "CALM", LastSeen: now.Add(-time.Second)},
			trust: initialTrust,
			want:  Reachable,
		},
		{
			name:  "fresh alerting trusted peer with an event",
			nb:    Neighbor{ID: "b", Status: "ALERT", LastSeen: now, ActiveEventType: "sustained_spike"},
			trust: 0.9,
			want:  Reachable | Alerted | Trusted | ActiveEvent,
		},
		{
			name:  "stale peer loses reachability but keeps trust",
			nb:    Neighbor{ID: "b", Status: "ALERT", LastSeen: now.Add(-10 * time.Second)},
			trust: 0.9,
			want:  Alerted | Trusted,
		},
		{
			name:  "never-seen peer is not reachable",
			nb:    Neighbor{ID: "b", Status: "CALM"},
			trust: initialTrust,
			want:  0,
		},
		{
			name:  "a peer reporting the normal event type is not flagged ActiveEvent",
			nb:    Neighbor{ID: "b", Status: "CALM", LastSeen: now, ActiveEventType: EventNormal.String()},
			trust: initialTrust,
			want:  Reachable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NeighborAffordances(&tc.nb, now, stale, tc.trust)
			if got != tc.want {
				t.Errorf("affordances = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAffordanceTrustedGateSitsAboveInitialTrust(t *testing.T) {
	// The Trusted bit must mean "has actually earned something," not
	// "has not yet lost anything" — so a brand-new peer at initialTrust
	// is deliberately NOT trusted.
	if initialTrust >= CooperationThreshold {
		t.Fatalf("initialTrust (%.2f) must sit below CooperationThreshold (%.2f)",
			initialTrust, CooperationThreshold)
	}

	now := time.Now()
	nb := &Neighbor{ID: "b", Status: "CALM", LastSeen: now}

	if NeighborAffordances(nb, now, time.Second, initialTrust).Has(Trusted) {
		t.Error("a peer at initialTrust must not be Trusted")
	}
	if !NeighborAffordances(nb, now, time.Second, CooperationThreshold).Has(Trusted) {
		t.Error("a peer exactly at CooperationThreshold must be Trusted")
	}
}

// A received heartbeat must leave the affordance bits populated, since
// NeighborList.Update replaces the whole Neighbor struct and would
// otherwise strand them on the discarded value.
func TestAffordanceRefreshedOnHeartbeat(t *testing.T) {
	a := New("self", constantSensor(1), 10*time.Millisecond)
	a.WithNetwork(nopCommunicator{}, nil, 10*time.Millisecond)

	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: time.Now(),
		ActiveEvent: &EventSummary{Type: "sustained_spike", Confidence: 0.7},
	})

	nb, ok := a.Neighbors.Get("b")
	if !ok {
		t.Fatal("neighbor b was never recorded")
	}
	if !nb.Affordances.Has(Reachable | Alerted | ActiveEvent) {
		t.Errorf("affordances after heartbeat = %v, want reachable|alerted|active_event at minimum",
			nb.Affordances)
	}
	if nb.Affordances.Has(Trusted) {
		t.Error("a peer at default trust should not be Trusted after one heartbeat")
	}
}

func TestAffordanceClearedWhenPeerGoesStale(t *testing.T) {
	a := New("self", constantSensor(1), 10*time.Millisecond)
	a.WithNetwork(nopCommunicator{}, nil, 10*time.Millisecond)
	a.StaleThreshold = 20 * time.Millisecond

	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: time.Now()})
	if nb, _ := a.Neighbors.Get("b"); !nb.Affordances.Has(Reachable) {
		t.Fatal("peer should be Reachable immediately after its heartbeat")
	}

	time.Sleep(40 * time.Millisecond)
	a.checkNeighborLiveness()

	nb, _ := a.Neighbors.Get("b")
	if nb.Affordances.Has(Reachable) {
		t.Errorf("a stale peer must lose Reachable, got %v", nb.Affordances)
	}
}
