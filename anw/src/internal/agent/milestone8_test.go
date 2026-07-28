package agent

import (
	"strings"
	"testing"
	"time"
)

// ── Milestone 8 end-to-end ──────────────────────────────────────────
//
// The unit tests elsewhere exercise each piece in isolation. These
// drive the real agent entry points — receiveHeartbeat, updateWorld,
// checkNeighborLiveness — to confirm the pieces are actually WIRED, not
// merely correct in a vacuum. That gap is exactly what
// milestone-5-design.md had to name for NetworkPicture after the fact.

func TestWorldModelBuildsFromRealHeartbeats(t *testing.T) {
	a := worldTestAgent("self")
	now := time.Now()

	// b tells us about c; c tells us about d. Nothing here adds a byte
	// to the wire format — KnownPeers is Milestone 3's address book.
	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "CALM", Timestamp: now,
		KnownPeers: map[string]string{"c": "127.0.0.1:9003"},
	})
	a.receiveHeartbeat(Heartbeat{
		ID: "c", Status: "CALM", Timestamp: now,
		KnownPeers: map[string]string{"d": "127.0.0.1:9004"},
	})

	if _, ok := a.World.Get("self", "b", RelReachableVia); !ok {
		t.Fatal("a received heartbeat did not assert direct reachability")
	}
	if _, ok := a.World.Get("b", "c", RelReachableVia); !ok {
		t.Fatal("KnownPeers gossip was not recorded with attribution")
	}

	// One cycle reaches c (one hop). A second reaches d (two hops).
	a.updateWorld(now)
	if _, ok := a.World.Get("self", "c", RelReachableVia); !ok {
		t.Error("c should be reachable after one inference cycle")
	}
	a.updateWorld(now)
	if _, ok := a.World.Get("self", "d", RelReachableVia); !ok {
		t.Error("d should be reachable after a second inference cycle")
	}

	// And never further: maxInferenceHops is a hard ceiling.
	for i := 0; i < 20; i++ {
		a.updateWorld(now)
	}
	for _, f := range a.World.Query("self", RelReachableVia) {
		if f.Hops > maxInferenceHops {
			t.Errorf("fact %s exceeded maxInferenceHops after repeated cycles", f)
		}
	}
}

func TestWorldModelSyncsTrustEveryCycle(t *testing.T) {
	a := worldTestAgent("self")
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
	a.Trust.Reinforce("b", 0.1, 0.1) // agreement — trust rises
	a.updateWorld(now)

	f, ok := a.World.Get("self", "b", RelTrusts)
	if !ok {
		t.Fatal("trust was never mirrored into the graph")
	}
	if !floatsClose(f.Confidence, a.Trust.TrustOf("b"), 1e-9) {
		t.Errorf("graph trust %.4f disagrees with TrustTable %.4f", f.Confidence, a.Trust.TrustOf("b"))
	}

	// Now drive it down and confirm the graph follows DOWN as well as up.
	for i := 0; i < 10; i++ {
		a.Trust.Reinforce("b", 0.0, 0.9) // large gap — trust falls
	}
	a.updateWorld(now)

	f, ok = a.World.Get("self", "b", RelTrusts)
	if !ok {
		// A peer driven all the way to minTrust sits at
		// factForgetThreshold, so being dropped is the documented
		// outcome, not a failure — but it must not be reported as
		// still-trusted.
		return
	}
	if !floatsClose(f.Confidence, a.Trust.TrustOf("b"), 1e-9) {
		t.Errorf("graph trust %.4f did not follow the TrustTable down to %.4f", f.Confidence, a.Trust.TrustOf("b"))
	}
}

func TestWorldModelWithdrawsReachabilityWhenAPeerDies(t *testing.T) {
	a := worldTestAgent("self")
	a.StaleThreshold = 20 * time.Millisecond

	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: time.Now()})
	if _, ok := a.World.Get("self", "b", RelReachableVia); !ok {
		t.Fatal("direct reachability was never asserted")
	}

	time.Sleep(40 * time.Millisecond)
	a.checkNeighborLiveness()

	if _, ok := a.World.Get("self", "b", RelReachableVia); ok {
		t.Error("a peer declared unreachable must have its DIRECT reachability claim withdrawn, not left to decay for minutes")
	}

	// Withdrawal is not negation: the peer coming back re-asserts
	// cleanly, and nothing recorded a negative belief in the meantime.
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: time.Now()})
	if _, ok := a.World.Get("self", "b", RelReachableVia); !ok {
		t.Error("a recovered peer must be re-assertable — Forget means unknown, not false")
	}
}

func TestWorldModelKeepsGossipedFactsAboutADeadPeer(t *testing.T) {
	// A peer THIS agent cannot reach may still be perfectly reachable
	// from somewhere else. Deleting third-party claims on our own
	// silence would be overstating what that silence proves.
	a := worldTestAgent("self")
	a.StaleThreshold = 20 * time.Millisecond
	now := time.Now()

	a.receiveHeartbeat(Heartbeat{
		ID: "b", Status: "CALM", Timestamp: now,
		KnownPeers: map[string]string{"c": "127.0.0.1:9003"},
	})

	time.Sleep(40 * time.Millisecond)
	a.checkNeighborLiveness()

	if _, ok := a.World.Get("b", "c", RelReachableVia); !ok {
		t.Error("b going silent must not erase what b already told us about c")
	}
}

func TestWorldModelCorrelationFeedsSameSegment(t *testing.T) {
	// The stigmergic path, end to end: two peers' Status broadcasts are
	// read for their TIMING, which neither sender intended, and that
	// alone produces a SameSegment fact.
	a := worldTestAgent("self")
	base := time.Now()

	for i := 0; i < 10; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", DangerScore: 0.9, Timestamp: at})
		a.receiveHeartbeat(Heartbeat{ID: "c", Status: "ALERT", DangerScore: 0.9, Timestamp: at})
	}
	a.World.Infer(base)

	if _, ok := a.World.Get("b", "c", RelSameSegment); !ok {
		t.Error("two peers consistently alerting together should produce a SameSegment fact")
	}
	if _, ok := a.World.Get("c", "b", RelSameSegment); !ok {
		t.Error("SameSegment must be asserted in both directions")
	}
}

func TestWorldModelCalmPeersAreNeverCorrelated(t *testing.T) {
	// The tracker records peers LIGHTING UP, not merely peers existing.
	// A quiet network must produce no correlation at all.
	a := worldTestAgent("self")
	base := time.Now()

	for i := 0; i < 20; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: at})
		a.receiveHeartbeat(Heartbeat{ID: "c", Status: "CALM", Timestamp: at})
	}
	a.World.Infer(base)

	for _, f := range a.World.Facts() {
		if f.Relation == RelSameSegment {
			t.Errorf("calm peers produced a correlation fact: %s", f)
		}
	}
}

func TestWorldModelStaysBoundedUnderSustainedLoad(t *testing.T) {
	// The "light weight" requirement, exercised against a network far
	// larger and noisier than anything the other tests build.
	a := worldTestAgent("self")
	base := time.Now()

	for round := 0; round < 200; round++ {
		at := base.Add(time.Duration(round) * time.Second)
		for p := 0; p < 20; p++ {
			id := "peer-" + string(rune('a'+p))
			known := map[string]string{}
			for k := 0; k < 5; k++ {
				known["peer-"+string(rune('a'+(p+k+1)%20))] = "127.0.0.1:9000"
			}
			a.receiveHeartbeat(Heartbeat{
				ID: id, Status: "ALERT", DangerScore: 0.8, Timestamp: at, KnownPeers: known,
			})
		}
		a.updateWorld(at)
	}

	if n := a.World.Len(); n > worldEntityCapacity*factCapacityPerEntity {
		t.Errorf("graph grew to %d facts, above the hard bound of %d",
			n, worldEntityCapacity*factCapacityPerEntity)
	}
	for _, f := range a.World.Facts() {
		if f.Hops > maxInferenceHops {
			t.Errorf("fact %s exceeded maxInferenceHops under load", f)
		}
		if f.Confidence > 1.0 || f.Confidence < factForgetThreshold {
			t.Errorf("fact %s has an out-of-range confidence", f)
		}
	}
}

// ── Additivity: Milestones 1-7 must be unchanged ────────────────────

func TestWorldModelIsFullyOptional(t *testing.T) {
	// A bare agent must behave exactly as it did before Milestone 8 —
	// same additive discipline as WithNetwork / WithEvents /
	// WithMemorySuppress.
	a := New("self", constantSensor(1), time.Millisecond)
	if a.World != nil {
		t.Error("World must be nil until WithWorldModel is called")
	}

	a.WithNetwork(nopCommunicator{}, nil, time.Millisecond)
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "ALERT", Timestamp: time.Now()})
	a.cooperate() // must not panic with World == nil

	if a.World != nil {
		t.Error("networking alone must not create a world model")
	}

	// The affordance tier, however, is always live once networking is on
	// — a cheaper tier never depends on a more expensive one.
	nb, _ := a.Neighbors.Get("b")
	if !nb.Affordances.Has(Alerted) {
		t.Error("affordances must work without a world model")
	}
}

func TestWorldModelNetworkPictureUnchangedWithoutOptIn(t *testing.T) {
	a := New("self", constantSensor(1), time.Millisecond)
	a.WithNetwork(nopCommunicator{}, nil, time.Millisecond)
	a.State.Observe(Observation{Timestamp: time.Now(), Value: 1})

	pic := a.NetworkPicture()
	for _, forbidden := range []string{"WORLD MODEL", "advisories"} {
		if strings.Contains(pic, forbidden) {
			t.Errorf("NetworkPicture leaked %q for an agent that never opted into Milestone 8:\n%s", forbidden, pic)
		}
	}
	if !strings.Contains(pic, "no peer events heard yet") {
		t.Errorf("Milestone 5 Extended output changed:\n%s", pic)
	}
}

func TestWorldModelNetworkPictureIncludesGraphWhenEnabled(t *testing.T) {
	a := worldTestAgent("self")
	now := time.Now()
	a.State.Observe(Observation{Timestamp: now, Value: 1})
	a.receiveHeartbeat(Heartbeat{ID: "b", Status: "CALM", Timestamp: now})
	a.updateWorld(now)

	pic := a.NetworkPicture()
	for _, want := range []string{"WORLD MODEL", "reachable_via", "advisories", "b ->"} {
		if !strings.Contains(pic, want) {
			t.Errorf("NetworkPicture missing %q:\n%s", want, pic)
		}
	}
}
