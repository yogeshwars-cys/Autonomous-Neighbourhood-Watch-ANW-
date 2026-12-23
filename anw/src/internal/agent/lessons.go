package agent

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Milestone 14 (Objective 16): collective learning.
//
// What is shared: the coarse SHAPE of an event's onset, and how often
// events that began that way turned out to be serious or harmless.
// What stays local: readings, features, baselines, thresholds and trust.
// They describe one sensor in one place and would mislead anyone else.
//
// Counts are kept per origin and merged by maximum, so a lesson relayed
// along many paths is counted once.
//
// Two limits keep borrowed experience from doing harm:
//
//	It can only raise vigilance. Learning from others that something is
//	harmless would let one bad peer teach the network to ignore an
//	attack, so harmless counts only cancel serious ones.
//
//	It can raise an agent to WATCHING, never to ALERT. ALERT still
//	needs evidence from this agent's own sensor.

// Shape is a coarse, unit-free code for how an event looks.
type Shape uint16

// shapeOf buckets a feature vector. Buckets are wide on purpose: two
// sensors never produce equal features, but similar trouble should give
// equal shapes.
func shapeOf(fv FeatureVector) Shape {
	bucket := func(v float64, cuts ...float64) Shape {
		n := Shape(0)
		for _, c := range cuts {
			if v >= c {
				n++
			}
		}
		return n
	}
	dir := Shape(0)
	if fv.Slope > 0 {
		dir = 1
	}
	return bucket(fv.MaxDeviation, watchThreshold, alertThreshold, 2, 5) |
		bucket(fv.Variance, 0.1, 0.4, 1.2)<<3 |
		bucket(math.Abs(fv.Slope), driftSlopeThreshold, spikeSteepThreshold, 0.5)<<5 |
		dir<<7
}

// Lesson is one origin's experience with one shape.
type Lesson struct {
	Origin   string `json:"origin"`
	Shape    Shape  `json:"shape"`
	Serious  int    `json:"serious,omitempty"`
	Harmless int    `json:"harmless,omitempty"`
}

const (
	maxLessonShapes   = 256 // every value shapeOf can return
	maxLessonOrigins  = 64
	maxLessonsPerBeat = 8

	// lessonOriginCap is the most any one origin's count weighs, so a
	// loud peer counts no more than a well-travelled one.
	lessonOriginCap = 3

	// minLessonOrigins is how many different peers must agree before
	// second-hand experience is used at all.
	minLessonOrigins = 2

	// maxVigilance bounds how far lessons lift effective danger. It is
	// below alertThreshold with room to spare.
	maxVigilance = 0.5

	onsetTicks = 3 // an event is described by its first few ticks
)

// LessonBook is one agent's collective memory.
type LessonBook struct {
	// Share false keeps what this agent learns to itself.
	Share bool

	counts map[Shape]map[string]*Lesson
	cursor int

	// The event being lived through.
	hot      int // consecutive elevated ticks
	calm     int // consecutive quiet ticks since
	peak     float64
	onset    map[Shape]bool
	Boosts   int     // ticks on which a lesson raised this agent's status
	lastGain float64 // most recent lift, for explanations
}

// WithLessons lets this agent learn from its own events and, if share is
// set, from its peers'. Needs nothing else enabled.
func (a *Agent) WithLessons(share bool) *Agent {
	a.Lessons = &LessonBook{Share: share, counts: make(map[Shape]map[string]*Lesson)}
	return a
}

func (l *LessonBook) entry(s Shape, origin string) *Lesson {
	m, ok := l.counts[s]
	if !ok {
		if len(l.counts) >= maxLessonShapes {
			return nil
		}
		m = make(map[string]*Lesson)
		l.counts[s] = m
	}
	e, ok := m[origin]
	if !ok {
		if len(m) >= maxLessonOrigins {
			return nil
		}
		e = &Lesson{Origin: origin, Shape: s}
		m[origin] = e
	}
	return e
}

// Vigilance is how much the collected experience says this shape should
// worry the agent, from 0 to 1. usable filters whose experience counts.
func (l *LessonBook) Vigilance(s Shape, self string, usable func(string) bool) float64 {
	var serious, harmless float64
	peers := 0
	own := false
	for origin, e := range l.counts[s] {
		if origin != self && (usable == nil || !usable(origin)) {
			continue
		}
		n := float64(e.Serious + e.Harmless)
		if n == 0 {
			continue
		}
		w := math.Min(n, lessonOriginCap) / n
		serious += w * float64(e.Serious)
		harmless += w * float64(e.Harmless)
		if origin == self {
			own = true
		} else {
			peers++
		}
	}
	if !own && peers < minLessonOrigins {
		return 0
	}
	n := serious + harmless
	return clamp((serious-harmless)/n, 0, 1) * n / (n + 2)
}

// applyLessons runs after cooperation has settled this tick's status.
func (a *Agent) applyLessons(now time.Time) {
	l := a.Lessons
	if l == nil || len(a.State.History) == 0 {
		return
	}
	last := a.State.History[len(a.State.History)-1]
	l.lastGain = 0
	elevated := relativeSignal(last.Value, a.State.Baseline) >= watchThreshold

	if elevated {
		s := shapeOf(ExtractFeatures(a.State.History, a.State.Baseline))
		if l.hot == 0 {
			l.onset, l.peak = map[Shape]bool{}, 0
		}
		l.hot++
		l.calm = 0
		if l.hot <= onsetTicks {
			l.onset[s] = true
		}
		l.peak = math.Max(l.peak, a.State.DangerScore)

		if v := l.Vigilance(s, a.State.ID, func(id string) bool { return a.eligiblePeer(id, now) || a.lessonFrom(id) }); v > 0 {
			danger := a.State.DangerScore
			if a.State.CooperativeDanger > danger {
				danger = a.State.CooperativeDanger
			}
			watch, _ := a.State.effectiveThresholds()
			l.lastGain = maxVigilance * v
			if a.State.Status == StatusCalm && danger+l.lastGain >= watch {
				a.State.Status = StatusWatching
				l.Boosts++
			}
		}
		return
	}
	if l.hot == 0 {
		return
	}
	if l.calm++; l.calm < cooldownTicks {
		return
	}
	// The event is over: it was serious if this agent's own sensor drove
	// danger to alert grade, harmless if it never even reached watch.
	// In between the outcome is unclear, and nothing is learned.
	for s := range l.onset {
		e := l.entry(s, a.State.ID)
		if e == nil {
			continue
		}
		switch {
		case l.peak >= alertThreshold:
			e.Serious++
		case l.peak < watchThreshold:
			e.Harmless++
		}
	}
	l.hot, l.calm = 0, 0
}

// lessonFrom reports whether experience from an origin this agent cannot
// currently hear is still usable: a peer that has since crashed taught
// something real, but only peers met first-hand count.
func (a *Agent) lessonFrom(id string) bool {
	if a.Neighbors == nil {
		return false
	}
	if _, ok := a.Neighbors.Get(id); !ok {
		return false
	}
	return a.Planner == nil || !a.Planner.Quarantined(EntityID(id), timeNow())
}

func (l *LessonBook) gossip(self string) []Lesson {
	if !l.Share {
		return nil
	}
	var all []Lesson
	for _, m := range l.counts {
		for _, e := range m {
			if e.Serious+e.Harmless > 0 {
				all = append(all, *e)
			}
		}
	}
	if len(all) == 0 {
		return nil
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Shape != all[j].Shape {
			return all[i].Shape < all[j].Shape
		}
		return all[i].Origin < all[j].Origin
	})
	var out []Lesson
	for k := 0; k < len(all) && k < maxLessonsPerBeat; k++ {
		l.cursor = (l.cursor + 1) % len(all)
		out = append(out, all[l.cursor])
	}
	return out
}

func (a *Agent) receiveLessons(hb Heartbeat) {
	l := a.Lessons
	if l == nil || !l.Share {
		return
	}
	for i, in := range hb.Lessons {
		if i >= maxLessonsPerBeat {
			break
		}
		if in.Origin == "" || in.Origin == a.State.ID || in.Serious < 0 || in.Harmless < 0 {
			continue
		}
		// With the Milestone 16 guard on, hearsay is not accepted: an
		// origin's experience must come from the origin.
		if a.Guard != nil && in.Origin != hb.ID {
			continue
		}
		e := l.entry(in.Shape, in.Origin)
		if e == nil {
			continue
		}
		if in.Serious > e.Serious {
			e.Serious = in.Serious
		}
		if in.Harmless > e.Harmless {
			e.Harmless = in.Harmless
		}
	}
}

// LessonSummary renders the book for NetworkPicture.
func (a *Agent) LessonSummary() string {
	if a.Lessons == nil {
		return ""
	}
	own, others := 0, 0
	for _, m := range a.Lessons.counts {
		for o := range m {
			if o == a.State.ID {
				own++
			} else {
				others++
			}
		}
	}
	return fmt.Sprintf("  lessons: %d own, %d from peers, raised status on %d tick(s)", own, others, a.Lessons.Boosts)
}
