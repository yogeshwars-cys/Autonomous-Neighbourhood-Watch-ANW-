package agent

import (
	"fmt"
	"sort"
	"time"
)

// ── Milestone 9, Phase 4: the corroboration exchange ────────────────
//
// ActRequestCorroboration is the only rung of the ladder that leaves
// this agent, so it is the only one that needs a wire format. The
// design document that specified this milestone named the action but
// never the protocol; this file is that gap closed, and the choices
// below are made to match what Heartbeat already does rather than to
// invent a second style of messaging.
//
// ── Why piggyback rather than add a message type ────────────────────
//
// Milestone 3 put KnownPeers on the heartbeat rather than running a
// separate discovery channel. Milestone 5 Extended put event digests
// there. Milestone 6 put ActiveEvent there. Each paid the same stated
// tradeoff — a slightly larger packet, in exchange for not maintaining
// a second delivery path with its own retry, ordering and liveness
// semantics. Corroboration pays it a fourth time, for the same reason.
//
// Both fields are omitempty, so an agent with nothing to ask and
// nothing to answer sends exactly the bytes Milestone 8 sent.
//
// ── Why the reply is conclusion-only ────────────────────────────────
//
// Heartbeat has carried conclusions and never evidence since Milestone
// 2: Status and DangerScore cross the wire, Observations and History
// never do. A corroboration reply keeps that boundary exactly — the
// responder shares WHAT IT CONCLUDED about the entity (its own
// Advisory recommendation, and whether it has first-hand grounds), not
// the facts, features, or graph edges it concluded from. A peer learns
// another peer's opinion, never its evidence.
//
// ── Why a reply can never satisfy decision 4 ────────────────────────
//
// A Corroboration is, by construction, a second-hand claim: somebody
// else's conclusion, arriving over UDP, unverifiable. It is therefore
// treated exactly as SourceGossiped is in the WorldModel — it may raise
// attention or inform a plan, and it may NEVER be the thing that
// satisfies the first-hand-evidence gate on the one irreversible
// action. Agent.firstHandEvidence never consults this file, and
// TestGossipAloneCannotEscalate pins that.
//
// ── Why ignoring a request is free ──────────────────────────────────
//
// Invariant 2: peer-directed actions are requests, never commands. A
// recipient may ignore any request, and ignoring is not a fault, not a
// trust penalty, and not an error path. There is deliberately no
// timeout, no retry counter, no "unanswered" bookkeeping and no code
// path anywhere in this package that penalizes silence — a peer that
// never answers is indistinguishable, to this agent, from one that had
// no opinion to offer. TestPeerActionsAreRequestsNotCommands asserts
// that ignoring costs the ignorer nothing.

// Corroboration is one peer's conclusion about a third entity.
type Corroboration struct {
	// About is the entity being asked about.
	About EntityID `json:"about"`

	// From is the responder's own ID. Set by the responder, and treated
	// as a claim rather than ground truth — the same caution
	// Heartbeat.SourceAddr's comment already documents for peer-supplied
	// identity.
	From string `json:"from"`

	// Recommendation is the responder's own Advise() verdict about
	// About, in the same closed vocabulary this agent uses.
	Recommendation string `json:"recommendation"`

	// Since is when the responder's CURRENT view of About began — the
	// raw material for the recipient's timestamp gate (Milestone 10,
	// decision 2b). A reply counts as substantiation only if the
	// responder held this opinion BEFORE the recipient started
	// worrying; a belief formed afterwards may be the recipient's own
	// alarm returning after a lap around the network.
	//
	// Zero when the responder has no reflection enabled, and an
	// unstamped reply is treated as unusable rather than as
	// arbitrarily old — otherwise the guard could be bypassed by simply
	// omitting a field.
	Since time.Time `json:"since,omitempty"`

	// FirstHand reports whether the RESPONDER had locally-observed
	// grounds. Deliberately informational only: it tells this agent that
	// somebody else claims direct evidence, which is still hearsay HERE.
	// It never feeds this agent's own first-hand gate.
	FirstHand bool `json:"first_hand"`
}

func (c Corroboration) String() string {
	hand := "second-hand"
	if c.FirstHand {
		hand = "claims first-hand"
	}
	return fmt.Sprintf("%s says %s about %s (%s)", c.From, c.Recommendation, c.About, hand)
}

// corroborationHistoryLimit bounds how many replies are retained per
// subject, mirroring peerEventHistoryLimit's role for event digests: a
// record that grows forever is a leak, not a memory.
const corroborationHistoryLimit = 8

// maxCorroborationRequests caps how many entities one heartbeat may ask
// about. Without it, an agent that had just learned about a hundred
// unknown peers would put a hundred IDs on every packet — the bounded-
// payload discipline maxRelayEvents already applies to gossip.
const maxCorroborationRequests = 4

// maxPendingCorroborationReplies bounds answers owed but not yet sent.
// Answering is optional (invariant 2), so an agent under a flood of
// questions drops the oldest unsent answers rather than growing a queue
// — the same denial-of-attention reasoning that motivates the action
// budget, applied to the one inbound path a peer can drive for free.
const maxPendingCorroborationReplies = 16

// ── Requesting ──────────────────────────────────────────────────────

// drainCorroborationRequests removes and returns up to
// maxCorroborationRequests pending subjects, sorted for deterministic
// packets. Draining (rather than resending until answered) is what
// makes an unanswered request cost nothing on either side: this agent
// simply asks again next time the planner still wants to know, which is
// itself budget-gated.
func (p *Planner) drainCorroborationRequests() []EntityID {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.pendingCorroboration) == 0 {
		return nil
	}
	out := make([]EntityID, 0, len(p.pendingCorroboration))
	for id := range p.pendingCorroboration {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	if len(out) > maxCorroborationRequests {
		out = out[:maxCorroborationRequests]
	}
	for _, id := range out {
		delete(p.pendingCorroboration, id)
	}
	return out
}

// PendingCorroboration reports how many subjects are queued to be asked
// about — exposed for tests and observability, not used in reasoning.
func (p *Planner) PendingCorroboration() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pendingCorroboration)
}

// ── Answering ───────────────────────────────────────────────────────

// answerCorroborations builds this agent's replies to the requests on
// an incoming heartbeat.
//
// Answering is entirely optional and deliberately narrow: this agent
// replies only about entities it actually has an opinion on, and never
// about the asker itself. That second exclusion matters — answering
// "what do you think of me" would turn a corroboration exchange into a
// reputation-disclosure channel, which is a different feature with
// different privacy consequences, and TrustTable has been explicitly
// private since Milestone 5 ("no two agents share a trust table, and
// trust is never communicated over the network").
func (a *Agent) answerCorroborations(hb Heartbeat) []Corroboration {
	if len(hb.CorroborationRequests) == 0 || a.Planner == nil {
		return nil
	}

	var out []Corroboration
	for _, about := range hb.CorroborationRequests {
		if about == EntityID(hb.ID) {
			continue // never disclose an opinion of the asker, to the asker
		}
		if about == "" || about == EntityID(a.State.ID) {
			continue
		}
		adv := a.Advise(about)
		if adv.Recommendation == AdviseUnknown {
			continue // no opinion is not an answer worth the bytes
		}
		reply := Corroboration{
			About:          about,
			From:           a.State.ID,
			Recommendation: adv.Recommendation,
			FirstHand:      a.firstHandEvidence(about),
		}
		// Stamp when this opinion began, so the asker can apply its own
		// timestamp gate. Only available with reflection enabled; an
		// unstamped reply is still a valid answer, just not usable as
		// substantiation by a reflecting recipient.
		if a.Reflector != nil {
			if rec, since, ok := a.Reflector.AdvisoryOnset(about); ok && rec == adv.Recommendation {
				reply.Since = since
			}
		}
		out = append(out, reply)
	}
	return out
}

// ── Receiving ───────────────────────────────────────────────────────

// ingestCorroborations files incoming replies. They are recorded and
// surfaced, and they inform nothing that could reach an irreversible
// act — see this file's header.
func (a *Agent) ingestCorroborations(cs []Corroboration) {
	if len(cs) == 0 {
		return
	}
	if a.Corroborations == nil {
		a.Corroborations = make(map[EntityID][]Corroboration)
	}
	for _, c := range cs {
		if c.About == "" || c.From == a.State.ID {
			continue
		}
		list := append(a.Corroborations[c.About], c)
		if len(list) > corroborationHistoryLimit {
			list = list[len(list)-corroborationHistoryLimit:]
		}
		a.Corroborations[c.About] = list
	}
}

// CorroborationSummary renders what peers have said about entities this
// agent asked about — sorted for determinism, and omitted entirely when
// nothing has been heard, so an agent that never asked prints nothing.
func (a *Agent) CorroborationSummary() string {
	if len(a.Corroborations) == 0 {
		return ""
	}
	ids := make([]string, 0, len(a.Corroborations))
	for id := range a.Corroborations {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)

	out := "  corroborations heard:"
	for _, id := range ids {
		cs := a.Corroborations[EntityID(id)]
		last := cs[len(cs)-1]
		out += fmt.Sprintf("\n    %s: %d reply(ies), most recent — %s", id, len(cs), last)
	}
	return out
}

// ── First-hand evidence (decision 4) ────────────────────────────────

// firstHandEvidence reports whether THIS agent has at least one
// locally-observed corroborating signal about an entity. This is the
// gate that stands between a second-hand claim and the one action that
// cannot be undone.
//
// Exactly three things count, and all three are things this agent
// witnessed itself:
//
//  1. Its own Status — for a plan about itself.
//  2. Its own active Event — likewise, its own classification of its
//     own sensor.
//  3. A SourceObserved fact in its own WorldModel — meaning a heartbeat
//     from that entity physically arrived over the real socket.
//
// What deliberately does NOT count: a SourceGossiped fact (a peer's
// claim about a third party), a SourceInferred fact (a conclusion this
// agent derived rather than witnessed — including transitive
// reachability), and any Corroboration reply.
//
// This closes, at the action boundary, the path Milestones 3, 6 and 8
// each honestly flagged and left open. A peer can still gossip a false
// claim, and this milestone still does not verify gossip. What changes
// is that an unverified claim can no longer convert directly into an
// irreversible act. The trust gap stays open; its blast radius does
// not.
func (a *Agent) firstHandEvidence(id EntityID) bool {
	if id == EntityID(a.State.ID) {
		return a.State.Status == StatusAlert || a.State.ActiveEvent != nil
	}
	if a.World == nil {
		return false
	}
	f, ok := a.World.Get(EntityID(a.State.ID), id, RelReachableVia)
	if !ok {
		return false
	}
	if f.Source != SourceObserved {
		return false
	}
	// A peer heard from directly, that is currently reporting trouble,
	// is first-hand grounds. Reachability alone is not: "I can reach it"
	// is not evidence that anything is wrong with it.
	nb, ok := a.Neighbors.Get(string(id))
	return ok && nb.Affordances.Has(Alerted)
}
