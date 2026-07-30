# Milestone 10 — Reflection (Objective 12: Self-Evaluation, Failure Analysis, Trust After Experience)

## Scope and numbering

PLAN_2.md's Objective 12 asks three questions — *what defines success,
how should failures be analysed, how should trust evolve after
experience* — and names three deliverables: self evaluation, experience
summaries, behaviour improvement.

This milestone delivers the first two and **deliberately withholds the
third.** Reflection computes verdicts, logs them, and changes nothing.
That is the precedent this codebase has set twice and been right about
twice (`Advisory` stayed observational for a full milestone;
`PictureInterval` is documented as observability, not behaviour) — and
the reason is sharper here than either: **a system that starts learning
from a broken measurement does not notice the measurement is broken. It
gets very good at being wrong.**

Milestone 9 handed over two questions, both answered below, and neither
answered by making the agent smarter. They are answered by making it
**honest about what it does not know.**

## The prerequisite nobody had: what "success" actually is

There is no oracle. The sensor is synthetic. In live runs nobody
reaches ALERT. `ActEscalate` has never fired outside a test fixture.
Nothing anywhere says *that was a real anomaly*.

Every reflection mechanism worth building assumes a reward signal
already exists. Building the mechanisms before the signal does not
stall — it **confidently converges on noise.** So the first artifact of
this milestone is not a learner. It is a predicate whose default answer
is "I don't know."

### `Verdict` — three-valued, `Unknown` by default

```
VerdictUnknown    — neither substantiated nor contradicted  ← the zero value, the common case
VerdictBorneOut   — independently substantiated under the echo guards
VerdictFalsified  — actively contradicted by first-hand observation
```

`VerdictUnknown` is the **honest majority outcome**, and deliberately
the zero value, so a bug falls into "I don't know" rather than into a
confident wrong answer. It inherits directly from `WorldModel`'s
open-world stance: absence of evidence means unknown, never false.

**`AbstentionRate` is a first-class reported metric, not a diagnostic.**
A reflection system whose abstention rate is near zero is lying. A LOW
rate is evidence the substantiation gates are too loose and are reading
echo — not evidence that reflection is working well. This metric earned
its keep immediately; see gap 3 below.

## The two metrics that must never merge

| | **Prediction accuracy** | **Action efficacy** |
|---|---|---|
| Question | Was the concern justified? | Did acting on it change anything? |
| Subject | the *belief* | the *plan* |
| Evidence | independent substantiation | contrast: fired vs eligible-and-withheld |

Why the split is load-bearing rather than tidy: `ActObserveCloser` **is
currently a no-op** — nothing consumes the attention set. If a suspicion
is confirmed after an `ObserveCloser` commitment, the identical outcome
would have occurred had the agent done nothing. Merging the metrics
would let the least-effective rung harvest credit for every good outcome
in the network while contributing zero.

So **`ActionEfficacy` for a no-op must come out ≈ 0, and if it does not,
the metric is broken** — not the action vindicated. That is this
milestone's sharpest self-test
(`TestNoOpActionMeasuresNearZeroEfficacy`), and it is paired with a
positive control (`TestEfficacyDetectsAGenuinelyEffectiveAction`,
Δ > 0.3) so a near-zero reading cannot pass merely because the contrast
is blind.

## Core design decisions

### 1. Reflection reads a bounded ledger, not a longer history

What is needed is not *more* memory but a **different kind**: a narrow
ledger of commitments awaiting a verdict, bounded like everything else
here (50 observations, 10 digests per origin, 12 facts per entity, 64
entities, 3 relay hops).

`PendingVerdict` stores the action, the subject, the concern **as it was
at commit time**, the eligible-but-withheld set, and O(1) observation
counters — not a remembered history, so a verdict costs constant storage
however long its window is.

### 2. Corroboration is echo until proven otherwise

`LocalWeight = 0.6` means **40% of every peer's danger score comes from
its peers — including this agent.** Cooperation exists to make belief
spread; that is exactly what disqualifies it as a validator of belief:

```
I alarm → I broadcast → neighbours' cooperative scores rise →
their advisories shift → they "independently confirm" me
```

The more effective the alarm-spreading, the stronger the false
confirmation. Four guards, all locally computed:

**(a) `Verify` is the null hypothesis; only `Escalate` is signal.** Live
runs read `verify` for essentially every peer. A 29-node run was
`verify` or `unknown` on all 481 decisions. The 6-node reflection demo
saw 498 corroboration replies, **335 verify-grade (refused) and 0
escalate-grade**. Counting `verify` would yield ~100% confirmation
independent of reality.

**(b) Timestamp gate.** A reply counts only if the responder's belief
**predates this agent's commitment**. Carried by the new
`Corroboration.Since` field. An unstamped reply is treated as *unusable*
rather than as arbitrarily old — otherwise the guard could be bypassed
by omitting a field.

**(c) `Hops == 0` only.** `maxRelayHops = 3` gives an alarm three hops
to launder itself into apparent third-party news, and `SelectForGossip`
compounds it by preferring high-importance digests — which tracks
danger, so returning digests are preferentially the echoes. Relayed
evidence is context, never substantiation.

**(d) Structural independence, from this agent's own graph.** Two
origins the local `WorldModel` says are linked would plausibly have
heard it from each other — one voice, not two. Never from a responder's
claim about itself, which
`TestReceivedCorroborationCannotSatisfyFirstHand` already forbids.

**Silence remains unresolvable.** Ignoring a request is explicitly not a
fault, so absence of corroboration produces `Unknown`, never
`Falsified`.

### 3. Falsification requires a concern that ASSERTED trouble

Only an assertion can be contradicted. `verify` and `unknown` are
statements of *ignorance*, and a peer behaving calmly does not
contradict uncertainty about whether to trust it — trust moves through
`Reinforce` on agreement over time, and behaving calmly is not the same
as having earned it.

Falsification is therefore gated on `escalate`/`watch` concerns, plus
first-hand observation counters that are precise rather than prose:
`Samples >= minVerdictSamples && AlertedTicks == 0 && StaleTicks == 0`.
A subject absent from the neighbour table contributes **no sample at
all**, so never-having-looked can never masquerade as evidence of calm.

### 4. Efficacy comes from natural experiments, computed **locally**

Counterfactual reasoning needs an effect model this agent does not have,
and a *propagated* counterfactual would be a fabricated claim about a
world nobody observed, entering gossip in the same wire format as
witnessed events.

Instead the network generates real experiments for free: cooldown
jitter, budget exhaustion and dwell constantly deny an agent actions it
wanted.

```
ActionEfficacy(A) = P(BorneOut | A fired) − P(BorneOut | A was eligible and did not fire)
```

**This is strictly one agent's own choices, never a comparison across
agents.** Stated explicitly because the motivating observation invites
the opposite reading: a 29-node run showed one node firing
`RequestCorroboration` where others fired `ObserveCloser` on the same
subject, which *looks* like a cross-agent A/B test and is **not** the
metric. Nothing is compared between agents and no verdict, reward or
endorsement ever crosses the wire — decision 6 would be void the moment
one agent's efficacy depended on another's.

`Plan.Eligible` is what makes the second term computable. Capturing it
required the planner to collect the full eligible set **before** picking
the cheapest, rather than returning on first match — behaviour-preserving
(`TestCapturingEligibleDidNotChangeWhichActionIsChosen`), and it stopped
throwing away the denominator of every efficacy measurement for free.

### 5. Cluster observation is unattributed, and its purpose is autoimmunity

**Attribution is a category error at the mechanism level.**
`ActWithholdTrust` suppresses a peer's influence *on this agent* — trust
is never transmitted. So local withholding **cannot** isolate a subject
from anyone else; network-wide isolation is many agents independently
agreeing, which is corroboration, not efficacy.

**And per-action attribution reinstates the forbidden loop.** Reading
`WorldModel` deltas as per-action reward reinstates the cycle through
the back door: actions → what this agent puts on the wire → peers'
models → what they gossip back → read as "environmental feedback." The
agent measures its own echo and calls it the world — verbatim the
failure `plan.go` was built to forbid.

So cluster metrics are aggregate-only, attributed to nothing:
`StaleFraction`, `TrustVariance`, `TrustBelowInitialFraction`,
`AlertedFraction`, `MeanCooperativeDanger`, `GossipVolume`.

**The autoimmunity indicator is the milestone's actual deliverable.** If
most of the local table has fallen below "undecided" *while first-hand
alarm indicators stay flat*, the distrust has no visible cause. A
neighbourhood cannot be simultaneously untrustworthy and visibly fine.

### 6. Propagate evidence, never reward

**Transmitted reward is transmitted trust, and transmissible trust is
forgeable trust.** A Sybil cluster would mint reputation for its own
members at zero cost — Objective 18's planned attack handed a working
exploit before the experiment is run. Nothing in this milestone puts a
verdict on the wire.

### 7. One pass per window, over expired commitments only

Judged once, after `ExpiresAt`, then out of the ledger. No
re-litigation, no fixed-point iteration — the same single-pass
discipline as `pattern.go`, `advisory.go` and the planner's ladder walk.

## Tuning constants

| Constant | Value | Anchored to |
|---|---|---|
| `verdictWindow` | `escalationDuration` (60s) | The longest-lasting action effect; no commitment outlives the window that judges it |
| `ledgerLimit` | 32 | 8 actions/30s over a 60s window ⇒ 16 live max; 2× headroom |
| `reflectionInterval` | `reputationHalfLife` (30s) | One pass covers exactly one plan-budget window — no fourth timescale |
| `minIndependentOrigins` | 2 | The minimum at which "independent" means anything; 3 is unreachable in the demo topologies |
| `minEfficacySamples` | `planBudgetActions` (8) | Below one budget window per arm, the difference is noise |
| `autoimmunityFraction` | 0.5 | `initialTrust` itself — half the table below "undecided" |
| `minVerdictSamples` | `sustainedTicks` (4) | As many observations as it takes to call a status SUSTAINED rather than a blip |
| `resolvedTallyLimit` | 4 × `ledgerLimit` | Several verdict windows of history, still bounded |

## Gaps found during implementation, and how they were closed

Seven, three of which were found by *running* the system rather than by
inspection.

**1. `SourceDirect` does not exist.** Decision 4 of the spec referenced
it; the actual enum is `SourceObserved / SourceInferred /
SourceGossiped`. Implemented against `SourceObserved`.

**2. `Plan.Reason` vs `Plan.Explanation`.** The spec used both names.
Settled on `Explanation`, mirroring `Advisory.Explanation`.

**3. `VerdictFalsified`'s "stays calm" was not anchored to a field —
and the naive reading was actively wrong.** The spec said a concern is
contradicted when the subject "stays live, on-cadence and calm," without
naming a predicate. Implemented literally, the first live 6-node run
reported **`0 borne out / 15 falsified / 0 unknown — abstention 0.0%`**.

By this milestone's own standard that is a failing reading, and the
abstention metric is precisely what surfaced it. The bug: almost every
concern here reads `verify` ("trust below cooperation threshold"), a
statement of *ignorance*. Counting calm behaviour as disconfirmation
converted "I still don't know" into a confident verdict on every single
commitment. Closed by decision 3 above; after the fix the same run
reports **100% abstention**, which is the honest result.

*This is the strongest available argument for making `AbstentionRate` a
first-class metric: it caught its own measurement being broken.*

**4. Ledger overflow policy was unstated.** A full ledger **rejects the
new commitment** rather than evicting a live one — evicting mid-flight
would discard observation counters already accumulated and silently
convert a nearly-resolved verdict into nothing. Rejections are counted
and **folded into the abstention denominator**, so a saturated ledger
cannot make the honesty check read better than the truth.

**5. Efficacy's local-vs-cross-agent ambiguity.** Resolved explicitly in
favour of strictly local, in both code and comment — see decision 4.

**6. Decision 4's worked example was stale.** It leaned on the 29-node
`ObserveCloser`-vs-`RequestCorroboration` contrast, which the Milestone
9 fix made impossible: `ObserveCloser` no longer competes under
`GoalResolveUncertainty`. The mechanism is unchanged but the comparison
set moved, and the efficacy documentation now says so.

**7. Goal selection read the RAW advisory while the ladder read the
re-gated one — so the planner ignored the most common situation in a
live network.** Found by M10's load test, which recorded **zero**
commitments where there should have been many.

An alerting-but-untrusted peer yields a raw `escalate`.
`GoalResolveUncertainty` only fires on `verify`/`unknown`, so it stayed
satisfied. `GoalStaySound` needs trusted + first-hand, so it stayed
satisfied too. **No goal was unsatisfied → `ActNone`, forever** — for
precisely the peers decision 3 says should be *verified*. The whole
point of the trust re-gate is that an untrusted escalate becomes
something to go and check; reading the raw advisory during goal
selection meant the downgrade could never be reached.

Closed with `planInputs.effectiveAdvisory`, now the single source of
truth for both goal selection and the ladder walk. After the fix the
same scenario produces 8 commitments per tick where it previously
produced none.

## Observed behaviour

`scripts/run-reflection-demo.sh` runs the network **twice** — once with
`-reflect`, once without — and compares, because "changes no behaviour"
is a claim worth testing rather than asserting.

A 6-node, 140s run:

```
prediction:  0 borne out / 0 falsified / 15 unknown  (abstention 100.0%)
efficacy:    request_corroboration  n/a  (insufficient samples: 15 fired / 0 withheld, need 8 each)
cluster:     peers=5 stale=0.00 trust_var=0.135 below_initial=0.60 alerted=0.00 mean_danger=0.117
society:     ⚠ AUTOIMMUNITY: 60% of peers below initialTrust while alerted=0%
             and mean cooperative danger=0.117 — distrust without visible cause
```

Three readings worth naming:

- **100% abstention is correct**, not a failure. With no oracle and
  guards this strict, most commitments genuinely cannot be judged.
- **Efficacy reports `n/a`, not `0.00`.** `RequestCorroboration` fired
  15 times with an empty withheld arm (under `GoalResolveUncertainty`
  it is cheapest, and `ActWithholdTrust` needs an *alerting* untrusted
  peer, which a calm network never supplies). "No data" must never be
  displayed as "no effect."
- **The autoimmunity verdict fires**, across most nodes, in most runs.

### The verdict Milestone 9 asked for

> the observed trust collapse means `trustLoss`'s asymmetry is currently
> strong enough to make the network's most-gated action unreachable.
> Reflection is the milestone that should decide whether that is caution
> or malfunction.

**Malfunction.** Agents distrust the majority of their neighbourhood
while `alerted=0.00` and mean cooperative danger sits around 0.1 — an
order of magnitude below `watchThreshold`. `trustLoss`'s asymmetry
penalises **disagreement**, not being wrong, and in a noisy network
peers disagree constantly, so the society turns on its own healthy
members. The substrate has an immune model with **no analogue of
tolerance**, and nothing today damps a false-alarm cascade.

This is now a reading rather than a judgement call — which was the
entire point.

## Known issue, pre-existing and out of scope

**The system is not bit-reproducible across runs.**
`CooperativeDangerScore` sums peer contributions in
`NeighborList.All()` order, which is Go map iteration order, which is
randomised per run. Floating-point addition is not associative, so two
agents fed byte-identical input diverge in the last few ULPs
(~1e-7 after 30 ticks).

Verified pre-existing (Milestone 5) by running two agents that **both**
have reflection disabled — they diverge by the same magnitude.
`TestReflectionChangesNoBehaviour` therefore compares floats with a
1e-6 tolerance: far below any behavioural change reflection could cause,
far above ULP noise.

Fixing it means sorting peers before summing in M5 code touched by every
milestone since; left alone rather than folded silently into this one.
Worth noting for a project that prizes determinism elsewhere
(`sortFacts`, deterministic `Query`, deterministic summaries).

## What this does NOT do

- **No behaviour change. None.** Asserted end-to-end by running the same
  network with and without reflection.
- **No learned action ordering.** The ladder's cost order is a *safety*
  property — reversibility increases downward and `ActEscalate` is
  deliberately hardest to reach. Learned weights could reorder it and
  make escalation cheap, the one outcome nobody wants.
- **No counterfactual reasoning or propagation.**
- **No transmitted reward, endorsement, or reputation.**
- **No exploration or gambling.** Broadcasting a successful gamble would
  drive the whole network to one strategy, destroying the diversity that
  makes a heterogeneous population valuable — biology is emphatic here
  (MHC is polymorphic *across* a population precisely so no single
  pathogen strategy defeats everyone).
- **No belief fusion, no consensus, no voting.**
- **No ML.** Every verdict is a deterministic function of bounded local
  state and arithmetic thresholds.
- **No cross-agent reflection.** Each agent evaluates only its own
  commitments. Collective learning is Objective 16 / Milestone 14.

## Open questions handed forward

1. **Does `ObserveCloser` measure ≈ 0 efficacy in the wild?** Proven in
   fixtures; in live runs its withheld arm has not yet filled, because
   the M9 fix moved its comparison set. Needs a run long enough under
   `GoalStaySound`.
2. **Tolerance.** The autoimmunity indicator now *detects* the cascade
   but nothing damps it. Designing tolerance — the immune analogue this
   substrate lacks — is the sharpest question this milestone hands on.
3. **What consumes attention?** `ObserveCloser` cannot be evaluated
   fairly until it does something, and reflection is what made that
   measurable.
4. **Is `trustLoss` the right lever?** The verdict says the asymmetry
   malfunctions. Whether the fix is a smaller asymmetry, a floor that
   decays upward faster, or a distinction between "disagreed" and "was
   wrong" is Milestone 11's to answer — and it should be answered with
   the measurement now available, not by intuition.

## Running it

```bash
cd anw/src
go build ./...
go test ./internal/agent/ -v -run "TestVerdict|TestReflection|TestEfficacy|TestAutoimmunity|TestLedger"
go test ./...   # full suite, confirms Milestones 1-9 unmodified
```

The visual demo (runs the network twice, with and without reflection):

```bash
./scripts/run-reflection-demo.sh 8 150
```

Live, by hand:

```bash
./agent -id node-a -listen 127.0.0.1:9101 -peers 127.0.0.1:9102 \
        -events -world -plan -reflect -picture-interval 10s &
```

## Suggested next step

Milestone 11 (Objective 13 — Explainability) inherits a concrete task
rather than an abstract one: produce the trace that proves the
autoimmunity verdict, peer by peer, so a human can see *which*
disagreements drove a healthy neighbour below `initialTrust`. The
measurement now exists; what is missing is the audit trail that makes it
actionable — and that is exactly the milestone Objective 13 is for.
