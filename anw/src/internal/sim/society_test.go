package sim

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"anw/internal/agent"
)

func quiet(seed int64) func(int) agent.Sensor {
	return func(i int) agent.Sensor { return agent.NewSeededSyntheticSensor(10, 0.5, 0, 0, seed*100+int64(i)) }
}

func cfg(n int, seed int64) Config {
	return Config{Nodes: n, Tick: 100 * time.Millisecond, Heartbeat: 200 * time.Millisecond, Latency: 5 * time.Millisecond, Seed: seed}
}

func TestTasksSurviveCrashesLossAndPartition(t *testing.T) {
	for seed := int64(1); seed <= 6; seed++ {
		c := cfg(8, seed)
		c.Loss = 0.2
		n := New(c, quiet(seed), func(i int, a *agent.Agent) { a.WithSelfHealing().WithTasks(agent.CapProbe, 1, nil) })
		n.Filter = func(f, to int, _ *agent.Heartbeat) bool {
			e := n.Elapsed()
			return e < 10*time.Second || e > 20*time.Second || (f < 4) == (to < 4)
		}
		n.At(5*time.Second, func() {
			for k := 0; k < 30; k++ {
				n.Agents[k%8].Board.Submit(agent.Task{ID: fmt.Sprintf("t%02d", k), Needs: agent.CapProbe, Work: 2}, n.Now())
			}
		})
		n.At(12*time.Second, func() { n.Down[1], n.Down[6] = true, true })
		n.Run(60 * time.Second)
		for i, a := range n.Agents {
			if n.Down[i] {
				continue
			}
			if got := len(a.Board.Records()); got != 30 {
				t.Errorf("seed %d node %d knows %d of 30 tasks", seed, i, got)
			}
			for _, r := range a.Board.Records() {
				if r.State != agent.TaskDone {
					t.Errorf("seed %d node %d: %s is %s (claimant %s, epoch %d)", seed, i, r.ID, r.State, r.Claimant, r.Epoch)
				}
			}
		}
		n.Close()
	}
}

func TestTasksOnlyGoToCapableAgents(t *testing.T) {
	n := New(cfg(5, 1), quiet(1), func(i int, a *agent.Agent) {
		caps := agent.CapProbe
		if i == 3 {
			caps |= agent.CapRepair
		}
		a.WithTasks(caps, 1, nil)
	})
	defer n.Close()
	n.At(3*time.Second, func() {
		n.Agents[0].Board.Submit(agent.Task{ID: "fix", Needs: agent.CapRepair, Work: 1}, n.Now())
	})
	n.Run(15 * time.Second)
	if r, _ := n.Agents[0].Board.Record("fix"); r.State != agent.TaskDone || r.Claimant != ID(3) {
		t.Fatalf("want done by %s, got %+v", ID(3), r)
	}
}

// Agreement is the safety property: under random loss, random partitions
// and competing proposals, no two agents ever commit different plans.
func TestNoTwoAgentsEverCommitDifferentPlans(t *testing.T) {
	committed, runs := 0, 0
	for seed := int64(1); seed <= 60; seed++ {
		r := rand.New(rand.NewSource(seed))
		c := cfg(5+r.Intn(4), seed)
		c.Loss = r.Float64() * 0.5
		n := New(c, quiet(seed), func(i int, a *agent.Agent) { a.WithSelfHealing().WithTasks(0, 5, nil).WithCouncil(c.Nodes) })
		side := make([]bool, c.Nodes)
		var shuffle func()
		shuffle = func() { // a new random partition every two seconds
			for i := range side {
				side[i] = r.Intn(2) == 0
			}
			if n.Elapsed() < 25*time.Second {
				n.At(n.Elapsed()+2*time.Second, shuffle)
			} else {
				side = make([]bool, c.Nodes)
			}
		}
		n.At(2*time.Second, shuffle)
		n.Filter = func(f, to int, _ *agent.Heartbeat) bool { return side[f] == side[to] }
		for k := 0; k < 6; k++ {
			who, kind := r.Intn(c.Nodes), string(rune('a'+r.Intn(4)))
			n.At(2*time.Second+time.Duration(r.Intn(8000))*time.Millisecond, func() {
				n.Agents[who].Council.Propose("incident", []agent.PlanStep{{Kind: kind, Target: "x", Work: 1}}, n.Now())
			})
		}
		n.Run(45 * time.Second)
		seen := ""
		for i, a := range n.Agents {
			if h, _, ok := a.Council.Committed("incident"); ok {
				if seen != "" && h != seen {
					t.Fatalf("seed %d: node %d committed %s, another committed %s", seed, i, h, seen)
				}
				seen = h
				committed++
			}
		}
		runs += c.Nodes
		n.Close()
	}
	t.Logf("%d of %d agents committed", committed, runs)
	if committed < runs*8/10 {
		t.Errorf("only %d of %d agents reached a decision after the network healed", committed, runs)
	}
}

func TestMinorityPartitionCannotCommitButMajorityCan(t *testing.T) {
	n := New(cfg(7, 3), quiet(3), func(i int, a *agent.Agent) { a.WithSelfHealing().WithTasks(0, 5, nil).WithCouncil(7) })
	defer n.Close()
	n.Filter = func(f, to int, _ *agent.Heartbeat) bool { return n.Elapsed() < 3*time.Second || (f < 3) == (to < 3) }
	n.At(4*time.Second, func() {
		n.Agents[0].Council.Propose("k", []agent.PlanStep{{Kind: "small", Target: "x"}}, n.Now())
		n.Agents[5].Council.Propose("k", []agent.PlanStep{{Kind: "large", Target: "x"}}, n.Now())
	})
	n.Run(20 * time.Second)
	for i, a := range n.Agents {
		if _, _, ok := a.Council.Committed("k"); ok != (i >= 3) {
			t.Errorf("node %d committed=%v", i, ok)
		}
	}
}

func TestJointPlanRunsStepsInOrderAndOneAtATimePerResource(t *testing.T) {
	n := New(cfg(5, 4), quiet(4), func(i int, a *agent.Agent) { a.WithTasks(0, 1, nil).WithCouncil(5) })
	defer n.Close()
	n.At(3*time.Second, func() {
		n.Agents[0].Council.Propose("k", []agent.PlanStep{
			{Kind: "drain", Target: "web", Work: 1},
			{Kind: "restart", Target: "web", Work: 1, After: []string{"drain:web"}, Resource: "lb"},
		}, n.Now())
		n.Agents[4].Council.Propose("k", []agent.PlanStep{{Kind: "reload", Target: "lb", Work: 1, Resource: "lb"}}, n.Now())
	})
	end := map[string]time.Duration{}
	busy := 0
	for i, a := range n.Agents {
		i := i
		a.OnTick = func(a *agent.Agent, _ time.Time) {
			if i != 2 {
				return
			}
			claimed := 0
			for _, r := range a.Board.Records() {
				if r.State == agent.TaskDone {
					if _, ok := end[r.Kind]; !ok {
						end[r.Kind] = n.Elapsed()
					}
				} else if r.Kind != "drain" {
					claimed++
				}
			}
			if claimed > busy {
				busy = claimed
			}
		}
	}
	n.Run(30 * time.Second)
	if !n.Agents[2].Finished("k") {
		t.Fatalf("plan did not finish: %s", n.Agents[2].PlansSummary())
	}
	if end["drain"] >= end["restart"] {
		t.Errorf("restart ended at %s before drain at %s", end["restart"], end["drain"])
	}
	if busy > 1 {
		t.Errorf("%d steps held the same resource at once", busy)
	}
}

func orgStack(i int, a *agent.Agent) { a.WithSelfHealing().WithTasks(0, 1, nil).WithOrganization() }

// oneLeaderEach checks that every live agent in group shares a community
// and agrees on one live leader inside it.
func oneLeaderEach(t *testing.T, n *Net, when string, groups ...[]int) {
	t.Helper()
	roots := map[string]bool{}
	for _, g := range groups {
		root, leader := n.Agents[g[0]].Community(), n.Agents[g[0]].Leader()
		inside := false
		for _, i := range g {
			a := n.Agents[i]
			if a.Community() != root || a.Leader() != leader {
				t.Errorf("%s: node %d has community %s leader %q; node %d has %s %q", when, i, a.Community(), a.Leader(), g[0], root, leader)
			}
			inside = inside || ID(i) == leader
		}
		if !inside {
			t.Errorf("%s: leader %q is not a live member of its community", when, leader)
		}
		if roots[root] {
			t.Errorf("%s: separate groups share community %s", when, root)
		}
		roots[root] = true
	}
}

func TestCommunitiesSplitHealAndReplaceDeadLeaders(t *testing.T) {
	for seed := int64(1); seed <= 5; seed++ {
		n := New(cfg(9, seed), quiet(seed), orgStack)
		n.Filter = func(f, to int, _ *agent.Heartbeat) bool {
			e := n.Elapsed()
			return e < 30*time.Second || e > 60*time.Second || (f < 4) == (to < 4)
		}
		all := []int{0, 1, 2, 3, 4, 5, 6, 7, 8}
		n.Run(29 * time.Second)
		oneLeaderEach(t, n, "before the split", all)
		n.Run(59 * time.Second)
		oneLeaderEach(t, n, "during the split", all[:4], all[4:])
		n.Run(90 * time.Second)
		oneLeaderEach(t, n, "after healing", all)
		lead := -1
		for i := range all {
			if ID(i) == n.Agents[8].Leader() {
				lead = i
			}
		}
		if lead < 0 {
			t.Fatalf("seed %d: no leader to remove", seed)
		}
		n.Down[lead], n.Down[(lead+1)%9] = true, true
		var rest []int
		for i := range all {
			if !n.Down[i] {
				rest = append(rest, i)
			}
		}
		n.Run(125 * time.Second)
		oneLeaderEach(t, n, "after the leader died", rest)
		n.Close()
	}
}

func TestRolesFollowDemand(t *testing.T) {
	n := New(cfg(10, 1), quiet(1), orgStack)
	defer n.Close()
	workers := func() (k int) {
		for _, a := range n.Agents {
			if a.Role() == agent.RoleWorker {
				k++
			}
		}
		return
	}
	n.Run(20 * time.Second)
	idle := workers()
	for k := 0; k < 80; k++ {
		n.Agents[k%10].Board.Submit(agent.Task{ID: fmt.Sprintf("t%d", k), Work: 3}, n.Now())
	}
	n.Run(30 * time.Second)
	busy := workers()
	n.Run(120 * time.Second)
	after := workers()
	if idle != 0 || busy < 7 || after != 0 {
		t.Errorf("workers idle=%d busy=%d after=%d, want 0, most, 0", idle, busy, after)
	}
	for _, r := range n.Agents[0].Board.Records() {
		if r.State != agent.TaskDone {
			t.Errorf("%s left %s", r.ID, r.State)
		}
	}
}
