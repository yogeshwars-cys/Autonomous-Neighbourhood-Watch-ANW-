package agent

import (
	"testing"
	"time"
)

func feed(a *Agent, from int, vals ...float64) {
	base := time.Unix(1e6, 0)
	for i, v := range vals {
		now := base.Add(time.Duration(from+i) * time.Second)
		a.State.Observe(Observation{Timestamp: now, Value: v})
		a.applyLessons(now)
	}
}

func rep(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestLessonsAreLearnedFromOutcomes(t *testing.T) {
	a := New("n", nil, time.Second).WithLessons(true)
	feed(a, 0, append(append(rep(10, 20), rep(25, 25)...), rep(10, 30)...)...)
	serious := 0
	for _, m := range a.Lessons.counts {
		serious += m["n"].Serious
	}
	if serious == 0 {
		t.Fatal("a long severe event taught nothing")
	}
	b := New("n", nil, time.Second).WithLessons(true)
	feed(b, 0, append(append(rep(10, 20), 14), rep(10, 10)...)...)
	for _, m := range b.Lessons.counts {
		if m["n"].Serious > 0 || m["n"].Harmless == 0 {
			t.Fatalf("a lone blip should be harmless, got %+v", *m["n"])
		}
	}
}

func TestOneLiarCannotTeachAndNobodyCanTeachCalm(t *testing.T) {
	l := New("n", nil, time.Second).WithLessons(true).Lessons
	all := func(string) bool { return true }
	*l.entry(5, "liar") = Lesson{Origin: "liar", Shape: 5, Serious: 1 << 30}
	if v := l.Vigilance(5, "n", all); v != 0 {
		t.Fatalf("one peer's word moved vigilance to %.2f", v)
	}
	*l.entry(5, "p2") = Lesson{Origin: "p2", Shape: 5, Serious: 1}
	if v := l.Vigilance(5, "n", all); v <= 0 || v >= 1 {
		t.Fatalf("two agreeing peers gave %.2f", v)
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		*l.entry(5, id) = Lesson{Origin: id, Shape: 5, Harmless: 1 << 30}
	}
	if v := l.Vigilance(5, "n", all); v != 0 {
		t.Fatalf("vigilance should bottom out at 0, got %.2f", v)
	}
}

// However convincing the lesson, it cannot raise an ALERT, and it cannot
// change an agent that measures nothing unusual.
func TestLessonsNeverRaiseAlertOrDisturbACalmAgent(t *testing.T) {
	mk := func() *Agent {
		a := New("n", nil, time.Second).WithLessons(true)
		a.Neighbors = NewNeighborList()
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			a.Neighbors.Update(Heartbeat{ID: id})
			for s := Shape(0); s < 256; s++ {
				if e := a.Lessons.entry(s, id); e != nil {
					e.Serious = 50
				}
			}
		}
		return a
	}
	a := mk()
	feed(a, 0, rep(10, 40)...)
	if a.Lessons.Boosts != 0 || a.State.Status != StatusCalm {
		t.Fatalf("lessons disturbed a calm agent (boosts=%d)", a.Lessons.Boosts)
	}
	base := time.Unix(1e6, 0)
	for i := 0; i < 3; i++ {
		now := base.Add(time.Duration(40+i) * time.Second)
		a.State.Observe(Observation{Timestamp: now, Value: 16})
		own := a.State.Status
		a.applyLessons(now)
		if own != StatusAlert && a.State.Status == StatusAlert {
			t.Fatal("a lesson raised ALERT without the agent's own evidence")
		}
	}
	if a.Lessons.Boosts == 0 {
		t.Fatal("the fixture never exercised a boost, so the test proves nothing")
	}
}

func TestLessonCountsDoNotGrowWhenRelayed(t *testing.T) {
	a := plannerTestAgent("self").WithLessons(true)
	for i := 0; i < 50; i++ {
		a.receiveLessons(Heartbeat{ID: string(rune('a' + i%5)), Lessons: []Lesson{{Origin: "x", Shape: 9, Serious: 2}}})
	}
	if got := a.Lessons.counts[9]["x"].Serious; got != 2 {
		t.Fatalf("a relayed lesson grew from 2 to %d", got)
	}
}
