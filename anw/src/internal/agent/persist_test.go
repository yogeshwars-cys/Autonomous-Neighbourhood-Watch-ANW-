package agent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRestartedAgentKeepsItsVotesPinsAndLessons(t *testing.T) {
	now := time.Unix(1e6, 0)
	id, _ := NewIdentity()
	peer, _ := NewIdentity()
	mk := func() *Agent {
		a := plannerTestAgent("A").WithLessons(true).WithCouncil(3).WithGuard(id, nil)
		a.HeartbeatInterval = time.Second
		a.Council.Voter = func(string) bool { return true }
		return a
	}
	a := mk()
	var saved []byte
	a.Council.OnVote = func() { saved, _ = json.Marshal(a.Snapshot()) }
	hb := Heartbeat{ID: "P", Timestamp: now}
	peer.Sign(&hb)
	if why := a.Guard.admit("A", hb, now); why != "" {
		t.Fatal(why)
	}
	*a.Lessons.entry(3, "A") = Lesson{Origin: "A", Shape: 3, Serious: 4}
	a.Council.Propose("k", []PlanStep{{Kind: "x", Target: "t"}}, now)
	a.stepPlans(now.Add(10 * time.Second))
	mine := a.Council.plans["k"].votes["A"]
	if len(mine) != 1 || saved == nil {
		t.Fatalf("no vote was cast and saved: %v", mine)
	}

	var s Snapshot
	if err := json.Unmarshal(saved, &s); err != nil {
		t.Fatal(err)
	}
	b := mk()
	b.Restore(s, now.Add(20*time.Second))
	// A different idea arrives after the restart. The old vote must stand.
	b.Council.Propose("k", []PlanStep{{Kind: "y", Target: "t"}}, now.Add(20*time.Second))
	for i := 0; i < 100; i++ {
		b.stepPlans(now.Add(time.Duration(30+i) * time.Second))
	}
	for r, v := range b.Council.plans["k"].votes["A"] {
		if v != "" && v != mine[0] {
			t.Fatalf("round %d: voted %s after a restart, had voted %s", r, v, mine[0])
		}
	}
	if b.Guard.admit("A", hb, now.Add(20*time.Second)) == "" {
		t.Error("an old packet was accepted after the restart")
	}
	if e := b.Lessons.counts[3]["A"]; e == nil || e.Serious != 4 {
		t.Error("lessons were lost")
	}
}

func TestFinishedPlansAreNotVotedOnAgain(t *testing.T) {
	now := time.Unix(1e6, 0)
	a := plannerTestAgent("A").WithCouncil(1)
	a.HeartbeatInterval = time.Second
	a.Council.Propose("k", []PlanStep{{Kind: "x", Target: "t"}}, now)
	a.stepPlans(now.Add(planRetention + time.Second))
	a.receivePlans(Heartbeat{ID: "B", Plans: []PlanMsg{{Key: "k", Draft: []PlanStep{{Kind: "y", Target: "t"}}}}}, now.Add(planRetention+2*time.Second))
	if len(a.Council.plans) != 0 {
		t.Fatal("a slower peer revived a finished plan")
	}
}

func TestOnlyAgreedStepsAreAuthorized(t *testing.T) {
	now := time.Unix(1e6, 0)
	a := plannerTestAgent("A").WithCouncil(1).WithTasks(0, 1, nil)
	a.HeartbeatInterval = time.Second
	sees := false
	a.Council.Endorse = func(string, []PlanStep) bool { return sees }
	a.Council.Propose("k", []PlanStep{{Kind: "repair", Target: "web"}}, now)
	a.stepPlans(now.Add(10 * time.Second))
	if _, _, ok := a.Council.Committed("k"); ok {
		t.Fatal("committed a plan nobody endorsed")
	}
	sees = true
	a.stepPlans(now.Add(11 * time.Second))
	h, _, ok := a.Council.Committed("k")
	if !ok {
		t.Fatal("an endorsed plan did not commit")
	}
	good := Task{ID: stepTaskID("k", h, "repair:web"), Kind: "repair", Subject: "web"}
	forged := good
	forged.Subject = "db"
	if !a.Council.Authorizes(good) || a.Council.Authorizes(forged) || a.Council.Authorizes(Task{ID: "t", Kind: "repair", Subject: "web"}) {
		t.Fatal("authorization does not match the agreed steps")
	}
}

func TestRestartedAgentDoesNotRerunAnAgreedPlan(t *testing.T) {
	now := time.Unix(1e6, 0)
	mk := func() *Agent {
		a := plannerTestAgent("A").WithCouncil(1).WithTasks(0, 1, nil)
		a.HeartbeatInterval = time.Second
		return a
	}
	a := mk()
	a.Council.Propose("k", []PlanStep{{Kind: "repair", Target: "web"}}, now)
	a.stepPlans(now.Add(10 * time.Second))
	if len(a.Board.Records()) != 1 {
		t.Fatal("the plan did not start")
	}
	b := mk()
	b.Restore(a.Snapshot(), now.Add(20*time.Second))
	b.stepPlans(now.Add(21 * time.Second))
	if _, _, ok := b.Council.Committed("k"); !ok || len(b.Board.Records()) != 0 {
		t.Fatal("after a restart the agreed plan was forgotten or started again")
	}
}

func TestLatecomerDoesNotRestartAnAgreedPlan(t *testing.T) {
	now := time.Unix(1e6, 0)
	mk := func(id string) *Agent {
		a := New(id, nil, time.Second).WithCouncil(1).WithTasks(0, 1, nil)
		a.HeartbeatInterval = time.Second
		return a
	}
	a, b := mk("A"), mk("B")
	a.Council.Propose("k", []PlanStep{{Kind: "repair", Target: "web"}}, now)
	a.stepPlans(now.Add(10 * time.Second))
	b.receivePlans(Heartbeat{ID: "A", Plans: a.Council.planGossip()}, now.Add(60*time.Second))
	b.stepPlans(now.Add(61 * time.Second))
	if _, _, ok := b.Council.Committed("k"); !ok {
		t.Fatal("the fixture never committed on B, so the test proves nothing")
	}
	if len(b.Board.Records()) != 0 {
		t.Fatal("an agent that joined late started the plan again")
	}
}
