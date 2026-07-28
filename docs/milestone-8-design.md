# Milestone 8 — World Model (Objective 10: Local Knowledge Graph)

## Scope and numbering

PLAN_2.md's Objective 10 (World Model) asks three questions — how should
an agent represent its environment, what relationships matter, how can
incomplete knowledge be represented — and names three deliverables:
local knowledge graph, infrastructure model, entity relationships.
Milestone 8 is where PLAN_2.md commits those to code.

This milestone was built in phases across design discussion, and the
phases are kept distinct here rather than presented as one unbroken
effort:

- **Phase 0 (`affordance.go`):** a bitpacked `Affordances` field on
  `Neighbor` — four O(1) cues about a direct peer's current state.
  Real, useful — but it is not a graph, has no relationships between
  third parties, and performs no inference. It answers "what does this
  one neighbor currently afford me," not any of Objective 10's three
  questions.
- **Phase 1 (`world.go`, `correlation.go`, `inference.go`):**
  `WorldModel` — a bounded, confidence-and-provenance-aware local
  knowledge graph, plus the correlation tracker and inference rules
  that populate it. This is the actual Milestone 8 deliverable.
- **Phase 2 (`advisory.go`, explicitly not claimed as Objective 10
  territory):** `Advisory` — a fast-and-frugal decision ladder that
  *reads* the graph. This reaches toward PLAN_2.md's Objective 11
  (Planning) and is documented that way, not folded into Milestone 8's
  own claims.

## What this satisfies

Objective 10's three questions, answered directly:

**"How should an agent represent its environment?"** As a bounded set
of `Fact` triples — `Subject --Relation--> Object` — each carrying its
own confidence, provenance, and distance from direct observation. Not
a merged or synced view: every agent's `WorldModel` is built from
whatever has personally reached it, the same "no two agents' pictures
are guaranteed to agree" honesty `NetworkPicture` already established
in Milestone 5 Extended.

**"What relationships matter?"** Three, deliberately: `RelReachableVia`
(topology — the infrastructure-model deliverable), `RelTrusts` (a
structural mirror of the existing `TrustTable`, so trust becomes
queryable alongside everything else instead of living in a parallel,
differently-shaped structure), and `RelSameSegment` (a
behavioral-correlation hint). A fourth, tempting relation —
`RelCausedBy` — was deliberately left out; see decision 3 below.

**"How can incomplete knowledge be represented?"** By open-world
construction: the absence of a fact means *unknown*, never *false*.
Every fact that does exist carries a `Confidence` that decays without
reconfirmation, a `Source` (was this observed directly, told to us, or
derived?), and a `Hops` count (how far is this from something this
agent actually witnessed?). Nothing is ever asserted as permanent or
certain.

## Phase 0: what the affordance bits give us, and where they stop

`AffordanceFlags` (`affordance.go`) is a single byte with four bits —
`Reachable`, `Alerted`, `Trusted`, `ActiveEvent` — computed per-neighbor
by the pure function `NeighborAffordances()` (Neighbor + now +
StaleThreshold + trust score → flags, `Trusted` gated at
`CooperationThreshold = 0.55`), called from `receiveHeartbeat`,
recomputed by `checkNeighborLiveness` on staleness and again on
recovery. It's O(1), zero wire cost, and correctly modeled as "no entry
means unknown."

`CooperationThreshold` sits deliberately *above* `initialTrust` (0.50,
`cooperation.go`), so the `Trusted` bit means "has actually earned
something," not "has not yet lost anything." A brand-new peer is not
trusted, which is what makes cue 2 of the Advisory ladder useful.

What Phase 0 cannot do, by design, is anything relational: it has no way
to represent "node-b told me it can reach node-c," no way to say
"node-a and node-c's alerts keep happening together," and no way to
answer "can I reach node-f at all" for any node this agent hasn't
personally heard a heartbeat from. Every one of Objective 10's three
deliverables requires exactly the thing affordances deliberately don't
have: a relationship *between* two entities, only one of which might be
this agent.

Phase 1 doesn't replace `Affordances` — it sits next to it as a fourth
tier, at a different cost and refresh cadence.

## The four-tier model

```
                       cheap, refreshed often
                               │
   State                  ──  self, every tick (M1)
   Neighbor + Affordances ──  one direct peer, every heartbeat (M2, Phase 0)
   WorldModel (Fact)      ──  multi-hop / relational, every cooperation cycle (Phase 1)
   Advisory               ──  reads tiers 2-3 in cost order, every cooperation cycle (Phase 2, bridge)
                               │
                       expensive, consulted rarely
```

Each tier is a strictly larger commitment of storage and trust than the
one above it, and nothing in a cheaper tier ever blocks on a more
expensive one being available — an agent with `Communicator == nil`
still has `State`; one with `World == nil` still has `Affordances`.
`TestWorldModelIsFullyOptional` and `TestAdvisorySurvivesMissingStructure`
pin that down rather than leaving it as a convention someone has to
remember.

## Core design decisions

### 1. Facts are triples from a closed vocabulary, not a merged view

```go
type EntityID string // a peer ID today; kept distinct from a bare
                      // string so a future entity kind (a sensor, a
                      // subnet) doesn't require an API change later.

type Relation int
const (
    RelReachableVia Relation = iota
    RelTrusts
    RelSameSegment
)

type FactSource int
const (
    SourceObserved FactSource = iota
    SourceInferred
    SourceGossiped
)

type Fact struct {
    Subject, Object EntityID
    Relation        Relation
    Confidence      float64
    Source          FactSource
    Hops            int
    Asserted        time.Time
    LastConfirmed   time.Time
}
```

`Relation` is a small, fixed enum — the same choice `EventType` made in
Milestone 6 over a free-text label. It lets `inference.go`'s rules
pattern-match exhaustively instead of string-matching, and it means a
`Fact` can never claim a relationship this codebase doesn't have a
defined meaning for. `TestInferNeverAssertsCausality` checks this
structurally.

`FactSource`'s *declaration* order and its *evidential* order are
deliberately different. `SourceObserved` is the zero value so an unset
source is only ever the honest one; the ranking used by the merge —
`Observed > Gossiped > Inferred` — lives in `FactSource.weight()`, not
in the enum ordering.

`Facts` are always returned **by value**, so a caller can never mutate
the graph by holding on to a query result.

### 2. Two merge semantics, not one

Reinforcing an existing `(Subject, Relation, Object)` triple does not
behave the same way for every relation. The rule lives in one place,
`Relation.accumulates()`, rather than as a switch repeated inside
`Assert`:

- **`RelReachableVia` and `RelSameSegment` accumulate.** These
  represent belief that something is *true*, strengthened by repeated
  evidence: confidence takes the max of old and new, `Hops` takes the
  min (a newly-discovered shorter path is better evidence than a
  longer one), and `Source` keeps whichever of the two carries more
  weight. A single weak resighting must never erase a well-established
  fact.
- **`RelTrusts` always overwrites.** It's a live structural mirror of
  `TrustTable.Snapshot()`, refreshed every cooperation cycle — not
  accumulated evidence toward a fixed truth, but a continuously-adjusted
  current value that legitimately goes both up and down. Applying the
  accumulate rule here would mean trust could rise but never fall
  inside the graph, silently disagreeing with the `TrustTable` it's
  supposed to mirror.

Under either semantics, `LastConfirmed` always advances. Reconfirmation
is information even when no other field moves: a fact re-witnessed right
now is not as stale as the same fact witnessed a minute ago.

### 3. `SameSegment`, never `CausedBy`

An earlier pass at this design considered a `RelCausedBy` relation,
populated whenever two peers' anomalies correlated strongly. It was cut
deliberately. `pattern.go`'s classification is deterministic and
explainable precisely because it never claims more than its evidence
supports; a correlation count crossing a threshold is not causal
evidence, and asserting `CausedBy` from it would be the one place this
codebase quietly started overclaiming, against its own "no ML,
explainable" principle. `RelSameSegment` says exactly as much as the
evidence supports — "these two keep lighting up together" — and no
more.

### 4. Correlation tracking is the mechanism that's actually stigmergic — `TrustTable` isn't

Worth being precise here, since an earlier pass at this design
mislabeled it. `TrustTable` is bilateral and private: A's belief about
B, never readable by anyone but A. That's reputation, not stigmergy.
The thing that fits the actual definition — an agent leaving a trace
for an unspecified future reader, sensed rather than addressed — is
`CorrelationTracker`: every agent already broadcasts `Status` for
Milestone 2's original reason (telling a direct peer its conclusion),
and `CorrelationTracker` reads the *timing* of that broadcast for a
purpose the sender never intended and the receiver never announces
back. No new message type, no new intent — a trace read off traffic
that already exists for something else.

```go
const (
    correlationWindow          = 5 * time.Second
    sightingBufferSize         = 100
    correlationMinSamples      = 5   // mirrors familiarityMinN (long_term_memory.go)
    correlationConfidenceFloor = 0.6 // closer to alertThreshold (0.70) than
                                      // watchThreshold (0.30) — SameSegment is
                                      // a stronger claim than "watching," so it
                                      // needs stronger evidence than watching does
    correlationEntityCapacity  = 32  // see "gaps closed", below
)
```

A sighting is recorded when a heartbeat arrives whose affordances carry
`Alerted` or `ActiveEvent`. Calm peers are never correlated — the
tracker records peers *lighting up*, not peers existing.

**The co-occurrence rate is `CoOccurrences / min(total(A), total(B))`,
and the `min` denominator is a real choice worth naming.** It asks "does
the rarer of these two essentially always light up alongside the other,"
which is the directional evidence `SameSegment` actually needs. Using
`max` would require the two peers to alert at near-identical volumes
before any correlation registered, which in a network where one node is
noisier than another means the rule effectively never fires. The cost,
stated plainly: a peer that alerts constantly will correlate with a
quiet peer that only ever alerts during those storms, even though the
quiet peer explains very little about the noisy one. That is exactly the
overclaim `SameSegment` is worded to avoid — "these keep lighting up
together" is true in that case; "one causes the other" would not be,
which is why this codebase never says the latter.

### 5. Bounded inference, one pass per tick — never a fixed point

```go
const (
    factCapacityPerEntity = 12
    worldEntityCapacity   = 64               // see "gaps closed", below
    factHalfLife          = 45 * time.Second // matches importanceHalfLife (episodic_memory.go)
    factForgetThreshold   = 0.05             // matches minTrust's "not worth tracking below this" floor
    maxInferenceHops      = 2
    gossipReachConfidence = 0.85
    hopDecay              = 0.9
)
```

`Infer()` runs the rules below exactly once per cooperation cycle — the
same cadence `Trust.DecayStale` already runs at — and asserts only what
falls out of the *current* fact set. It is not a recursive closure:
running rules to a fixed point over a graph that grows with network
size is precisely the unbounded cost this milestone's "light weight"
requirement rules out. Candidates are collected from a snapshot *before*
anything is asserted, so a fact inferred during one call can only be
used as a premise on the next. Multi-hop consequences therefore emerge
gradually over several ticks, the same way `reputation.go`'s
trust-repair already relies on repetition rather than solving
everything in one step. `TestInferIsOnePassNotAFixedPoint` pins the
distinction.

Both rules are bounded independent of network size, by different fixed
constants: `inferTransitiveReachability` costs at most
`factCapacityPerEntity²` (144) candidate joins per entity checked — a
constant regardless of how many nodes exist in the network — and
`inferSameSegment` is bounded by the correlation tracker's pair count,
capped by `correlationEntityCapacity` rather than by network size
either.

`inferTransitiveReachability`: if `(self, ReachableVia, X)` and
`(X, ReachableVia, Y)` both exist and
`Hops(self,X) + Hops(X,Y) + 1 <= maxInferenceHops`, infer
`(self, ReachableVia, Y)` with
`Confidence = conf(self,X) * conf(X,Y) * hopDecay`. `hopDecay` exists
so that even two Confidence-1.0 direct facts chained together don't
produce a Confidence-1.0 inference — two things being true a moment ago
is not the same certainty as one thing being true right now.

`inferSameSegment`: for every entity pair `CorrelationTracker` has at
least `correlationMinSamples` sightings for, if their co-occurrence
rate clears `correlationConfidenceFloor`, assert `SameSegment` in both
directions (it's symmetric, stored as two directed facts rather than
inventing an undirected `Fact` variant for this one case). These facts
carry `Source=Inferred` but `Hops=0`, and the combination is deliberate:
this agent watched the co-occurrence itself with no intermediary, so
there is no distance from observation to record — but the *conclusion*
drawn from those sightings is derived rather than witnessed. `Hops` and
`Source` answer different questions, and this is the case that shows
why they are separate fields.

`SyncTrust`: copies `TrustTable.Snapshot()` into `RelTrusts` facts
every cycle, per decision 2 above.

The three steps run in a fixed order (`Agent.updateWorld`), and the
order is itself the decision:

1. **Decay first**, so stale beliefs are weakened and forgotten *before*
   anything is derived from them — inferring off a fact that was about
   to be dropped would launder a dead belief into a fresh-looking
   conclusion.
2. **SyncTrust second**, so the mirror reflects the trust table as of
   *this* cycle, including any `DecayStale` just applied to it.
3. **Infer last**, over the fact set the first two steps settled.

### 6. Reusing the wire format — no new heartbeat bytes

`RelReachableVia` facts are read entirely out of data `Heartbeat`
already carries:

- Receiving *any* heartbeat from `hb.ID` asserts
  `(self, ReachableVia, hb.ID)`, `Confidence=1.0`, `Source=Observed`,
  `Hops=0` — the strongest evidence there is, since it just happened
  over the real socket.
- Every entry in `hb.KnownPeers` asserts
  `(hb.ID, ReachableVia, peerID)`, `Confidence=gossipReachConfidence`,
  `Source=Gossiped`, `Hops=0` — reinterpreting Milestone 3's
  address-book gossip *with attribution*, instead of flattening it
  straight into this agent's own `AddressBook` the way M3 already does
  elsewhere. Same bytes on the wire, a second, more honest reading of
  them.

`Hops=0` on the gossiped facts is not an oversight: the fact being
recorded is "hb.ID *claims* it can reach peerID," and this agent heard
that claim from hb.ID directly, with nobody in between. The distance
shows up where it belongs — in `inferTransitiveReachability`, which
adds a hop when it chains that claim onto its own reachability to hb.ID.

This is the same tradeoff Milestone 3 named for `KnownPeers` in the
first place, paid a second time for a second purpose, at zero
additional cost.

## Gaps found during implementation, and how they were closed

Four things the design as written did not fully account for. Recorded
here rather than silently patched, matching this project's own "every
design decision must be justified" philosophy.

**1. Phase 0 was not actually implemented.** The design document
recapped `affordance.go` as already shipped, but no such file existed in
the repository, and neither did `CooperationThreshold`. It is
implemented here as specified — `AffordanceFlags`, `NeighborAffordances`,
the `Neighbor.Affordances` field, and the `receiveHeartbeat` /
`checkNeighborLiveness` call sites.

**2. The graph was bounded per entity, but not in the number of
entities.** `factCapacityPerEntity` caps how many facts one subject
holds; nothing capped how many subjects existed, so a network churning
through peer IDs faster than `factHalfLife` could still grow without
limit. `worldEntityCapacity = 64` caps total storage at 768 facts
however large the network gets, evicting the subject this agent holds
the least total confidence about. The agent itself is never a
candidate — self-anchored facts are what every query and both inference
rules start from, so dropping them would blind the graph to protect its
memory bound. The same hole existed in `CorrelationTracker`'s cumulative
counts and is closed the same way by `correlationEntityCapacity = 32`,
which evicts the *quietest* entity, since that is by construction the
one contributing the least evidence.

**3. A peer declared dead kept a Confidence-1.0 "reachable" fact for
roughly three minutes.** `checkNeighborLiveness` detects staleness long
before `factHalfLife` erodes a direct observation below the forget
threshold. `WorldModel.Forget` now withdraws the direct reachability
claim the moment a peer is declared unreachable. Under open-world
construction this is *not* asserting the peer is unreachable — removing
a fact returns the agent to "I don't know," which is exactly right,
since the socket-level evidence that justified 1.0 has expired.
Deliberately narrow: facts other peers *gossiped* about the dead one are
left alone, because a peer this agent can no longer reach may still be
perfectly reachable from somewhere else, and deleting those claims would
be this agent overstating what its own silence proves.

**4. The `Advise` snippet in the design would have panicked.** It reads
`nb, _ := a.Neighbors.Get(...)` and immediately dereferences `nb` — but
`Get` returns `nil, false` for a peer no heartbeat ever arrived from,
which is precisely the case the graph tiers exist to handle. The
implemented ladder skips cues 1-2 when there is no `Neighbor` entry (and
when `Neighbors` itself is nil), and falls through to the graph. It also
guards `a.World == nil`, so an agent that never opted in returns
`unknown` rather than crashing.

One further note, not a gap but a documented consequence: a peer pinned
at `minTrust` (0.05) sits exactly at `factForgetThreshold`, so `Decay`
drops its trust fact before `SyncTrust` re-asserts it. The graph reports
"nothing known about trust in this peer" rather than "trusted 0.05" —
under open-world reading, the more honest of the two.

## What was proposed and rejected

Two alternative designs came up while scoping this milestone and are
recorded here rather than silently dropped:

- **The Pressure-Gradient Flow Algorithm** (epoch-bitmask dedup +
  hydraulic backpressure + piggyback discovery) — rejected. Its
  discovery mechanism is a strict downgrade from Milestone 3's existing
  full-address-book gossip; its loop-prevention bitmask has a real
  collision problem at this project's actual message rate (64 buckets,
  birthday-bound collisions around 9-10 distinct messages per epoch,
  against a network already sending a heartbeat *and* a gossip batch
  every few hundred milliseconds); and its backpressure valve has no
  corresponding queue to regulate in an architecture where `Send` is
  fire-and-forget UDP on independent timers. It also isn't a
  world-model mechanism at all — Objective 3/5 territory, not
  Objective 10.
- **A shared pheromone board** — rejected outright. Any
  environment-mediated signal that isn't read off traffic already
  flowing for another reason (the way `CorrelationTracker` reads
  `Status` timing) requires a place to write it, and a place every
  agent can read from is a central store by another name — exactly
  what the README rules out.

## Phase 2 (bridge, not core Milestone 8): the `Advisory` ladder

`pattern.go`'s `PatternLibrary.Match` — an ordered list of predicates,
first match wins, the order itself justified as a design decision — is
already a fast-and-frugal tree in everything but name. `Advisory` is
the same shape, applied to "how much attention does this neighbor
deserve" instead of "what shape is this signal". Cues are ordered by
**cost**, cheapest first, and the ladder stops at the first one that
resolves:

| cue | source | cost | outcome |
|-----|--------|------|---------|
| 1 | `Affordances.Has(Alerted)` | one bit, no graph | `escalate` |
| 2 | `!Affordances.Has(Trusted)` | one bit, no graph | `verify` |
| 3 | `Query(self, RelSameSegment)` | one bounded query | `watch` |
| 4 | `Query(self, RelReachableVia)` | one bounded query | `ignore` |
| — | nothing matched | — | `unknown` |

Cue 3 precedes cue 4 because it is the more specific claim: everything
correlated with this agent is also, in practice, reachable by it, so
checking reachability first would let the weaker cue steal every peer
the stronger one should have claimed — the same reasoning that puts
`Plateau` last in `DefaultPatternLibrary`.

The terminal `unknown` is a real answer, not a failure. "I have no
evidence about this entity" is exactly what an agent should report when
it has none.

Every branch returns a `(Recommendation, Explanation)` pair; nothing
here mutates `DangerScore` or `Status`
(`TestAdvisoryNeverMutatesAgentState`). That restraint is deliberate —
`PictureInterval` was purely observational for an entire milestone
before anything acted on `NetworkPicture`, and `Advisory` gets the same
grace period. It's included here because it's the first real *consumer*
of the graph — without it, Phase 1 would have the same "write-only" gap
`NetworkPicture` had before Milestone 5 Extended named it — but it is
explicitly not claimed as Objective 10 work. It's a bridge toward
Objective 11 (Planning), and should be judged against that milestone's
bar, not this one's.

`AdviseAll` covers direct neighbors *plus* anything the graph reached
that no heartbeat ever arrived from. That second group is the payoff of
the whole milestone: a peer discovered purely through gossip and
transitive inference gets an advisory, which is exactly the question the
affordance tier structurally could not answer.

## Observability

`WorldModel.Summary` and `AdvisorySummary` are appended to
`NetworkPicture`, rather than given a reporting channel of their own —
`NetworkPicture` is already this codebase's one "what does this agent
currently believe" surface, and two places to look for one answer would
be worse than a longer single one. Output is omitted entirely for an
agent that never called `WithWorldModel`, so Milestone 1-7 output is
byte-for-byte unchanged.

A live three-node run (`-world -picture-interval 4s`) produces:

```
[node-a] NETWORK PICTURE
  own memory: 3 event(s) remembered, most recent: RECOVERY (danger=0.700, 3.2s ago)
  node-c: 10 event(s) heard, most recent=RECOVERY (danger=0.500, hops=0) | node-c: trust=0.298 (18 agree / 21 disagree, ...)
  node-b: 10 event(s) heard, most recent=RECOVERY (danger=0.500, hops=1) | node-b: trust=0.164 (22 agree / 17 disagree, ...)
  WORLD MODEL (node-a): 10 fact(s)
    reachable_via:
      node-a --> node-c (conf=1.00, observed, hops=0, confirmed 0s ago)
      node-a --> node-b (conf=1.00, observed, hops=0, confirmed 0s ago)
      node-c --> node-b (conf=0.85, gossiped, hops=0, confirmed 0s ago)
      node-b --> node-c (conf=0.85, gossiped, hops=0, confirmed 0s ago)
    trusts:
      node-a --> node-c (conf=0.29, observed, hops=0, confirmed 0s ago)
      node-a --> node-b (conf=0.20, observed, hops=0, confirmed 0s ago)
    same_segment:
      node-b --> node-c (conf=1.00, inferred, hops=0, confirmed 0s ago)
      node-c --> node-b (conf=1.00, inferred, hops=0, confirmed 0s ago)
  advisories:
    node-b -> verify: node-b trust below cooperation threshold
    node-c -> verify: node-c trust below cooperation threshold
```

All three relations populate from real traffic, with provenance intact
and no bytes added to the wire format.

## What this does NOT do

- **No belief fusion.** Agents never reconcile disagreeing
  `WorldModel`s, vote, or converge on a shared graph — the same
  principle `NetworkPicture` already established for events, applied
  here to relationships.
- **No causal inference.** `SameSegment`, never `CausedBy` — see
  decision 3.
- **No unbounded traversal.** Two hops, full stop — see decision 5.
- **No action, planning, or goal generation.** `Advisory` recommends
  and explains; it does not decide or act. That remains Objective 11.
- **No verification of gossiped claims.** A malicious peer can still
  gossip a false `KnownPeers` entry, and `SourceGossiped`'s lower merge
  priority narrows but does not close that gap — the same honestly-named
  trust gap Milestones 3 and 6 already flagged and left for the
  README's "malicious node" experiment.

## Running it

```bash
cd anw/src
go build ./...
go test ./internal/agent/ -v -run "TestWorldModel|TestFact|TestCorrelation|TestInfer|TestAdvisory|TestAffordance"
go test ./...   # full suite, confirms Milestones 1-7 unmodified
```

A live three-node network with the graph enabled:

```bash
./agent -id node-a -listen 127.0.0.1:9101 -peers 127.0.0.1:9102 -events -world -picture-interval 4s &
./agent -id node-b -listen 127.0.0.1:9102 -peers 127.0.0.1:9103 -events -world -picture-interval 4s &
./agent -id node-c -listen 127.0.0.1:9103                       -events -world -picture-interval 4s &
```

## Suggested next step

PLAN_2.md's Milestone 9 is next: a planning engine proper (Objective
11 — goal generation, action selection, replanning). `Advisory` is
deliberately positioned as the smallest possible seed of that: it
already reads the graph and produces an explainable recommendation, at
the cost of never being allowed to act on it. The open question
Milestone 9 inherits is the one this document ducked on purpose — once
a recommendation exists, what does an agent do with it, and does acting
on it change what Objective 4's cooperation already handles, or does it
need its own decision path entirely?
