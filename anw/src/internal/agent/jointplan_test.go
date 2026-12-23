package agent

import (
	"math/rand"
	"reflect"
	"testing"
	"time"
)

func TestDraftResolutionIsOrderIndependentAndAcyclic(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	now := time.Unix(1e6, 0)
	kinds := []string{"a", "b", "c", "d", "e"}
	for trial := 0; trial < 1500; trial++ {
		var steps []PlanStep
		for i := 0; i < 8; i++ {
			s := PlanStep{Kind: kinds[r.Intn(5)], Target: "x", Work: float64(r.Intn(4))}
			if r.Intn(3) == 0 {
				s.Choice = "alt"
			}
			for k := 0; k < r.Intn(3); k++ {
				s.After = append(s.After, kinds[r.Intn(5)]+":x")
			}
			steps = append(steps, s)
		}
		var want []PlanStep
		for order := 0; order < 3; order++ {
			c := &Council{plans: map[string]*jointPlan{}}
			for _, i := range r.Perm(len(steps)) {
				c.Propose("k", steps[i:i+1], now)
			}
			got := c.plans["k"].resolve()
			if order == 0 {
				want = got
			} else if !reflect.DeepEqual(got, want) {
				t.Fatalf("same proposals, different plans:\n%+v\n%+v", got, want)
			}
		}
		done := map[string]bool{}
		for range want {
			for _, s := range want {
				ok := true
				for _, d := range s.After {
					ok = ok && done[d]
				}
				if ok {
					done[s.ID()] = true
				}
			}
		}
		if len(done) != len(want) {
			t.Fatalf("plan can never finish: %+v", want)
		}
	}
}

func TestCheapestAlternativeWinsAndOwnersCanVeto(t *testing.T) {
	c := &Council{plans: map[string]*jointPlan{}}
	now := time.Unix(1e6, 0)
	c.Propose("k", []PlanStep{{Kind: "restart", Target: "db", Work: 5, Choice: "fix"}}, now)
	c.Propose("k", []PlanStep{{Kind: "failover", Target: "db", Work: 2, Choice: "fix"}}, now)
	p := c.plans["k"]
	if got := p.resolve(); len(got) != 1 || got[0].Kind != "failover" {
		t.Fatalf("want failover only, got %+v", got)
	}
	p.vetoes["failover:db"] = true
	if got := p.resolve(); len(got) != 1 || got[0].Kind != "restart" {
		t.Fatalf("a vetoed step must give way to the alternative, got %+v", got)
	}
}

func TestOnlyTheTargetsOwnVetoCounts(t *testing.T) {
	a := plannerTestAgent("self").WithCouncil(3)
	now := timeNow()
	draft := []PlanStep{{Kind: "restart", Target: "p1", Work: 1}}
	send := func(from string) {
		a.receivePlans(Heartbeat{ID: from, Plans: []PlanMsg{{Key: "k", Draft: draft, Vetoes: []string{"restart:p1"}}}}, now)
	}
	send("p2")
	if len(a.Council.plans["k"].vetoes) != 0 {
		t.Fatal("a bystander vetoed someone else's step")
	}
	send("p1")
	if !a.Council.plans["k"].vetoes["restart:p1"] {
		t.Fatal("the target's own veto was ignored")
	}
}

// A protocol-level fuzz of the voting rule: a handful of councils, each
// message delivered to a random subset, proposals arriving mid-vote and
// changing the draft. Slow, lossy and unfair by design.
func TestVotingIsSafeUnderAdversarialDelivery(t *testing.T) {
	commits, late := 0, 0
	for seed := int64(0); seed < 4000; seed++ {
		r := rand.New(rand.NewSource(seed))
		n := 3 + r.Intn(3)
		now := time.Unix(1e6, 0)
		as := make([]*Agent, n)
		for i := range as {
			as[i] = New(string(rune('A'+i)), nil, time.Second).WithCouncil(n)
			as[i].HeartbeatInterval = time.Second
		}
		first := ""
		for step := 0; step < 60; step++ {
			now = now.Add(time.Duration(1+r.Intn(5)) * time.Second)
			if r.Intn(6) == 0 {
				as[r.Intn(n)].Council.Propose("k", []PlanStep{{Kind: string(rune('a' + r.Intn(6))), Target: "x"}}, now)
			}
			from := r.Intn(n)
			msg := as[from].Council.planGossip()
			for to := range as {
				if to != from && r.Intn(3) == 0 {
					as[to].receivePlans(Heartbeat{ID: as[from].State.ID, Plans: msg}, now)
				}
			}
			as[r.Intn(n)].stepPlans(now)
			for _, a := range as {
				h, _, ok := a.Council.Committed("k")
				if !ok {
					continue
				}
				if first == "" {
					first = h
					commits++
					if a.Council.plans["k"].round > 0 {
						late++
					}
				} else if h != first {
					t.Fatalf("seed %d: two plans committed, %s and %s", seed, first, h)
				}
			}
		}
	}
	if commits < 400 || late < 100 {
		t.Fatalf("only %d commits (%d after round 0): the fuzz is not reaching the interesting cases", commits, late)
	}
	t.Logf("%d of 4000 runs committed, %d after the first round", commits, late)
}
