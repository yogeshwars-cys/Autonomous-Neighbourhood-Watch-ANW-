package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Milestone 13 (Objective 15): collaborative planning.
//
// Milestone 9 plans are private and self-directed. A joint plan is a set
// of steps several agents agree to carry out together, in three phases:
//
//	draft   anyone adds steps; drafts merge by union, so proposals made
//	        at the same time become one plan instead of competing.
//	vote    once a draft stops changing, each agent votes for its hash.
//	commit  a hash with a quorum is final. Its steps become Milestone 12
//	        tasks as their dependencies finish.
//
// Safety is the point: two agents must never commit different plans for
// the same problem, even across a partition. An agent votes once per
// round, and may change its choice in a later round only when it can
// prove its earlier choice can no longer reach a quorum. Any two quorums
// overlap, so a second commit is impossible. The price is that a
// minority partition cannot commit. It keeps doing everything that needs
// no agreement (invariant 5: degrade, never stall).
//
// The quorum is only as good as the network size it is computed from.
// Agents that disagree on the size can lose the guarantee, so a real
// deployment must configure it.

// PlanStep is one step of a joint plan.
type PlanStep struct {
	Kind   string     `json:"kind"`
	Target EntityID   `json:"target"`
	Needs  Capability `json:"needs,omitempty"`
	Work   float64    `json:"work"`
	After  []string   `json:"after,omitempty"` // IDs of steps that must finish first

	// Resource serialises steps: no two holding the same one overlap.
	Resource string `json:"resource,omitempty"`

	// Choice marks alternatives. Of the steps sharing a Choice, only the
	// cheapest is kept.
	Choice string `json:"choice,omitempty"`
}

// ID names a step by what it does, so two agents proposing the same
// thing propose the same step.
func (s PlanStep) ID() string { return s.Kind + ":" + string(s.Target) }

// PlanMsg is the wire form of one agent's view of one joint plan.
type PlanMsg struct {
	Key    string                `json:"key"`
	Draft  []PlanStep            `json:"draft,omitempty"`
	Vetoes []string              `json:"vetoes,omitempty"` // step IDs refused by their own target
	Round  int                   `json:"round,omitempty"`
	Votes  map[string][]string   `json:"votes,omitempty"` // voter -> choice per round
	Bodies map[string][]PlanStep `json:"bodies,omitempty"`
	Commit string                `json:"commit,omitempty"`
}

const (
	maxPlansPerBeat = 2
	maxPlans        = 32
	maxPlanSteps    = 24
	maxPlanBodies   = 6
	maxPlanRounds   = 32
	draftSettle     = 4 // heartbeats a draft must be stable before voting
	roundBeats      = 8 // heartbeats before an undecided round is retried
	planRetention   = 3 * time.Minute

	// planMemory is how long a finished key is refused. Agents drop plans
	// at slightly different times, and without this a slower one would
	// hand a plan back to be voted on afresh.
	planMemory = 10 * planRetention
)

type jointPlan struct {
	key     string
	draft   map[string]PlanStep
	vetoes  map[string]bool
	votes   map[string][]string
	bodies  map[string][]PlanStep
	round   int
	commit  string
	changed time.Time // draft last changed
	roundAt time.Time
	born    time.Time

	// inherited marks a plan already agreed when this agent restarted. It
	// has lost track of which steps ran, so it leaves starting them to
	// peers rather than run some twice.
	inherited bool
}

// Council is one agent's replica of the joint plans.
type Council struct {
	// Size is the number of agents quorums are computed from. Zero means
	// "as many as I have ever met", which is only safe on a network
	// whose membership is not changing.
	Size int

	// Faulty is how many members may lie or vote twice. Quorums grow so
	// that any two still share an honest agent.
	Faulty int

	// Refuse lets an agent veto steps aimed at itself.
	Refuse func(PlanStep) bool

	// Voter, if set, limits whose votes count (Milestone 16).
	Voter func(id string) bool

	// Endorse, if set, must approve a plan before this agent votes for
	// it, so a commit means a majority saw the problem for themselves.
	// Abstaining is always safe.
	Endorse func(key string, steps []PlanStep) bool

	// OnVote, if set, runs after this agent votes and before anyone hears
	// of it. An agent that can restart must save its votes here: one that
	// forgot a vote could cast a second, different one.
	OnVote func()

	plans   map[string]*jointPlan
	retired map[string]time.Time // finished keys; never voted on again
	cursor  int
}

// WithCouncil lets this agent take part in joint planning. size is the
// number of agents in the deployment (0: infer from peers met). Steps
// are carried out through the task board, so WithTasks is needed too.
func (a *Agent) WithCouncil(size int) *Agent {
	a.Council = &Council{Size: size, plans: make(map[string]*jointPlan), retired: make(map[string]time.Time)}
	return a
}

func (c *Council) plan(key string, now time.Time) *jointPlan {
	p, ok := c.plans[key]
	if !ok {
		if _, gone := c.retired[key]; gone || len(c.plans) >= maxPlans || key == "" {
			return nil
		}
		p = &jointPlan{key: key, draft: map[string]PlanStep{}, vetoes: map[string]bool{},
			votes: map[string][]string{}, bodies: map[string][]PlanStep{}, changed: now, roundAt: now, born: now}
		c.plans[key] = p
	}
	return p
}

// Propose adds steps to the joint plan for key (a problem, not an
// author: agents responding to the same problem must use the same key).
// It reports false once voting has closed the draft on this agent.
func (c *Council) Propose(key string, steps []PlanStep, now time.Time) bool {
	p := c.plan(key, now)
	if p == nil || p.commit != "" {
		return false
	}
	return p.addSteps(steps, now)
}

func (p *jointPlan) addSteps(steps []PlanStep, now time.Time) bool {
	changed := false
	for _, s := range steps {
		if s.Kind == "" || !(s.Work >= 0) {
			continue
		}
		id := s.ID()
		old, ok := p.draft[id]
		if !ok && len(p.draft) >= maxPlanSteps {
			continue
		}
		m := s
		if ok {
			m = mergeStep(old, s)
		} else {
			m.After = unionStrings(nil, s.After)
		}
		if !ok || !sameStep(old, m) {
			p.draft[id] = m
			changed = true
		}
	}
	if changed {
		p.changed = now
	}
	return changed
}

// mergeStep joins two versions of a step field by field with
// order-independent operations, so every agent ends with the same one.
func mergeStep(a, b PlanStep) PlanStep {
	a.Needs |= b.Needs
	if b.Work > a.Work {
		a.Work = b.Work
	}
	if b.Resource > a.Resource {
		a.Resource = b.Resource
	}
	if b.Choice > a.Choice {
		a.Choice = b.Choice
	}
	a.After = unionStrings(a.After, b.After)
	return a
}

func sameStep(a, b PlanStep) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func unionStrings(a, b []string) []string {
	set := map[string]bool{}
	for _, s := range a {
		set[s] = true
	}
	for _, s := range b {
		set[s] = true
	}
	if len(set) == 0 {
		return nil
	}
	return sortedKeys(set)
}

// resolve turns a merged draft into an executable plan. It is a pure
// function of the draft, so agents with the same draft get the same plan
// without discussing it: vetoed steps go, the cheapest alternative wins,
// and ordering edges that would close a cycle are dropped.
func (p *jointPlan) resolve() []PlanStep {
	keep := map[string]PlanStep{}
	best := map[string]string{}
	for _, id := range sortedKeys(p.draft) {
		s := p.draft[id]
		if p.vetoes[id] {
			continue
		}
		if s.Choice != "" {
			if cur, ok := best[s.Choice]; ok {
				if keep[cur].Work <= s.Work {
					continue
				}
				delete(keep, cur)
			}
			best[s.Choice] = id
		}
		keep[id] = s
	}
	after := map[string][]string{}
	var reaches func(from, to string) bool
	reaches = func(from, to string) bool {
		if from == to {
			return true
		}
		for _, n := range after[from] {
			if reaches(n, to) {
				return true
			}
		}
		return false
	}
	var out []PlanStep
	for _, id := range sortedKeys(keep) {
		for _, dep := range keep[id].After {
			if _, ok := keep[dep]; ok && !reaches(dep, id) {
				after[id] = append(after[id], dep)
			}
		}
	}
	for _, id := range sortedKeys(keep) {
		s := keep[id]
		s.After, s.Choice = after[id], ""
		out = append(out, s)
	}
	return out
}

func planHash(key string, steps []PlanStep) string {
	raw, _ := json.Marshal(steps)
	h := sha256.Sum256(append([]byte(key+"\x00"), raw...))
	return hex.EncodeToString(h[:8])
}

// quorum is the smallest vote count such that any two quorums share at
// least one honest voter.
func (c *Council) quorum(n int) int { return (n+c.Faulty)/2 + 1 }

func (c *Council) size(a *Agent) int {
	if c.Size > 0 {
		return c.Size
	}
	n := 1
	if a.Neighbors != nil {
		n += a.Neighbors.Count()
	}
	return n
}

func (c *Council) counts(voter string) bool { return c.Voter == nil || c.Voter(voter) }

// defaultVoter limits votes to established peers once a guard is on.
func (a *Agent) defaultVoter(c *Council) {
	if c.Voter == nil && a.Guard != nil {
		c.Voter = func(id string) bool { return a.established(id, timeNow()) }
	}
}

// tally counts votes per choice in one round.
func (c *Council) tally(p *jointPlan, round int) map[string]int {
	out := map[string]int{}
	for id, v := range p.votes {
		if round < len(v) && v[round] != "" && c.counts(id) {
			out[v[round]]++
		}
	}
	return out
}

// stepPlans runs once per sense tick.
func (a *Agent) stepPlans(now time.Time) {
	c := a.Council
	if c == nil {
		return
	}
	beat := a.HeartbeatInterval
	if beat <= 0 {
		beat = a.Tick
	}
	a.defaultVoter(c)
	n := c.size(a)
	for key, at := range c.retired {
		if now.Sub(at) > planMemory {
			delete(c.retired, key)
		}
	}
	for _, key := range sortedKeys(c.plans) {
		p := c.plans[key]
		if now.Sub(p.born) > planRetention {
			delete(c.plans, key)
			c.retired[key] = now
			continue
		}
		if p.commit == "" {
			c.refuse(p, a.State.ID, now)
			c.vote(p, a.State.ID, n, now, beat)
			c.tryCommit(p, n)
		}
		// Only agents that voted start steps. One that heard of the plan
		// later cannot tell which steps already ran, and a majority voted,
		// so somebody who can is still there.
		if p.commit != "" && !p.inherited && len(p.votes[a.State.ID]) > 0 {
			a.runPlan(p, now)
		}
	}
}

func (c *Council) refuse(p *jointPlan, self string, now time.Time) {
	if c.Refuse == nil {
		return
	}
	for id, s := range p.draft {
		if s.Target == EntityID(self) && !p.vetoes[id] && c.Refuse(s) {
			p.vetoes[id] = true
			p.changed = now
		}
	}
}

func (c *Council) vote(p *jointPlan, self string, n int, now time.Time, beat time.Duration) {
	if !c.counts(self) || now.Sub(p.changed) < draftSettle*beat {
		return
	}
	mine := p.votes[self]
	if len(mine) > p.round {
		if now.Sub(p.roundAt) < roundBeats*beat || p.round+1 >= maxPlanRounds {
			return
		}
		p.round++
		p.roundAt = now
	}
	choice := ""
	// Find the latest choice made, and whether it is provably dead: in
	// that round, enough others chose differently that it cannot win.
	for r := len(mine) - 1; r >= 0; r-- {
		if mine[r] == "" {
			continue
		}
		against := 0
		for h, k := range c.tally(p, r) {
			if h != mine[r] {
				against += k
			}
		}
		if against-c.Faulty <= n-c.quorum(n) {
			choice = mine[r] // could still have won: stay with it
		}
		break
	}
	if choice == "" {
		steps := p.resolve()
		if len(steps) == 0 {
			return
		}
		choice = planHash(p.key, steps)
		// Prefer whatever already leads, so split votes converge.
		if p.round > 0 {
			t := c.tally(p, p.round-1)
			for _, h := range sortedKeys(t) {
				if _, known := p.bodies[h]; known && t[h] > t[choice] {
					choice = h
				}
			}
		}
		if _, ok := p.bodies[choice]; !ok {
			p.addBody(choice, steps)
		}
	}
	if c.Endorse != nil && !c.Endorse(p.key, p.bodies[choice]) {
		return
	}
	for len(mine) <= p.round {
		mine = append(mine, "")
	}
	mine[p.round] = choice
	p.votes[self] = mine
	p.roundAt = now
	if c.OnVote != nil {
		c.OnVote()
	}
}

func (p *jointPlan) addBody(h string, steps []PlanStep) {
	if len(p.bodies) < maxPlanBodies && planHash(p.key, steps) == h {
		p.bodies[h] = steps
	}
}

func (c *Council) tryCommit(p *jointPlan, n int) {
	for r := 0; r <= p.round; r++ {
		t := c.tally(p, r)
		for _, h := range sortedKeys(t) {
			if _, ok := p.bodies[h]; ok && t[h] >= c.quorum(n) {
				p.commit = h
				return
			}
		}
	}
}

func stepTaskID(key, commit, step string) string { return "plan/" + key + "/" + commit + "/" + step }

// runPlan puts every step whose turn has come on the task board. Any
// agent may do this; the task ID is derived, so they create one task.
func (a *Agent) runPlan(p *jointPlan, now time.Time) {
	if a.Board == nil {
		return
	}
	busy := map[string]bool{}
	for _, s := range p.bodies[p.commit] {
		if r, ok := a.Board.Record(stepTaskID(p.key, p.commit, s.ID())); ok && !r.State.terminal() && s.Resource != "" {
			busy[s.Resource] = true
		}
	}
	for _, s := range p.bodies[p.commit] {
		id := stepTaskID(p.key, p.commit, s.ID())
		if _, ok := a.Board.Record(id); ok || busy[s.Resource] {
			continue
		}
		ready := true
		for _, dep := range s.After {
			if r, ok := a.Board.Record(stepTaskID(p.key, p.commit, dep)); !ok || r.State != TaskDone {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		if a.Board.Submit(Task{ID: id, Kind: s.Kind, Subject: s.Target, Needs: s.Needs, Work: s.Work, Origin: "council"}, now) && s.Resource != "" {
			busy[s.Resource] = true
		}
	}
}

// Committed returns the agreed steps for key, if agreement was reached.
func (c *Council) Committed(key string) (hash string, steps []PlanStep, ok bool) {
	p, found := c.plans[key]
	if !found || p.commit == "" {
		return "", nil, false
	}
	return p.commit, p.bodies[p.commit], true
}

// Authorizes reports whether t is a step of a plan this agent knows to be
// agreed. Executors with real effects must check it, since any peer can
// put a task on the board.
func (c *Council) Authorizes(t Task) bool {
	for key, p := range c.plans {
		if p.commit == "" {
			continue
		}
		for _, s := range p.bodies[p.commit] {
			if t.ID == stepTaskID(key, p.commit, s.ID()) && t.Kind == s.Kind && t.Subject == s.Target {
				return true
			}
		}
	}
	return false
}

// PlanStage is how far a joint plan has got.
type PlanStage string

const (
	PlanVoting  PlanStage = "voting"
	PlanRunning PlanStage = "running"
	PlanDone    PlanStage = "done"
	PlanFailed  PlanStage = "failed"
)

// PlanStages lists every joint plan this agent currently knows of.
func (a *Agent) PlanStages() map[string]PlanStage {
	out := map[string]PlanStage{}
	if a.Council == nil {
		return out
	}
	for key, p := range a.Council.plans {
		switch {
		case p.commit == "":
			out[key] = PlanVoting
		case a.Finished(key):
			out[key] = PlanDone
		default:
			out[key] = PlanRunning
			for _, s := range p.bodies[p.commit] {
				if a.Board == nil {
					break
				}
				if r, ok := a.Board.Record(stepTaskID(key, p.commit, s.ID())); ok && r.State == TaskFailed {
					out[key] = PlanFailed
				}
			}
		}
	}
	return out
}

// Finished reports whether every step of the committed plan is done.
func (a *Agent) Finished(key string) bool {
	if a.Council == nil || a.Board == nil {
		return false
	}
	h, steps, ok := a.Council.Committed(key)
	if !ok {
		return false
	}
	for _, s := range steps {
		if r, ok := a.Board.Record(stepTaskID(key, h, s.ID())); !ok || r.State != TaskDone {
			return false
		}
	}
	return true
}

func (c *Council) planGossip() []PlanMsg {
	keys := sortedKeys(c.plans)
	var out []PlanMsg
	for k := 0; k < len(keys) && k < maxPlansPerBeat; k++ {
		c.cursor = (c.cursor + 1) % len(keys)
		p := c.plans[keys[c.cursor]]
		m := PlanMsg{Key: p.key, Round: p.round, Commit: p.commit, Vetoes: sortedKeys(p.vetoes),
			Votes: map[string][]string{}, Bodies: map[string][]PlanStep{}}
		for id, v := range p.votes {
			m.Votes[id] = append([]string(nil), v...)
		}
		for h, b := range p.bodies {
			if p.commit == "" || h == p.commit {
				m.Bodies[h] = b
			}
		}
		if p.commit == "" {
			for _, id := range sortedKeys(p.draft) {
				m.Draft = append(m.Draft, p.draft[id])
			}
		}
		out = append(out, m)
	}
	return out
}

func (a *Agent) receivePlans(hb Heartbeat, now time.Time) {
	c := a.Council
	if c == nil {
		return
	}
	msgs := hb.Plans
	if len(msgs) > maxPlansPerBeat {
		msgs = msgs[:maxPlansPerBeat]
	}
	for _, m := range msgs {
		p := c.plan(m.Key, now)
		if p == nil {
			continue
		}
		if p.commit == "" {
			p.addSteps(m.Draft, now)
			for _, id := range m.Vetoes {
				// Only the target may veto, so a veto is believed when
				// the target itself says it.
				if s, ok := p.draft[id]; ok && s.Target == EntityID(hb.ID) && !p.vetoes[id] {
					p.vetoes[id] = true
					p.changed = now
				}
			}
		}
		for _, h := range sortedKeys(m.Bodies) {
			if _, ok := p.bodies[h]; !ok {
				p.addBody(h, m.Bodies[h])
			}
		}
		for voter, v := range m.Votes {
			// The first vote heard for a round stands; nobody can change
			// it afterwards, and nobody can speak for this agent.
			if voter == a.State.ID || len(v) > maxPlanRounds || (a.Guard != nil && voter != hb.ID) {
				continue
			}
			have := p.votes[voter]
			for len(have) < len(v) {
				have = append(have, "")
			}
			for r := range v {
				if have[r] == "" {
					have[r] = v[r]
				}
			}
			p.votes[voter] = have
		}
		if m.Round > p.round && m.Round < maxPlanRounds {
			p.round, p.roundAt = m.Round, now
		}
	}
}

// PlansSummary renders joint plans for NetworkPicture.
func (a *Agent) PlansSummary() string {
	if a.Council == nil || len(a.Council.plans) == 0 {
		return ""
	}
	s := "  joint plans:"
	for _, key := range sortedKeys(a.Council.plans) {
		p := a.Council.plans[key]
		state := fmt.Sprintf("drafting (%d steps, round %d)", len(p.draft), p.round)
		if p.commit != "" {
			ids := []string{}
			for _, st := range p.bodies[p.commit] {
				ids = append(ids, st.ID())
			}
			sort.Strings(ids)
			state = fmt.Sprintf("committed %s %v, finished=%v", p.commit, ids, a.Finished(key))
		}
		s += fmt.Sprintf("\n    %s: %s", key, state)
	}
	return s
}
