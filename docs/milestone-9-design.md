# Milestone 9 — Planning (Objective 11: Goal Generation, Action Selection, Replanning)

## Scope and numbering

PLAN_2.md's Objective 11 asks four questions: how are goals generated,
how are actions selected, how should plans change during execution, and
what does replanning look like. This milestone answers them for a single
agent reasoning locally. It does **not** answer them for a group —
collective planning is Objective 15 / Milestone 13, and reaching for it
here would repeat exactly the mistake `Advisory` avoided by staying
observational for a full milestone.

Milestone 8 named this handoff explicitly:

> once a recommendation exists, what does an agent do with it, and does
> acting on it change what Objective 4's cooperation already handles, or
> does it need its own decision path entirely?

**Answer: its own decision path entirely.** Cooperation (Objective 4)
answers *what do I believe* and returns a scalar. Planning answers *what
do I do* and returns a bounded, expiring, self-directed commitment.
Folding the second into the first would make `DangerScore` simultaneously
a belief and a control signal, which means every action an agent takes
silently edits the evidence that justified it. That feedback path is the
single easiest way to make a distributed system unreproducible, and the
one-way pipeline below exists to forbid it structurally rather than by
convention.

## The cognition pipeline, and the invariant that holds it together

```
sensor → State/decision → cooperation → WorldModel → Advisory → Planner → Action
         (Obj 1-2)        (Obj 4)       (Obj 10)     (M8 P2)    (Obj 11)
```

**No layer writes downward.** The planner reads `Advisory`, `Neighbors`,
`TrustTable` and `WorldModel`; it mutates none of them.

This is enforced **structurally, not by convention**: `Planner.Plan`
takes a `planInputs` *value*, not the `*Agent`. The planner holds no
pointer to `State`, `WorldModel`, `TrustTable` or `NeighborList` and
physically cannot write to any of them. `TestPlanNeverMutatesWorldModelOrAdvisory`
still asserts it from the outside, but the type signature is the real
guarantee — a future edit cannot quietly break what it cannot reach.

The planner produces **intent**; the agent (`plan_action.go`) applies it.

## Decentralization invariants

These are the load-bearing constraints. Every design decision below is
downstream of them, and each has a named test.

1. **An agent plans only for itself.** `Plan.Executor` is forced to self
   in `commitLocked`, the single place a `Plan` is ever constructed, so
   the invariant holds by construction rather than by every call site
   remembering.
2. **Peer-directed actions are requests, never commands.** A recipient
   may ignore any request, and ignoring is not a fault, not a trust
   penalty, and not an error path. There is deliberately no timeout, no
   retry counter, and no code path that penalizes silence.
3. **No plan requires global state, quorum, or consensus to be valid.**
4. **Two agents may adopt different plans for the same situation, and
   that is correct.** Inherits Milestone 8's no-belief-fusion principle.
5. **A partitioned agent still plans.** Partition lowers confidence and
   narrows the action set; it never blocks planning. Degrade, never stall.
6. **Second-hand claims alone cannot trigger an irreversible action.**

## Core design decisions

### 1. Goals are standing dispositions, not synthesized objectives

They aren't generated, they're *declared* — a small closed set, each a
predicate over local state, each with a fixed priority. Declaration order
**is** priority order.

| Goal | Predicate | Priority |
|---|---|---|
| `GoalStaySound` | own `Status` is not ALERT, **and** no trusted, first-hand-confirmed neighbour is in trouble | 1 (highest) |
| `GoalResolveUncertainty` | no entity sits at `AdviseVerify`/`AdviseUnknown` | 2 |
| `GoalPreserveEvidence` | every abnormal event has an episodic record | 3 |
| `GoalConserveBandwidth` | outbound rate under budget | 4 (lowest) |

The second clause of `GoalStaySound` is not in the original spec; it
closes a hole a live run exposed. See "gaps closed" below.

Rejected: dynamic goal synthesis and any STRIPS/PDDL-shaped planner.
Both need a model of *what actions do to the world*, and this agent has
no such model — it has a knowledge graph of relationships, not an effect
model.

### 2. Actions are local, reversible, and expiring — ordered cheapest first

| Action | Effect | Cost | Reversible | Touches peers |
|---|---|---|---|---|
| `ActNone` | explicit no-op, still recorded | 0 | — | no |
| `ActRecordEvidence` | snapshot advisory + reasoning to episodic memory | 1 | yes | no |
| `ActObserveCloser` | raise own attention counter | 2 | yes (expires) | no |
| `ActRequestCorroboration` | ask peers for their view of an entity | 3 | yes | request only |
| `ActWithholdTrust` | locally exclude a peer's signal from cooperation | 4 | yes (expires) | local only |
| `ActThrottleGossip` | reduce own outbound heartbeat rate | 5 | yes (expires) | self-limiting |
| `ActEscalate` | mark for operator attention | 6 | **no** | no |

**Everything expires.** **Everything except `ActEscalate` is reversible.**

Nothing in this table acts on the monitored system. Actions adjust the
agent's own posture, never the world it watches — that boundary is what
keeps this a research substrate rather than an unreviewed control system.

### 2b. The ladder is a PROGRESSION, not a fixed choice

This property is not in the original spec and is the most important
thing implementation added.

A cheapest-first, first-match-wins ladder taken naively means the
cheapest applicable rung wins *forever* and every rung above it is
unreachable. `ActEscalate` in particular would be dead code — which
would silently void decisions 3 and 4 by making the thing they gate
impossible to reach.

What prevents it: **every rung that has been taken makes itself
inapplicable for `Action.RetryCooldown()`** — its own effect duration
plus a suppression window. So an unresolved situation *walks up* the
ladder over successive ticks: record what I know → watch harder → ask a
peer → quarantine → and only at the top, having exhausted every cheap
reversible option, escalate.

That is what the cost ordering was actually for: not "always do the
cheapest thing" but **"never reach for an expensive thing while a cheap
one is still untried."** An agent reaches the irreversible rung only by
outlasting every reversible one.

The rule is one line (`Duration() + retrySuppression`) because the first
implementation used three separate ad-hoc cooldowns and got the
arithmetic wrong — see "gaps closed".

### 3. Trust gating: re-checking what the Advisory ladder deliberately skipped

`Advise` returns `AdviseEscalate` on cue 1 (`Alerted`) *before* cue 2
ever consults `Trusted`. Correct for a recommendation; insufficient the
moment a planner acts on it. A peer that never earned trust can assert
ALERT in a heartbeat and, unless something re-checks, drive the action
layer of every agent that hears it. The cost asymmetry is the problem:
one forged UDP packet against an unbounded action response.

So the planner re-gates:

- `AdviseEscalate` from a peer **below** `CooperationThreshold` is
  downgraded to `AdviseVerify`, and the downgrade is **recorded in the
  plan's `Explanation`** so the demotion is visible rather than silent.
- `AdviseEscalate` from a trusted peer proceeds to decision 4's gate.

This is not a defect being fixed in Milestone 8. It is precisely the gate
Milestone 8 declined to build, on the stated grounds that building it
there would be "Milestone 9's work done badly and early."

### 4. First-hand evidence is required for irreversible action

`ActEscalate` requires at least one **locally-observed** corroborating
signal. Exactly three things count:

1. This agent's own `Status`.
2. This agent's own active `Event`.
3. A `SourceObserved` fact in its own `WorldModel` — meaning a heartbeat
   physically arrived over the real socket — **and** that peer currently
   carrying the `Alerted` affordance bit. Reachability alone is not
   evidence of trouble.

What deliberately does not count: a `SourceGossiped` fact, a
`SourceInferred` fact (including transitive reachability — a conclusion
this agent derived rather than witnessed), and any `Corroboration` reply,
however confidently the sender claims first-hand grounds.

This closes, at the action boundary, the path Milestones 3, 6 and 8 each
honestly flagged and left open. **The trust gap stays open; its blast
radius does not.**

### 5. Replanning: dwell time, not per-tick reconsideration

Reconsidering from scratch every tick is the obvious answer and the wrong
one: danger scores decay slowly and hover near `watchThreshold`, so an
ungated planner would flip commitments on noise and produce churn that
looks like activity and accomplishes nothing.

A plan is abandoned only on **expiry**, **precondition falsification**
(the motivating goal is satisfied, or the entity is gone), or **strict
escalation** (a strictly higher-priority goal becomes unsatisfied). Equal
priority does not preempt — ties keep the incumbent, or a planner with
two equally-urgent subjects would oscillate between them forever.

Otherwise the plan holds for `minDwellTicks`. Same reasoning
`StaleThreshold` already uses to avoid declaring a peer dead on one late
packet.

### 6. An action budget, because attention is the thing under attack

Without a budget, an adversary who can cheaply generate advisories
converts them into unbounded action churn. Rotating identities make it
worse: each fresh identity arrives with no trust history to hold against
it.

A bounded number of non-`ActNone` actions per rolling window, spent
cheapest-first, with `ActEscalate` drawing from a **separate and much
smaller** allowance. When exhausted the planner returns `ActNone` *with
an explanation naming the exhaustion*, so a saturated agent is visibly
saturated rather than quietly inert.

Two subtleties implementation had to get right:

- **Continuing** the same action across a dwell boundary is not a new
  commitment and is not charged again — otherwise a stable, correct plan
  would bankrupt the agent just by remaining correct.
- **`ActNone` is always free.** A saturated agent must still be able to
  commit "do nothing," or budget exhaustion would leave subjects with no
  plan at all — exactly the silent inertness the budget exists to
  prevent.

The budget makes the attacker's cost scale with the defender's, instead
of the defender's scaling with the attacker's.

### 7. Threshold ownership: the planner never writes thresholds

Objective 7's `AdaptiveThresholds` owns watch/alert via
`State.effectiveThresholds()`. A planner that also wrote thresholds would
mean two subsystems mutating one variable on different schedules for
different reasons — unreproducible by construction.

So `ActObserveCloser` expresses "pay closer attention" through its **own**
bounded attention counter, never by writing `WatchThreshold`/`AlertThreshold`.

The same rule applies to trust: `ActWithholdTrust` maintains a *separate,
expiring quarantine set* consulted at cooperation time, and does not
reach into `TrustTable`. It suppresses a peer's **influence** without
rewriting this agent's stated **opinion** of it. Trust reinforcement
stays the sole author of trust.

### 8. One pass per tick, never a fixed point

A single ordered ladder walk: highest unsatisfied goal → first matching
action whose gates pass → commit. Directly inherits Milestone 8's
decision 5; the reasoning transfers without modification.

## Tuning constants, and what each is anchored to

Every duration is anchored to a constant that already existed, because an
unexplained number is one nobody can defend later.

| Constant | Value | Anchored to |
|---|---|---|
| `minDwellTicks` | `sustainedTicks` (4) | If a situation hasn't persisted long enough to be called SUSTAINED, a plan about it hasn't been standing long enough to revise |
| `quarantineDuration` | `reputationHalfLife` (30s) | A peer stays quarantined about as long as an unreinforced trust score takes to relax halfway to neutral — one clock, not two |
| `planBudgetWindow` | `reputationHalfLife` (30s) | Reuses the same rolling window rather than introducing a third timescale |
| `retrySuppression` | `throttleDuration` (10s) | One "short suppression" timescale, reused |
| `observeCloserDuration` | 4s | ~2× the sustained window at the default tick |
| `throttleDuration` | 10s | Deliberately the shortest lasting effect — going quiet is what most risks looking dead to peers |
| `escalationDuration` | 60s | Longest; an operator needs a realistic window to notice |
| `planBudgetActions` | 8 | Above what a healthy agent spends (most ticks are `ActNone`), so it binds under flood and is invisible otherwise |
| `planEscalateBudget` | 1 | An agent that already told the operator does not make it more true by repeating |
| `outboundBudgetPerWindow` | 120 | ~30 sends/window at the 1s default heartbeat; 120 leaves room for the demo's 300ms cadence while catching a runaway |

## Gaps found during implementation, and how they were closed

Seven things the design as written did not fully account for. Recorded here
rather than silently patched.

**1. `SourceDirect` does not exist.** Decision 4 referenced it; the actual
Milestone 8 enum is `SourceObserved / SourceInferred / SourceGossiped`.
Implemented against `SourceObserved`.

**2. `Plan.Reason` vs `Plan.Explanation`.** The spec used both names for
the same field. Settled on `Explanation`, mirroring `Advisory.Explanation`
exactly — a reader moving between the two layers should not have to learn
a second word for the same idea.

**3. `ActRequestCorroboration` had no wire specification.** The spec named
the action but never the protocol. Implemented as two `omitempty`
piggyback fields on `Heartbeat`, paying the tradeoff `KnownPeers` named in
Milestone 3 for a fourth time. Replies are **conclusion-only** (the
responder's own advisory verdict), matching the boundary Milestone 2 drew
for `Status`/`DangerScore`. A responder never discloses its opinion **of
the asker, to the asker** — that would turn corroboration into a
reputation-disclosure channel, and `TrustTable` has been explicitly
private since Milestone 5.

**4. Almost every tuning constant was a placeholder.** All are now named,
anchored to an existing constant, and tabulated above.

**5. A cheapest-first ladder makes the top rungs unreachable.** With a
naive first-match-wins walk, `ActRecordEvidence` won every tick and
`ActEscalate` was dead code — which would have made the two gates
guarding it vacuous. Closed by `Action.RetryCooldown()`; see decision 2b.
The first attempt used three separate ad-hoc cooldowns and still stalled
at `ActObserveCloser`, whose effect window and retry window were the same
length, so it re-fired the instant it lapsed. **This was caught by a
positive-control test (`TestFirstHandEvidenceReachesEscalation`), not by
inspection** — which is the argument for writing positive controls
alongside negative ones: the two "cannot escalate" tests would both have
passed against a build where escalation was simply impossible.

**6. The goal set had a hole big enough to void the milestone.** A
trusted neighbour, confirmed in trouble by this agent's own observation,
satisfied *no goal at all*: `AdviseEscalate` is neither "verify" nor
"unknown" so `GoalResolveUncertainty` ignored it, and `GoalStaySound`
read only `SelfStatus` so it ignored it too. The planner returned
`ActNone` for precisely the situation a neighbourhood watch exists to
notice, and `ActEscalate` was reachable only when the agent was *also* in
trouble itself. Closed by widening `GoalStaySound` to include a trusted,
first-hand-confirmed neighbour — deliberately requiring the *same two
conditions the escalation gates already impose*, so it widens what the
agent will consider without widening what it may ultimately do.

**7. The budget for "resolve uncertainty" was being spent on the one
action that resolves nothing.** Found by running a ~30-node network and
reading every decision it made — not by any test, and not visible at the
4-node scale the demo script uses.

`GoalResolveUncertainty` originally permitted both `ActObserveCloser`
and `ActRequestCorroboration`. Both apply to a `verify` subject, and
because the ladder is cost-ordered, the cheaper `ObserveCloser` won
essentially every tie. Across 481 logged decisions, *every* one was
either `observe_closer` (on a `verify` subject) or
`request_corroboration` (on an `unknown` one) — corroboration fired for
a `verify` subject exactly **once**, in the rare gap where
`ObserveCloser` happened to still be on cooldown.

That is the wrong allocation for two reasons that hold regardless of
implementation state:

- **There is no "closer" to observe.** A direct peer already sends this
  agent every heartbeat it produces. Attention cannot extract
  information the protocol never carried.
- **Trust does not move faster for being watched.** Uncertainty about a
  peer here *is* uncertainty about trustworthiness (advisory cue 2 fires
  on trust below `CooperationThreshold`), and trust moves through
  `TrustTable.Reinforce` on every cooperation tick, entirely
  independently of any attention set.

Closed by removing `ActObserveCloser` from `GoalResolveUncertainty`'s
permitted set. It stays what it actually is — a **self-directed
vigilance** posture under `GoalStaySound`, where "I am in trouble, pay
more attention" is coherent. Resolving uncertainty about someone *else*
means asking (`ActRequestCorroboration`), or declining to listen
(`ActWithholdTrust`) when they are alerting without having earned trust.

Verified on a fresh 20-node run: 320 corroboration requests and **zero**
budget spent on attention, with 6,384 replies filed across the network,
and the action budget still binding as designed.

This is a general hazard of cost-ordered ladders worth stating plainly:
**cheapest-first and most-useful-first are not the same ordering, and
the ladder blindly follows cost.** `goalPermits` is the only place that
can express "this rung is cheap but cannot help here," which makes it
load-bearing in a way the original design did not treat it as being.

## Observed behavior, stated honestly

A live four-node run (`scripts/run-planner-demo.sh`) produces real
commitments, a working bidirectional corroboration exchange, and visible
budget exhaustion:

```
  --- node-1 ---
    node-2 -> observe_closer (expires 3s): goal=resolve_uncertainty, advisory=verify
    node-3 -> observe_closer (expires 4s): goal=resolve_uncertainty, advisory=verify
    node-4 -> none: BUDGET EXHAUSTED (8/8 actions this window), wanted observe_closer
  --- node-3 ---
    node-4 -> request_corroboration (expires 4s): goal=resolve_uncertainty, advisory=verify
```

**`ActEscalate` does not fire in these runs, and that is a finding worth
recording rather than a demo to tune.** Two independent properties shut
both gates:

- Nothing broadcasts `Status=ALERT` unless its danger crosses
  `alertThreshold` (0.70), which the synthetic sensor plus cooperative
  blending plus familiarity suppression rarely reach. No ALERT means no
  `Alerted` affordance bit, which means `Advise` never returns `escalate`
  at all.
- Milestone 5's trust dynamics are asymmetric (`trustLoss > trustGain`)
  and, in a noisy network where peers constantly disagree, drive nearly
  every peer to the trust floor (observed: 0.05–0.11 against a
  `CooperationThreshold` of 0.55). Decision 3's re-gate then downgrades
  any escalate that did occur.

Whether that is admirable caution — an irreversible action *should* be
hard to reach — or an over-tight coupling between two milestones'
constants is a genuine open question. It is closely related to the
quarantine/trust-asymmetry risk below, and both point at the same place:
`trustLoss`'s asymmetry penalizes *disagreement*, not *being wrong*.

`TestFirstHandEvidenceReachesEscalation` proves escalation is reachable
when both gates genuinely pass, so the negative tests are not vacuous.

## Property tests

| Test | Asserts |
|---|---|
| `TestPlannerIsFullyOptional` | zero-value agent behaves exactly as M1–M8 |
| `TestPlanNeverNamesAnotherExecutor` | invariant 1 |
| `TestPeerActionsAreRequestsNotCommands` | invariant 2; ignoring costs the ignorer nothing |
| `TestPlanNeverMutatesWorldModelOrAdvisory` | one-way pipeline |
| `TestPartitionedAgentStillPlans` | invariant 5 |
| `TestTwoAgentsMayPlanDifferently` | invariant 4 — divergence is not a failure |
| `TestEveryPlanExpires` / `TestExpiredPlanRevertsToNone` | no plan outlives `ExpiresAt` |
| `TestUntrustedAlertCannotEscalate` | decision 3 |
| `TestTrustDowngradeIsRecordedNotSilent` | decision 3, visibly |
| `TestGossipAloneCannotEscalate` | decision 4 / invariant 6 |
| `TestReceivedCorroborationCannotSatisfyFirstHand` | decision 4, against the new wire path |
| `TestFirstHandEvidenceReachesEscalation` | **positive control** — the gated action is reachable |
| `TestLadderProgressesRatherThanRepeating` | decision 2b |
| `TestEveryRealActionHasARetryCooldownExceedingItsEffect` | decision 2b, structurally |
| `TestDwellTimePreventsPerTickThrash` | decision 5 |
| `TestEqualPriorityDoesNotPreempt` / `TestStrictEscalationPreempts` | decision 5, both directions |
| `TestActionBudgetBoundsChurnUnderFloods` | decision 6, incl. rotating identities |
| `TestEscalationHasItsOwnScarcerBudget` | decision 6, the separate allowance |
| `TestBudgetExhaustionIsExplained` | a saturated agent says so |
| `TestActNoneIsAlwaysFree` | a saturated agent can still choose to do nothing |
| `TestPlannerNeverWritesThresholds` | decision 7 |
| `TestWithholdTrustDoesNotEditTrustTable` | decision 7, trust ownership |
| `TestQuarantineExcludesPeerFromCooperation` | ...and the action actually does something |
| `TestPlanningIsOnePassNotAFixedPoint` | decision 8 |
| `TestPlanExplanationNeverEmpty` | explainability |
| `TestActNoneIsLoggedAsAPlan` | inaction is auditable |
| `TestConfirmedTroubleNextDoorRaisesAGoal` | gap 6 closed |
| `TestUncertaintyIsResolvedByAskingNotWatching` | gap 7 closed |
| `TestObserveCloserRemainsAvailableForSelfVigilance` | gap 7's fix did not over-narrow |
| `TestEveryGoalPermitsAtLeastOneApplicableAction` | no goal can be unsatisfiable-but-unactionable |
| `TestUnconfirmedTroubleNextDoorDoesNotRaiseStaySound` | gap 6's fix is not a backdoor |
| `TestPlannerStaysBoundedUnderSustainedLoad` | every planner-owned set stays bounded |

## Known issue, pre-existing and out of scope

`go test -race ./...` fails on **Milestone 4's** tests
(`TestNodeFailureDetection`, `TestCommunicationFailureDetection`,
`TestAutomaticRecovery`). `NeighborList` has no mutex, and those tests
read `IsAlive` from the test goroutine while `Run` writes via `Update`.

**Verified pre-existing on `origin/main` before any Milestone 9 change.**
Milestone 9 adds no new concurrency — the planner has its own mutex, and
every agent-side field it touches is accessed only from the `Run`
goroutine. All Milestone 8 and 9 tests pass under `-race`.

Fixing it means adding an `RWMutex` to `NeighborList`, which is Milestone
2 code touched by every milestone since; left alone rather than folded
silently into this one.

## What this does NOT do

- **No collective planning.** Objective 15.
- **No learned policy.** Every branch is a written rule with a stated reason.
- **No effect model.** The agent does not simulate what its actions will do.
- **No action against the monitored system.** Posture only.
- **No optimality claim.** Deterministic and explainable, not optimal.
- **Still no verification of gossiped claims.** The standing gap from
  Milestones 3, 6 and 8 remains open. Decision 4 bounds what it can
  cause; it does not close it.
- **Attention is recorded but not yet consumed.** `ActObserveCloser`
  maintains a real, queryable, expiring set — but nothing downstream
  reads it, because every available way to make it change sampling today
  would mean writing a threshold, which decision 7 forbids. This is the
  same grace period `Advisory` got: observational first, consumed once
  there is a consumer that does not violate ownership.

## Open risks

- **Action/observation feedback.** `ActObserveCloser` is inert today, so
  this risk is latent rather than active — but the moment it gains a
  consumer, changing sampling changes the shape the detector sees, which
  can change the advisory that triggered it. The pipeline invariant
  forbids *writes* downward but cannot forbid this indirect loop.
- **Quarantine compounding an existing trust asymmetry.**
  `ActWithholdTrust` layers on a mechanism that already reduces trust on
  *disagreement* — which penalizes a peer for dissenting, not only for
  being wrong. A correct-but-dissenting peer could be both distrusted and
  quarantined for reporting something true that nobody else saw yet. The
  observed trust collapse (above) is this risk showing up in practice,
  and it is the sharpest question to hand to Objective 12.
- **Dwell time versus genuinely brief events.** Hysteresis suppresses
  thrash and, by the same mechanism, slows response to short-lived
  events. `minDwellTicks` is the dial; it is a documented constant, and
  it should be measured rather than guessed.

## Running it

```bash
cd anw/src
go build ./...
go test ./internal/agent/ -v -run "TestPlan|TestGoal|TestAction|TestPlanner"
go test ./...   # full suite, confirms Milestones 1-8 unmodified
```

The visual demo:

```bash
./scripts/run-planner-demo.sh 4 45
```

A live network by hand:

```bash
./agent -id node-a -listen 127.0.0.1:9101 -peers 127.0.0.1:9102 -events -world -plan -picture-interval 3s &
./agent -id node-b -listen 127.0.0.1:9102 -peers 127.0.0.1:9103 -events -world -plan -picture-interval 3s &
./agent -id node-c -listen 127.0.0.1:9103                       -events -world -plan -picture-interval 3s &
```

## Suggested next step

Milestone 10 (Objective 12 — Reflection). `ActRecordEvidence` exists
mainly so reflection has something honest to read. The question this
milestone hands over is the one it cannot answer about itself: **once an
agent has acted, how does it tell a plan that worked from a plan that
merely preceded a good outcome?**

It also hands over a sharper, more concrete question than expected: the
observed trust collapse means `trustLoss`'s asymmetry is currently strong
enough to make the network's most-gated action unreachable. Reflection is
the milestone that should decide whether that is caution or malfunction.
