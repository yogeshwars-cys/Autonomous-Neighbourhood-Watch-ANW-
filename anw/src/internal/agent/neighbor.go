package agent

import (
	"sort"
	"time"
)

// Neighbor is everything one agent knows about ANOTHER agent. Compare
// this to State: an agent's own State has a full observation history and
// a continuously-updated baseline. A Neighbor has none of that — just
// whatever the peer last chose to announce, and when. That asymmetry
// between "what I know about myself" and "what I know about others" is
// Objective 2's whole point, made visible in two different struct shapes.
type Neighbor struct {
	ID          string
	Status      string
	DangerScore float64
	LastSeen    time.Time

	// ActiveEventType / ActiveEventConfidence (Milestone 6) mirror the
	// peer's most recently reported EventSummary, if any — the same
	// asymmetry as everywhere else in this struct: whatever the peer
	// last CHOSE to announce, never anything this agent infers or
	// fabricates on its own. Empty ActiveEventType means the peer's
	// last heartbeat carried no active event (either it has none, or
	// event detection isn't enabled on that peer at all — this agent
	// has no way to tell the two apart, and doesn't need to).
	ActiveEventType       string
	ActiveEventConfidence float64

	// Affordances (Milestone 8, Phase 0) is a bitpacked summary of what
	// this peer currently OFFERS — four O(1) cues derived from the
	// fields above plus this agent's own trust score and staleness
	// clock. Deliberately NOT set by Update: Update replaces the whole
	// Neighbor on every heartbeat, so the flags are recomputed
	// immediately afterwards by Agent.refreshAffordances (affordance.go),
	// which is the one place that has access to the trust table and the
	// stale threshold. Zero means "nothing known yet," never "nothing
	// available" — see affordance.go's open-world note.
	Affordances AffordanceFlags
}

// NeighborList is local knowledge about peers — never a global view of
// the network. An agent only knows about peers that have actually sent
// it a heartbeat, and only as recently as their last one.
type NeighborList struct {
	peers map[string]*Neighbor
}

func NewNeighborList() *NeighborList {
	return &NeighborList{peers: make(map[string]*Neighbor)}
}

// Update folds in a heartbeat, overwriting whatever this agent previously
// believed about that peer. There is no merging or averaging — the most
// recent heartbeat simply replaces the old belief, because a stale belief
// about a peer is worse than no belief at all.
func (n *NeighborList) Update(hb Heartbeat) {
	nb := &Neighbor{
		ID:          hb.ID,
		Status:      hb.Status,
		DangerScore: hb.DangerScore,
		LastSeen:    hb.seen(),
	}
	if hb.ActiveEvent != nil {
		nb.ActiveEventType = hb.ActiveEvent.Type
		nb.ActiveEventConfidence = hb.ActiveEvent.Confidence
	}
	n.peers[hb.ID] = nb
}

// All returns every known neighbor, ordered by ID. The order matters:
// cooperation sums floats over this slice, and map order made two agents
// with identical input drift apart in the last few bits.
func (n *NeighborList) All() []*Neighbor {
	out := make([]*Neighbor, 0, len(n.peers))
	for _, nb := range n.peers {
		out = append(out, nb)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Get returns what's known about one specific peer, if anything.
func (n *NeighborList) Get(id string) (*Neighbor, bool) {
	nb, ok := n.peers[id]
	return nb, ok
}

// DeadPeers returns the IDs of neighbors that haven't been seen within threshold.
func (n *NeighborList) DeadPeers(threshold time.Duration) []string {
	var dead []string
	now := timeNow()
	for id, nb := range n.peers {
		if now.Sub(nb.LastSeen) > threshold {
			dead = append(dead, id)
		}
	}
	return dead
}

// AlivePeers returns the IDs of neighbors that are still considered alive.
func (n *NeighborList) AlivePeers(threshold time.Duration) []string {
	var alive []string
	now := timeNow()
	for id, nb := range n.peers {
		if now.Sub(nb.LastSeen) <= threshold {
			alive = append(alive, id)
		}
	}
	return alive
}

// IsAlive checks if a specific peer is considered alive.
func (n *NeighborList) IsAlive(id string, threshold time.Duration) bool {
	nb, ok := n.peers[id]
	if !ok {
		return false
	}
	return timeSince(nb.LastSeen) <= threshold
}

// Count returns the number of tracked neighbors.
func (n *NeighborList) Count() int {
	return len(n.peers)
}
