package agent

import (
	"crypto/ed25519"
	"time"
)

// Snapshot is what must survive a restart: whom this agent knows and
// trusts, what it has learned, and how it voted. Readings, baselines and
// the task board are left out; they are rebuilt within seconds.
type Snapshot struct {
	Trust   map[string]SavedTrust `json:"trust,omitempty"`
	Peers   map[string]SavedPeer  `json:"peers,omitempty"`
	Lessons []Lesson              `json:"lessons,omitempty"`
	Plans   []SavedPlan           `json:"plans,omitempty"`
	Retired map[string]time.Time  `json:"retired_plans,omitempty"`
}

// SavedTrust is one peer's reputation.
type SavedTrust struct {
	Score         float64   `json:"score"`
	Agreements    int       `json:"agreements"`
	Disagreements int       `json:"disagreements"`
	Last          time.Time `json:"last"`
}

// SavedPeer is one pinned identity.
type SavedPeer struct {
	Key      []byte    `json:"key"`
	Joined   time.Time `json:"joined"`
	LastSent time.Time `json:"last_sent"`
}

// SavedPlan is one joint plan, including this agent's votes.
type SavedPlan struct {
	PlanMsg
	Born time.Time `json:"born"`
}

// Snapshot copies the durable state. Call it from the agent's own loop
// (OnTick, OnVote) or after Run has returned.
func (a *Agent) Snapshot() Snapshot {
	s := Snapshot{}
	if t := a.Trust; t != nil {
		s.Trust = map[string]SavedTrust{}
		t.mu.RLock()
		for id, v := range t.scores {
			s.Trust[id] = SavedTrust{v, t.agreements[id], t.disagreements[id], t.lastInteraction[id]}
		}
		t.mu.RUnlock()
	}
	if g := a.Guard; g != nil {
		s.Peers = map[string]SavedPeer{}
		for id, key := range g.pins {
			s.Peers[id] = SavedPeer{key, g.joined[id], g.lastSent[id]}
		}
	}
	if l := a.Lessons; l != nil {
		for _, m := range l.counts {
			for _, e := range m {
				if e.Serious+e.Harmless > 0 {
					s.Lessons = append(s.Lessons, *e)
				}
			}
		}
	}
	if c := a.Council; c != nil {
		s.Retired = map[string]time.Time{}
		for k, at := range c.retired {
			s.Retired[k] = at
		}
		for _, key := range sortedKeys(c.plans) {
			p := c.plans[key]
			m := PlanMsg{Key: key, Round: p.round, Commit: p.commit, Votes: map[string][]string{}, Bodies: map[string][]PlanStep{}}
			for _, id := range sortedKeys(p.draft) {
				m.Draft = append(m.Draft, p.draft[id])
			}
			m.Vetoes = sortedKeys(p.vetoes)
			for id, v := range p.votes {
				m.Votes[id] = append([]string(nil), v...)
			}
			for h, b := range p.bodies {
				m.Bodies[h] = b
			}
			s.Plans = append(s.Plans, SavedPlan{m, p.born})
		}
	}
	return s
}

// Restore loads a snapshot. Call it after the With methods and before Run.
func (a *Agent) Restore(s Snapshot, now time.Time) {
	if t := a.Trust; t != nil {
		t.mu.Lock()
		for id, v := range s.Trust {
			t.scores[id] = clamp(v.Score, 0, 1)
			t.agreements[id], t.disagreements[id], t.lastInteraction[id] = v.Agreements, v.Disagreements, v.Last
		}
		t.mu.Unlock()
	}
	if g := a.Guard; g != nil {
		for id, p := range s.Peers {
			if len(p.Key) != ed25519.PublicKeySize {
				continue
			}
			g.pins[id], g.joined[id], g.lastSent[id] = ed25519.PublicKey(p.Key), p.Joined, p.LastSent
		}
	}
	if l := a.Lessons; l != nil {
		for _, e := range s.Lessons {
			if have := l.entry(e.Shape, e.Origin); have != nil {
				*have = e
			}
		}
	}
	if c := a.Council; c != nil {
		for k, at := range s.Retired {
			c.retired[k] = at
		}
		for _, sp := range s.Plans {
			p := c.plan(sp.Key, now)
			if p == nil {
				continue
			}
			p.addSteps(sp.Draft, now)
			for _, id := range sp.Vetoes {
				p.vetoes[id] = true
			}
			for h, b := range sp.Bodies {
				p.addBody(h, b)
			}
			for id, v := range sp.Votes {
				p.votes[id] = append([]string(nil), v...)
			}
			p.round, p.born = sp.Round, sp.Born
			if _, ok := p.bodies[sp.Commit]; ok {
				p.commit, p.inherited = sp.Commit, true
			}
		}
	}
}
