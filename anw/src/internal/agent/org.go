package agent

import (
	"fmt"
	"math"
	"time"
)

// Milestone 15 (Objective 17): self organisation.
//
// Three things emerge from local rules, with nobody in charge:
//
//	Communities. Each agent adopts the smallest root ID it can reach
//	over good links. A root keeps raising a counter, and a root whose
//	counter stops moving is forgotten, so communities split and re-form
//	with the network instead of remembering members who left.
//
//	Leaders. Each agent votes for the member it rates best from its own
//	first-hand experience, and sticks with the incumbent unless someone
//	is clearly better. A leader is whoever holds a majority of its
//	community. It has no authority: it goes first at proposing joint
//	plans, and everything still works without one.
//
//	Roles. Agents have different thresholds for responding to unclaimed
//	work, the way ants do. Sensitive agents turn worker at a small
//	backlog, the rest only if it keeps growing, and all return to
//	watching when it clears.

// Role is what an agent currently spends its effort on.
type Role int

const (
	RoleSentinel Role = iota // watches; leaves shared work to others
	RoleWorker               // claims tasks
)

func (r Role) String() string {
	if r == RoleWorker {
		return "worker"
	}
	return "sentinel"
}

// OrgReport is what an agent tells peers about its place in the network.
type OrgReport struct {
	Root string `json:"root"`
	Seq  uint64 `json:"seq"`
	Hops int    `json:"hops,omitempty"`
	Vote string `json:"vote,omitempty"`
	Role Role   `json:"role"`
}

const (
	maxOrgHops = 16

	// linkGood is the share of expected heartbeats that must arrive for a
	// link to hold a community together; linkBad is where a good link
	// stops counting. The gap prevents flapping.
	linkGood = 0.6
	linkBad  = 0.35

	leaderHysteresis = 0.15
	roleDwellBeats   = 10
)

type orgPeer struct {
	report  OrgReport
	first   time.Time
	window  time.Time
	heard   int
	quality float64
	good    bool
	seen    bool // quality measured at least once
}

// Organization is one agent's place in the self-organised network.
type Organization struct {
	// FixedRole pins the role (for comparison and for deployments that
	// want it); nil lets it adapt.
	FixedRole *Role

	peers    map[string]*orgPeer
	root     string
	rootSeq  uint64
	rootHops int
	rootAt   time.Time
	dead     map[string]uint64 // roots given up on, and the counter they stopped at
	seq      uint64

	vote      string
	role      Role
	roleSince time.Time
	backlog   float64
	threshold float64

	// Changes counts leader changes this agent has observed.
	Changes    int
	lastLeader string
}

// WithOrganization lets this agent join communities, elect leaders and
// adapt its role.
func (a *Agent) WithOrganization() *Agent {
	a.Org = &Organization{
		peers: make(map[string]*orgPeer), root: a.State.ID, dead: make(map[string]uint64), vote: a.State.ID,
		// A fixed personal threshold between 0.02 and 0.5 unclaimed
		// tasks per member spreads the response across the community.
		threshold: 0.02 + 0.48*float64(rendezvous("role", a.State.ID)%1000)/1000,
	}
	return a
}

func (a *Agent) orgBeat() time.Duration {
	if a.HeartbeatInterval > 0 {
		return a.HeartbeatInterval
	}
	return a.Tick
}

func (a *Agent) receiveOrg(hb Heartbeat, now time.Time) {
	o := a.Org
	if o == nil {
		return
	}
	p, ok := o.peers[hb.ID]
	if !ok {
		p = &orgPeer{first: now, window: now}
		o.peers[hb.ID] = p
	}
	p.heard++
	if hb.Org == nil {
		return
	}
	p.report = *hb.Org
	if !p.good || p.report.Hops < 0 || p.report.Hops >= maxOrgHops {
		return
	}
	r := p.report
	if last, gone := o.dead[r.Root]; gone && r.Seq <= last {
		return // an echo of a root that has already stopped
	}
	better := r.Root < o.root || (r.Root == o.root && r.Seq > o.rootSeq)
	if r.Root != "" && r.Root != a.State.ID && better {
		o.root, o.rootSeq, o.rootHops, o.rootAt = r.Root, r.Seq, r.Hops+1, now
		delete(o.dead, r.Root)
	}
}

func (a *Agent) stepOrg(now time.Time) {
	o := a.Org
	if o == nil {
		return
	}
	beat := a.orgBeat()
	span := 10 * beat
	for id, p := range o.peers {
		if now.Sub(p.window) < span {
			continue
		}
		q := math.Min(1, float64(p.heard)*float64(beat)/float64(now.Sub(p.window)))
		if p.seen {
			q = 0.5*p.quality + 0.5*q
		}
		p.quality, p.seen, p.heard, p.window = q, true, 0, now
		if q >= linkGood {
			p.good = true
		} else if q < linkBad {
			p.good = false
		}
		if a.Neighbors != nil && p.quality < 0.01 && !a.peerAlive(id, now) {
			delete(o.peers, id)
		}
	}
	if o.root != a.State.ID && (now.Sub(o.rootAt) > 2*a.StaleThreshold || a.State.ID < o.root) {
		if len(o.dead) > 256 {
			o.dead = make(map[string]uint64)
		}
		o.dead[o.root] = o.rootSeq
		o.root, o.rootSeq, o.rootHops = a.State.ID, 0, 0
	}
	a.voteLeader(now)
	a.chooseRole(now, beat)
}

// Members lists this agent's community as it sees it, itself included.
func (a *Agent) Members() []string {
	out := []string{a.State.ID}
	if a.Org == nil {
		return out
	}
	for _, id := range sortedKeys(a.Org.peers) {
		p := a.Org.peers[id]
		if p.report.Root == a.Org.root && a.eligiblePeer(id, timeNow()) {
			out = append(out, id)
		}
	}
	return out
}

// Community names this agent's community by its root.
func (a *Agent) Community() string {
	if a.Org == nil {
		return ""
	}
	return a.Org.root
}

// fitness rates a member from this agent's own experience of it. Nothing
// the member says about itself is used, or the best liar would lead.
func (a *Agent) fitness(id string, now time.Time) float64 {
	p, ok := a.Org.peers[id]
	if !ok {
		return 0
	}
	tenure := now.Sub(p.first).Seconds()
	tenure /= tenure + 60
	trust := initialTrust
	if a.Trust != nil {
		trust = a.Trust.TrustOf(id)
	}
	return 0.4*trust + 0.3*p.quality + 0.3*tenure
}

func (a *Agent) voteLeader(now time.Time) {
	o := a.Org
	members := a.Members()
	count := map[string]int{}
	for _, id := range members {
		if p := o.peers[id]; p != nil {
			count[p.report.Vote]++
		}
	}
	best, bestScore := "", -1.0
	for _, id := range members {
		if id == a.State.ID {
			continue // others judge this agent; it does not judge itself
		}
		// Round, so agents with near-equal views agree on the ID order.
		if s := math.Round(a.fitness(id, now)*10) / 10; s > bestScore {
			best, bestScore = id, s
		}
	}
	if best == "" {
		o.vote = a.State.ID
	} else {
		in := false
		for _, id := range members {
			in = in || id == o.vote
		}
		// Follow whoever most of the community already backs, unless the
		// alternative is clearly better in this agent's own judgement.
		popular, n := "", 0
		for _, id := range members {
			if count[id] > n {
				popular, n = id, count[id]
			}
		}
		score := func(id string) float64 {
			if id == a.State.ID {
				return bestScore
			}
			return a.fitness(id, now)
		}
		switch {
		case popular != "" && score(popular)+leaderHysteresis >= bestScore:
			o.vote = popular
		case !in || o.vote == a.State.ID || score(o.vote)+leaderHysteresis < bestScore:
			o.vote = best
		}
	}
	if l := a.Leader(); l != o.lastLeader {
		if o.lastLeader != "" {
			o.Changes++
		}
		o.lastLeader = l
	}
}

// Leader is the member holding a majority of this agent's community, or
// "" while there is none.
func (a *Agent) Leader() string {
	if a.Org == nil {
		return ""
	}
	members := a.Members()
	count := map[string]int{a.Org.vote: 1}
	for _, id := range members[1:] {
		count[a.Org.peers[id].report.Vote]++
	}
	for _, id := range members {
		if 2*count[id] > len(members) {
			return id
		}
	}
	return ""
}

func (a *Agent) chooseRole(now time.Time, beat time.Duration) {
	o := a.Org
	if a.Board == nil {
		return
	}
	demand := float64(a.Board.Backlog()) / float64(len(a.Members()))
	o.backlog += 0.2 * (demand - o.backlog)
	want := o.role
	switch {
	case o.FixedRole != nil:
		want = *o.FixedRole
	case o.backlog > o.threshold:
		want = RoleWorker
	case o.backlog < o.threshold/4 && len(a.Board.mine(a.State.ID)) == 0:
		want = RoleSentinel
	}
	if want != o.role && (o.FixedRole != nil || o.roleSince.IsZero() || now.Sub(o.roleSince) >= roleDwellBeats*beat) {
		o.role, o.roleSince = want, now
	}
	a.Board.Reserve = o.role == RoleSentinel
}

// Role is what this agent currently does.
func (a *Agent) Role() Role {
	if a.Org == nil {
		return RoleWorker
	}
	return a.Org.role
}

func (a *Agent) orgReport() *OrgReport {
	o := a.Org
	r := &OrgReport{Root: o.root, Seq: o.rootSeq, Hops: o.rootHops, Vote: o.vote, Role: o.role}
	if o.root == a.State.ID {
		o.seq++
		r.Seq, r.Hops = o.seq, 0
	}
	return r
}

// OrgSummary renders the organisation for NetworkPicture.
func (a *Agent) OrgSummary() string {
	if a.Org == nil {
		return ""
	}
	leader := a.Leader()
	if leader == "" {
		leader = "none"
	}
	return fmt.Sprintf("  organisation: community %s (%d members), leader %s, role %s", a.Community(), len(a.Members()), leader, a.Role())
}
