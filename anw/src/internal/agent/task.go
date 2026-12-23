package agent

import (
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"time"
)

// Milestone 12 (Objective 14): distributed task allocation.
//
// There is no scheduler. Every agent keeps a replica of a small task
// board and gossips it on its heartbeats. A task record only ever moves
// up one total order (see outranks), so replicas converge whatever order
// messages arrive in, and a partition needs no special case.
//
// An agent claims an open task when it believes it can finish it soonest.
// If its view is wrong it waits longer the more peers it thinks are
// better placed, so a task is never stuck waiting for a peer that does
// not know it was expected to act. A claim is a lease: it lapses when
// the claimant stops proving it is alive.

// Capability is a bitmask of what an agent can do. Bits are defined by
// the deployment; zero means "anyone".
type Capability uint32

const (
	CapProbe Capability = 1 << iota
	CapAnalyze
	CapRepair
)

// Task is one unit of work any capable agent may do.
type Task struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	Subject EntityID   `json:"subject,omitempty"`
	Needs   Capability `json:"needs,omitempty"`
	Work    float64    `json:"work"` // abstract units; an agent does Rate units per second
	Origin  string     `json:"origin"`
}

// TaskState is where a task is in its life.
type TaskState int

const (
	TaskOpen TaskState = iota
	TaskClaimed
	TaskDone
	TaskFailed
)

func (s TaskState) String() string {
	return [...]string{"open", "claimed", "done", "failed"}[s]
}

func (s TaskState) terminal() bool { return s >= TaskDone }

// TaskRecord is a task plus who is doing it. This is the wire format.
type TaskRecord struct {
	Task
	State    TaskState `json:"state"`
	Epoch    int       `json:"epoch,omitempty"` // bumped each time a dead claim is taken over
	Claimant string    `json:"claimant,omitempty"`
	Bid      float64   `json:"bid,omitempty"`  // seconds to completion the claimant expected
	Beat     int       `json:"beat,omitempty"` // raised by the claimant to renew its lease
	Result   string    `json:"result,omitempty"`
}

// outranks is a strict total order on records of the same task, and
// merging keeps the higher one. That makes merge commutative,
// associative and idempotent.
func (r TaskRecord) outranks(o TaskRecord) bool {
	if r.State.terminal() != o.State.terminal() {
		return r.State.terminal() // finished work is never undone
	}
	if !r.State.terminal() && r.Epoch != o.Epoch {
		return r.Epoch > o.Epoch
	}
	if r.State != o.State {
		if r.State.terminal() {
			return r.State == TaskDone // one success beats a failure
		}
		return r.State > o.State
	}
	if r.Bid != o.Bid {
		return r.Bid < o.Bid
	}
	if r.Claimant != o.Claimant {
		return r.Claimant < o.Claimant
	}
	if r.Beat != o.Beat {
		return r.Beat > o.Beat
	}
	if r.Epoch != o.Epoch {
		return r.Epoch > o.Epoch
	}
	return r.Result < o.Result
}

// TaskExecutor does the work. Poll is called once per sense tick for the
// task at the head of this agent's queue; the first call starts it.
type TaskExecutor interface {
	Poll(t Task, now time.Time) (state TaskState, result string)
}

// LoadReport is what an agent tells peers about its spare capacity.
type LoadReport struct {
	Caps  Capability `json:"caps"`
	Rate  float64    `json:"rate"`
	Queue float64    `json:"queue"` // unfinished work units it has claimed
}

const (
	maxBoardTasks     = 512
	maxTasksPerBeat   = 12
	maxClaims         = 2 // one running, one ready; the rest stays open for others
	taskGossipRepeats = 4
	taskRetention     = 2 * time.Minute
	settleBeats       = 2 // heartbeats a claim must stand unchallenged before work starts
)

type boardEntry struct {
	rec     TaskRecord
	seen    time.Time // first heard of locally
	changed time.Time // last local change, including lease renewals
	claimed time.Time // when the current claim was made (or first heard of)
	sends   int       // times gossiped since the last change
}

// Board is one agent's replica of the task board.
type Board struct {
	Caps     Capability
	Rate     float64
	Executor TaskExecutor

	// Reserve lets another layer (Milestone 15) hold this agent back
	// from new claims without touching the ones it has.
	Reserve bool

	// Executed counts tasks this agent worked to an end, including any
	// that someone else also did.
	Executed int

	entries map[string]*boardEntry
	strikes map[string]int       // claims a peer held too long
	retired map[string]time.Time // finished and forgotten; never revived
	peers   map[string]LoadReport
	cursor  int
	done    float64 // units finished on the running task (simulated work)
	running string
	lastT   time.Time
}

// WithTasks lets this agent share, claim and carry out tasks. rate is
// how much work it does per second. A nil executor just takes the time
// the work needs.
func (a *Agent) WithTasks(caps Capability, rate float64, ex TaskExecutor) *Agent {
	a.Board = &Board{
		Caps: caps, Rate: rate, Executor: ex,
		entries: make(map[string]*boardEntry),
		strikes: make(map[string]int),
		retired: make(map[string]time.Time),
		peers:   make(map[string]LoadReport),
	}
	return a
}

// Submit puts a task on the board. Submitting an ID that is already
// known changes nothing, so agents that notice the same problem and
// derive the same ID create one task between them.
func (b *Board) Submit(t Task, now time.Time) bool {
	return b.merge(TaskRecord{Task: t}, now)
}

// Record returns this agent's view of a task.
func (b *Board) Record(id string) (TaskRecord, bool) {
	e, ok := b.entries[id]
	if !ok {
		return TaskRecord{}, false
	}
	return e.rec, true
}

// Records returns every task this agent knows, by ID.
func (b *Board) Records() []TaskRecord {
	out := make([]TaskRecord, 0, len(b.entries))
	for _, id := range sortedKeys(b.entries) {
		out = append(out, b.entries[id].rec)
	}
	return out
}

// Backlog counts tasks nobody has claimed.
func (b *Board) Backlog() int {
	n := 0
	for _, e := range b.entries {
		if e.rec.State == TaskOpen {
			n++
		}
	}
	return n
}

func (b *Board) merge(r TaskRecord, now time.Time) bool {
	if r.ID == "" || !(r.Work >= 0) || r.State < TaskOpen || r.State > TaskFailed {
		return false
	}
	if _, gone := b.retired[r.ID]; gone {
		return false
	}
	e, ok := b.entries[r.ID]
	if !ok {
		if len(b.entries) >= maxBoardTasks {
			return false
		}
		b.entries[r.ID] = &boardEntry{rec: r, seen: now, changed: now, claimed: now}
		return true
	}
	if !r.outranks(e.rec) {
		return false
	}
	// The task itself is fixed by whoever is heard first; only its
	// progress can change.
	r.Task = e.rec.Task
	if r.Claimant != e.rec.Claimant || r.Epoch != e.rec.Epoch {
		e.claimed = now
	}
	e.rec, e.changed, e.sends = r, now, 0
	return true
}

func (b *Board) mine(self string) []*boardEntry {
	var out []*boardEntry
	for _, id := range sortedKeys(b.entries) {
		if e := b.entries[id]; e.rec.State == TaskClaimed && e.rec.Claimant == self {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].claimed.Before(out[j].claimed) })
	return out
}

// queued is how much unfinished work an agent is known to hold: what it
// last reported, or what the board shows it claiming, whichever is more.
func (b *Board) queued(id string) float64 {
	sum := 0.0
	for _, e := range b.entries {
		if e.rec.State == TaskClaimed && e.rec.Claimant == id {
			sum += e.rec.Work
		}
	}
	if r, ok := b.peers[id]; ok && r.Queue > sum {
		return r.Queue
	}
	return sum
}

func (b *Board) load(self string) LoadReport {
	q := 0.0
	for _, e := range b.mine(self) {
		q += e.rec.Work
	}
	if b.Executor == nil && q > b.done {
		q -= b.done
	}
	return LoadReport{Caps: b.Caps, Rate: b.Rate, Queue: q}
}

// rendezvous gives each (task, agent) pair a stable pseudo-random score,
// so ties between equally loaded agents break differently per task.
func rendezvous(key, id string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write([]byte(id))
	x := h.Sum64()
	// FNV barely mixes its last bytes into the high bits, and IDs
	// usually differ only there, so finish with an avalanche step.
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	x *= 0xc4ceb9fe1a85ec53
	return x ^ x>>33
}

// stepTasks runs once per sense tick: renew, take over, claim, work.
func (a *Agent) stepTasks(now time.Time) {
	b := a.Board
	if b == nil {
		return
	}
	self := a.State.ID
	beat := a.HeartbeatInterval
	if beat <= 0 {
		beat = a.Tick
	}

	for id, e := range b.entries {
		switch {
		case e.rec.State.terminal():
			if now.Sub(e.changed) > taskRetention {
				b.retired[id] = now
				delete(b.entries, id)
			}
		case e.rec.State == TaskClaimed && e.rec.Claimant != self:
			// The lease has lapsed if the claim was not renewed for as
			// long as it takes to call a silent peer dead. Reopening is
			// local: it only becomes official if someone claims.
			lapsed := now.Sub(e.changed) > a.deadAfterOrStale(e.rec.Claimant)
			// A claimant that is alive but never finishes is hung or
			// hoarding. Its own bid is not a fair limit, since a hoarder
			// bids zero, so allow for a full queue at this agent's pace.
			if b.Rate > 0 && a.Guard != nil {
				fair := math.Max(e.rec.Bid, maxClaims*e.rec.Work/b.Rate)
				limit := time.Duration(maxClaimOverrun*fair*float64(time.Second)) + 20*beat
				if now.Sub(e.claimed) > limit {
					b.strikes[e.rec.Claimant]++
					lapsed = true
				}
			}
			if lapsed {
				e.rec = TaskRecord{Task: e.rec.Task, Epoch: e.rec.Epoch + 1}
				e.seen, e.changed, e.sends = now, now, 0
			}
		}
	}
	for id, t := range b.retired {
		if now.Sub(t) > 10*taskRetention {
			delete(b.retired, id)
		}
	}

	mine := b.mine(self)
	for _, e := range mine {
		if now.Sub(e.changed) >= a.StaleThreshold/3 {
			e.rec.Beat++
			e.changed, e.sends = now, 0
		}
	}
	if !b.Reserve {
		mine = append(mine, a.claimTasks(now, beat, len(mine))...)
	}
	a.workOn(mine, now, beat)
}

func (a *Agent) deadAfterOrStale(id string) time.Duration {
	if a.SelfHeal != nil {
		return a.deadAfter(id)
	}
	return 2 * a.StaleThreshold
}

func (a *Agent) claimTasks(now time.Time, beat time.Duration, held int) []*boardEntry {
	b, self := a.Board, a.State.ID
	if held >= maxClaims || b.Rate <= 0 {
		return nil
	}
	// Who else could take work right now, and how busy are they?
	type rival struct {
		id     string
		rate   float64
		caps   Capability
		queued float64
	}
	var rivals []rival
	for id, r := range b.peers {
		if r.Rate > 0 && a.eligiblePeer(id, now) {
			rivals = append(rivals, rival{id, r.Rate, r.Caps, b.queued(id)})
		}
	}
	myQueue := b.queued(self)

	var open []*boardEntry
	for _, id := range sortedKeys(b.entries) {
		if e := b.entries[id]; e.rec.State == TaskOpen && e.rec.Needs&^b.Caps == 0 {
			open = append(open, e)
		}
	}
	// Oldest first, so nothing starves.
	sort.SliceStable(open, func(i, j int) bool { return open[i].seen.Before(open[j].seen) })

	var out []*boardEntry
	for _, e := range open {
		if held+len(out) >= maxClaims {
			break
		}
		t := e.rec.Task
		cost := (myQueue + t.Work) / b.Rate
		ahead := 0
		for _, r := range rivals {
			if t.Needs&^r.caps != 0 {
				continue
			}
			c := (r.queued + t.Work) / r.rate
			if c < cost-1e-9 || (c < cost+1e-9 && rendezvous(t.ID, r.id) > rendezvous(t.ID, self)) {
				ahead++
			}
		}
		if now.Sub(e.seen) < time.Duration(ahead)*2*beat {
			continue // give better-placed peers their chance first
		}
		e.rec.State, e.rec.Claimant, e.rec.Bid = TaskClaimed, self, cost
		e.rec.Beat++
		e.changed, e.claimed, e.sends = now, now, 0
		myQueue += t.Work
		out = append(out, e)
	}
	return out
}

func (a *Agent) workOn(mine []*boardEntry, now time.Time, beat time.Duration) {
	b := a.Board
	dt := now.Sub(b.lastT)
	b.lastT = now
	if len(mine) == 0 {
		b.running = ""
		return
	}
	e := mine[0]
	if b.running != e.rec.ID {
		// Let a rival claim surface before spending effort, unless the
		// wait was already served while queued.
		if now.Sub(e.claimed) < settleBeats*beat {
			return
		}
		b.running, b.done, dt = e.rec.ID, 0, 0
	}
	state, result := TaskClaimed, ""
	if b.Executor != nil {
		state, result = b.Executor.Poll(e.rec.Task, now)
	} else if b.done += dt.Seconds() * b.Rate; b.done >= e.rec.Work {
		state = TaskDone
	}
	if !state.terminal() {
		return
	}
	e.rec.State, e.rec.Result = state, result
	e.changed, e.sends = now, 0
	b.Executed++
	b.running, b.done = "", 0
}

// eligiblePeer reports whether a peer can be relied on for shared work.
func (a *Agent) eligiblePeer(id string, now time.Time) bool {
	if a.Neighbors == nil || !a.peerAlive(id, now) || a.onProbation(id) || !a.established(id, now) {
		return false
	}
	if a.Board != nil && a.Board.strikes[id] >= maxStrikes {
		return false
	}
	return a.Planner == nil || !a.Planner.Quarantined(EntityID(id), now)
}

// taskGossip picks what to send: recent changes first, then a rotating
// slice of the rest so a peer that missed something catches up.
func (b *Board) taskGossip() []TaskRecord {
	ids := sortedKeys(b.entries)
	sort.SliceStable(ids, func(i, j int) bool {
		return b.entries[ids[i]].sends < b.entries[ids[j]].sends
	})
	var out []TaskRecord
	for _, id := range ids {
		if e := b.entries[id]; e.sends < taskGossipRepeats && len(out) < maxTasksPerBeat-2 {
			e.sends++
			out = append(out, e.rec)
		}
	}
	if len(ids) > 0 {
		sort.Strings(ids)
		for k := 0; k < 2; k++ {
			b.cursor = (b.cursor + 1) % len(ids)
			out = append(out, b.entries[ids[b.cursor]].rec)
		}
	}
	return out
}

func (a *Agent) receiveTasks(hb Heartbeat, now time.Time) {
	b := a.Board
	if b == nil {
		return
	}
	if hb.Load != nil {
		b.peers[hb.ID] = *hb.Load
	}
	n := len(hb.Tasks)
	if n > maxTasksPerBeat {
		n = maxTasksPerBeat
	}
	for _, r := range hb.Tasks[:n] {
		if a.acceptTask(hb.ID, r) {
			b.merge(r, now)
		}
	}
}

// ── Duty roster ─────────────────────────────────────────────────────

// dutyCopies is how many agents look into each uncertain peer.
const dutyCopies = 2

// onDuty reports whether this agent is one of the dutyCopies agents
// responsible for looking into subject. Without a roster every agent
// verifies every peer, and past about ten peers each one runs out of
// action budget with most of the network unexamined. The roster needs no
// messages: all agents rank the same live peers the same way, and a
// brief disagreement only means one extra or one missing look.
func (a *Agent) onDuty(subject EntityID, now time.Time) bool {
	mine := rendezvous(string(subject), a.State.ID)
	ahead := 0
	for _, nb := range a.Neighbors.All() {
		if EntityID(nb.ID) == subject || !a.eligiblePeer(nb.ID, now) {
			continue
		}
		if r, ok := a.Board.peers[nb.ID]; !ok || r.Rate <= 0 {
			continue
		}
		if rendezvous(string(subject), nb.ID) > mine {
			if ahead++; ahead >= dutyCopies {
				return false
			}
		}
	}
	return true
}

// TaskSummary renders the board for NetworkPicture.
func (a *Agent) TaskSummary() string {
	if a.Board == nil {
		return ""
	}
	count := map[TaskState]int{}
	for _, e := range a.Board.entries {
		count[e.rec.State]++
	}
	s := fmt.Sprintf("  tasks: %d open, %d claimed, %d done, %d failed",
		count[TaskOpen], count[TaskClaimed], count[TaskDone], count[TaskFailed])
	for _, r := range a.Board.Records() {
		if r.State == TaskClaimed {
			s += fmt.Sprintf("\n    %s (%s) -> %s, bid %.1fs, epoch %d", r.ID, r.Kind, r.Claimant, r.Bid, r.Epoch)
		}
	}
	return s
}
