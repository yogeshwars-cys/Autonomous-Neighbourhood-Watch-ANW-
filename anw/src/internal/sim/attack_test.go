package sim

import (
	"testing"
	"time"

	"anw/internal/agent"
)

func guarded(t *testing.T, seed int64, nodes int) (*Net, []agent.Identity) {
	t.Helper()
	ids := make([]agent.Identity, nodes)
	for i := range ids {
		var err error
		if ids[i], err = agent.NewIdentity(); err != nil {
			t.Fatal(err)
		}
	}
	return New(cfg(nodes, seed), quiet(seed), func(i int, a *agent.Agent) {
		a.WithSelfHealing().WithTasks(0, 1, nil).WithCouncil(nodes).WithOrganization().WithLessons(true).WithGuard(ids[i], nil)
	}), ids
}

func TestHonestGuardedNetworkRejectsNothing(t *testing.T) {
	n, _ := guarded(t, 1, 5)
	defer n.Close()
	n.At(65*time.Second, func() {
		n.Agents[2].Council.Propose("k", []agent.PlanStep{{Kind: "fix", Target: "x", Work: 1}}, n.Now())
		n.Agents[1].Board.Submit(agent.Task{ID: "t", Work: 1}, n.Now())
	})
	n.Run(100 * time.Second)
	for i, a := range n.Agents {
		for why, k := range a.Guard.Rejected {
			// Jitter can reorder two packets; that is the only excuse.
			if why != "replayed or out of order" {
				t.Errorf("node %d refused %d honest heartbeats: %s", i, k, why)
			}
		}
		if a.Neighbors.Count() != 4 || !a.Finished("k") || a.Leader() == "" {
			t.Errorf("node %d: %d peers, plan finished=%v, leader=%q", i, a.Neighbors.Count(), a.Finished("k"), a.Leader())
		}
		if r, _ := a.Board.Record("t"); r.State != agent.TaskDone {
			t.Errorf("node %d: task is %s", i, r.State)
		}
	}
}

func TestForgedReplayedAndTamperedPacketsAreRefused(t *testing.T) {
	n, ids := guarded(t, 2, 4)
	defer n.Close()
	n.Run(10 * time.Second)
	evil, _ := agent.NewIdentity()
	mk := func(id agent.Identity, name string, at time.Time) agent.Heartbeat {
		hb := agent.Heartbeat{ID: name, Status: "ALERT", DangerScore: 0.9, Timestamp: at}
		id.Sign(&hb)
		return hb
	}
	tampered := mk(ids[1], ID(1), n.Now())
	tampered.DangerScore = 0.1
	unsigned := agent.Heartbeat{ID: ID(1), Status: "ALERT", Timestamp: n.Now()}
	for _, c := range []struct {
		why string
		hb  agent.Heartbeat
	}{
		{"wrong key for this ID", mk(evil, ID(1), n.Now())},
		{"replayed or out of order", mk(ids[1], ID(1), n.Now().Add(-5*time.Second))},
		{"bad signature", tampered},
		{"unsigned", unsigned},
	} {
		before := n.Agents[0].Guard.Rejected[c.why]
		n.Agents[0].Deliver(c.hb)
		if n.Agents[0].Guard.Rejected[c.why] != before+1 {
			t.Errorf("not refused as %q: %v", c.why, n.Agents[0].Guard.Rejected)
		}
		if nb, _ := n.Agents[0].Neighbors.Get(ID(1)); nb.Status == "ALERT" {
			t.Fatalf("a packet that should fail as %q changed what node 0 believes", c.why)
		}
	}
}
