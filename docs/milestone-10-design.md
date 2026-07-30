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

*Read that zero carefully — it does not say what it looks like it says.*
Zero escalate-grade replies is not this guard doing its job; on a calm
network it is a guard that was never offered anything it could accept,
and a guard that only ever refuses has not been tested. See gap 8. The
demo's anomaly arm exists to supply admissible evidence, so that what
survives (b), (c) and (d) survives them on the merits.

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
`AlertedFraction`, `MeanCooperativeDanger`, `GossipVolume`,
`SelfDivergence`.

**The autoimmunity indicator is the milestone's actual deliverable.** If
most of the local table has fallen below "undecided" *while first-hand
alarm indicators stay flat*, the distrust has no visible cause. A
neighbourhood cannot be simultaneously untrustworthy and visibly fine.

#### 5b. `SelfDivergence` — the clause the indicator shipped without

The first version of the predicate read only the neighbourhood, and
therefore could not answer the question it was asked. `Reinforce`
penalises the **gap** between a peer's danger score and this agent's own
blended view, with no idea which side of that gap is correct. So an
agent whose sensor is genuinely noisier than everyone else's disagrees
with *every* peer it has, drives its whole table to `minTrust` within
seconds, and then reports — accurately, on every field the predicate
read — most of the table below `initialTrust` with nothing alerting.

That is indistinguishable from the failure the indicator exists to
catch, and the demo made the ambiguity impossible to miss: **the only
two nodes that ever flagged autoimmunity were the two the script
deliberately makes 12× noisier than their peers**, and every calm node
sat at exactly `2/7 = 0.29` below `initialTrust` — those two noisy
peers, and nobody else. The indicator was reporting the *demo's node
assignment*, one flag per noisy node, and calling it a society-level
finding.

```
SelfDivergence = min(|CooperativeDanger − median(peer danger)| / maxExpectedDangerGap, 1)
SelfOutlier    = SelfDivergenceKnown && SelfDivergence >= reputationCrossover
```

Four things about this are load-bearing:

- **Median, not mean.** The mean is dragged by exactly the noisy
  minority the check exists to distinguish from a noisy *self*, so one
  screaming peer would make an ordinary agent look divergent and
  suppress the very findings the indicator is for.
  (`TestSelfDivergenceIsRobustToASingleScreamingPeer`.)
- **Against `CooperativeDanger`, not the raw `DangerScore`**, because
  `CooperativeDanger` is precisely the quantity `Reinforce` measures
  every peer's gap against. The reading has to describe what actually
  moves trust, not something adjacent to it.
- **Threshold is `reputationCrossover`** — `trustGain/(trustGain+trustLoss)`,
  the exact normalized gap at which `Reinforce`'s delta flips from
  reward to penalty. Any other constant would be a second, unanchored
  notion of "disagreement" in a codebase that already has one.
- **`SelfDivergenceKnown` is separate from the value.** A peer that has
  never broadcast a danger score supplies no comparison, and an
  unmeasured divergence must never satisfy the outlier test — the same
  open-world discipline `VerdictUnknown` and `EfficacyScore.Sufficient`
  already follow. Absence of evidence is unknown, never false.
  (`TestUnmeasurableDivergenceNeverMasqueradesAsAgreement`.)

Costs nothing on the wire: peers already broadcast their danger scores
in every heartbeat, so this compares evidence the agent was *given*
rather than anything it asks for or infers.

**Autoimmunity is distrust without visible cause. A cause this agent can
see in its own divergence is a visible cause.**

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
| self-outlier threshold | `reputationCrossover` (≈0.29) | `trustGain/(trustGain+trustLoss)` — the exact gap at which `Reinforce` flips from reward to penalty, so the reading is anchored to the mechanism that actually spends trust |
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

## Gaps found after implementation, by auditing the demo output

Four more, and the theme running through all of them is the same one
this milestone was built around: **a measurement that cannot move is
not a measurement, and it is easiest to mistake for a good result when
it agrees with what you expected.** The first version of this milestone
reported five readings as vindication. Three of them were forced.

**8. `VerdictBorneOut` was structurally unreachable in every live run,
and 100% abstention was therefore not evidence of anything.**

The milestone's headline reading — 100% abstention — was presented as
the echo guards being appropriately strict. It was not. Trace the
chain:

```
BorneOut  needs  >= 2 mutually-unlinked origins           (minIndependentOrigins)
origins   come from  escalate-grade replies  OR  a subject's own alarm digest
the digest path always keys to ONE origin (the subject itself)
⇒ at least one escalate-grade reply is REQUIRED
escalate  needs  a peer whose Affordances have Alerted    (advisory.go cue 1)
Alerted   needs  StatusAlert                              (danger >= 0.70)
```

No live run ever produced a single `StatusAlert`. The demo's sensor
tops out around **0.38** — `spikeMag` was hardcoded at 8.0 against a
mean of 10.0, and the demo's noisiest node reached a mean cooperative
danger of ~0.28. **Nothing could ever clear 0.70, so no evidence was
ever admissible, so every verdict was `Unknown` by arithmetic rather
than by judgement.** Abstention would have read 100% with the echo
guards deleted entirely. The guards are proven in fixtures and had, in
live runs, never once been reached.

Closed by making `spikeMag` a flag (`-spike-mag`) and giving arm C a
correlated cluster of anomalous nodes. No agent logic changed: the
substrate could always represent an alarm, the demo never generated one.

#### 8b. …and why a louder sensor was not enough — the finding under the gap

The first fix was a single node with its sensor turned up. **It did not
work, and the reason is worth more than the fix.**

Status is driven by the *cooperative* score, not the local one:

```
coop = LocalWeight*local + (1-LocalWeight)*peerSignal
     = 0.6*local + 0.4*peerSignal
```

With calm neighbours (`peerSignal` ≈ 0.1), even a local score pinned at
its **maximum of 1.0** yields `coop = 0.64` — below `alertThreshold`.
**A lone anomalous node cannot reach `StatusAlert` in a calm
neighbourhood, no matter how alarming its own sensor is.** Measured
rather than derived: one node at `-spike-mag 40` sat at
`mean_danger=0.669` and logged WATCHING on 587 ticks against ALERT on
10.

Trust weighting deepens this instead of relieving it. `peerSignal` is
trust-weighted, an alarmed peer disagrees with the calm consensus, so
`trustLoss` drives it toward `minTrust` — and its alarm ends up
weighted 0.05 against its calm neighbours' 0.5. **The mechanism whose
entire purpose is to spread belief systematically down-weights exactly
the peers who are alarmed.**

A *correlated cluster* clears both at once: its members agree with each
other, so they keep each other's trust, and their combined `peerSignal`
carries the blend past the threshold. Three of six nodes reached ALERT
on 219/127/166 ticks and produced **60** escalate-grade replies, against
**8** for the lone-node version.

Two consequences worth carrying forward:

- **This is the real reason `ActEscalate` has never fired outside a
  fixture**, and it was previously attributed entirely to `trustLoss`.
  The trust asymmetry is genuinely a problem — decision 5b and the
  autoimmunity verdict still stand — but there is a second, independent
  ceiling underneath it, and no amount of tuning `trustLoss` would have
  revealed it.
- **A single correct dissenter is structurally silenced.** In this
  architecture an alarm is audible only if several agents raise it
  together. Objective 18's adversarial work should read that twice: it
  is a real Sybil-resistance property and a real single-point-of-failure
  blindness, and it is the *same* property.

**9. Efficacy's withheld arm was empty in every live run, so the no-op
self-test passed vacuously.**

`ActionEfficacy = P(BorneOut | fired) − P(BorneOut | eligible and withheld)`.
With gap 8 in force, `BorneOut` never occurs, so **every** action scores
`0 − 0 = 0`. The `ObserveCloser`-reads-zero self-test — this milestone's
sharpest — was being satisfied by every action reading zero, which
demonstrates nothing about the no-op.

It never got that far in practice anyway: under `GoalResolveUncertainty`
only `ActRequestCorroboration` and `ActWithholdTrust` are permitted, and
`ActWithholdTrust` requires an *alerting* untrusted peer. With no alarms
the eligible set had exactly one member, the chosen one, so the withheld
arm read `0` on every node of every run and no score was ever
`Sufficient`.

Same root cause, same fix: with a real anomaly present,
`ActWithholdTrust` becomes eligible alongside `ActRequestCorroboration`,
loses the cheapest-first tie, and lands in `Plan.Eligible` — which is
exactly the natural experiment decision 4 describes. The mechanism was
right; the demo never supplied it with an input.

**10. The autoimmunity indicator could not tell "my neighbourhood turned
on me" from "I am the outlier."** Closed by `SelfDivergence` —
see decision 5b, which is where the reasoning lives.

**11. The demo's two-arm comparison was unseeded, so the milestone's
central claim was tested far more weakly than it appeared.**

`SyntheticSensor` seeded from `time.Now().UnixNano()`, and the agent had
no seed flag at all. The two arms therefore watched **two different
random worlds**, which is why the script could only claim
order-of-magnitude agreement and why an unexplained 29% gap in
`WATCHING` counts had to be waved through as noise. A control arm that
does not share the treatment arm's input is not a control arm.

Closed with `NewSeededSyntheticSensor` and a `-seed` flag, threaded so
that node *i* in the control arm observes the identical sequence node
*i* observed in the reflect arm. Deliberately a second constructor
rather than a changed signature — every existing caller keeps
clock-seeded behaviour, so no earlier milestone changes.

Also closed alongside these, all cosmetic but all misleading in the same
direction:

- **`abstention 0.0%` was printed on an empty tally**, which reads as
  precisely the failure mode this milestone warns about (reflection
  confidently resolving everything) when it means the opposite. Now
  `abstention n/a — nothing judged yet`.
- **The demo's efficacy section displayed no efficacy data.**
  `grep -A4 "efficacy:" | tail -4` cut off the matched line itself and
  printed the following `cluster:`/`society:` lines plus two unrelated
  log lines. The section that exists to prove the no-op self-test had
  never once shown a score. Now extracted by terminator rather than by
  line count, so multi-row tables survive too.
- **The doc claimed a `1e-6` float tolerance**; the test uses `1e-3`.

## Observed behaviour

`scripts/run-reflection-demo.sh` runs the network **three times** — with
reflection, without it on identical seeds, and with reflection against a
correlated anomaly cluster — because "changes no behaviour" is a claim
worth testing rather than asserting, and because the first two arms
alone cannot tell a strict measurement from an inert one (gaps 8–9).

### Arms A vs B — the central claim, now actually controlled

An 8-node, 150s-per-arm run at seed 20260731:

| | reflect | control |
|---|---|---|
| `will ask peers` | 273 | 269 |
| status CALM | 4339 | 4343 |
| status WATCHING | 454 | 457 |
| status ALERT | 0 | 0 |

The **unseeded** version of this same comparison reported WATCHING at
463 vs 360 — a 29% gap that had to be waved through as sensor luck,
because it genuinely was. With per-node seeds shared across arms the gap
is 0.7%, and what remains is process timing and UDP interleaving rather
than two different worlds. The claim was always true; it is now
*tested*.

### Arm A — the society reading

```
cluster:  peers=7 stale=0.00 trust_var=0.000 below_initial=1.00 alerted=0.00
          mean_danger=0.238 self_divergence=0.51 gossip=60
society:  NOT autoimmunity: 100% of peers below initialTrust, but THIS AGENT
          is the outlier (divergence 0.51 from peer median, penalty threshold
          0.29) — it disagrees with everyone, so trustLoss is working as designed
```

Across the 8 nodes: the six calm nodes read `below_initial=0.29`
(**2/7** — precisely the two noisy peers) with divergence 0.09–0.26, all
under the 0.29 penalty threshold. The two noisy nodes read
`below_initial=1.00` and `0.86` with divergence **0.51** and **0.68**.

**Both of the previously-flagged nodes are now correctly identified as
outliers rather than victims**, and the flags that remain are the ones
where the agent's own view is in step with the neighbourhood it
distrusts. That is the finding the milestone was actually after.

### Readings worth naming

- **High abstention is correct, but only means something when the rate
  can move.** In arm A it cannot: no node reaches ALERT, so nothing is
  admissible, so 100% is forced. Arm C is the control for the control.
- **Efficacy reports `n/a`, not `0.00`** — "no data" must never be
  displayed as "no effect", and with `BorneOut` unreachable a `0.00`
  would have been exactly the false vindication gap 9 describes.
- **The autoimmunity verdict became much rarer, and that is a
  correction to this milestone's headline claim, not a regression.**
  The original text said the verdict "fires across most nodes, in most
  runs." With the self-outlier check in place the same 8-node run
  produced **9 transient autoimmunity readings and 33 self-outlier
  readings**, and at the end of the run **no node** was flagged: six
  read "trust broadly intact", two read "NOT autoimmunity — this agent
  is the outlier". The previously-reported per-node flags were, in
  their entirety, the demo's two deliberately-noisy nodes
  misdiagnosing themselves.

### The verdict Milestone 9 asked for

> the observed trust collapse means `trustLoss`'s asymmetry is currently
> strong enough to make the network's most-gated action unreachable.
> Reflection is the milestone that should decide whether that is caution
> or malfunction.

**Still malfunction — but the evidence is far thinner than this
milestone originally reported, and the honest version is worth more than
the confident one.**

The mechanism is real and unchanged. `trustLoss`'s asymmetry penalises
**disagreement**, not being wrong. In a noisy network peers disagree
constantly, so trust erodes between agents that are both behaving
correctly, and the substrate has an immune model with **no analogue of
tolerance** — nothing damps a false-alarm cascade once it starts. That
much the arithmetic guarantees regardless of any run.

What changed is how much of the observed collapse actually demonstrated
it. The original evidence was "the verdict fires across most nodes, in
most runs." **Those flags were the demo's two deliberately-noisy nodes
diagnosing their own divergence as their neighbourhood's hostility.**
With `SelfDivergence` in place the same run ends with no node flagged
at all, and autoimmunity appears only as **9 transient readings** during
early trust dips on otherwise-in-step agents.

So: the failure mode is genuine, and it is *visible* — but it is
episodic rather than the steady society-wide collapse the milestone
claimed. Whether an episodic version still warrants a tolerance
mechanism is a real question, and a better one than the one this
milestone thought it was answering.

The value here is not the verdict. It is that the verdict can now come
out the other way — which is the only thing that makes it worth
reporting at all, and precisely what the first version could not do.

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
1e-3 tolerance: far below any behavioural change reflection could cause,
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
   fixtures. Its withheld arm is only reachable under `GoalStaySound`,
   which needs this agent itself in ALERT — now producible with
   `-spike-mag`, but the anomaly arm points the alarm at a *peer*, not
   at self. A run that makes the *reflecting* node the anomalous one is
   the missing experiment.
2. **Tolerance.** The autoimmunity indicator now detects the cascade and
   can say whose fault it is; nothing still damps it. Designing
   tolerance — the immune analogue this substrate lacks — remains the
   sharpest question this milestone hands on.
3. **What consumes attention?** `ObserveCloser` cannot be evaluated
   fairly until it does something, and reflection is what made that
   measurable.
4. **Is `trustLoss` the right lever?** The verdict says the asymmetry
   malfunctions. Whether the fix is a smaller asymmetry, a floor that
   decays upward faster, or a distinction between "disagreed" and "was
   wrong" is Milestone 11's to answer — and it should be answered with
   the measurement now available, not by intuition.
5. **`CooperationThreshold` (0.55) sits above `initialTrust` (0.50), so
   every peer is untrusted the moment it is met.** That, not the
   collapse, is why `verify` is the near-universal advisory from tick
   one — a fresh peer needs three net agreements just to reach neutral.
   Whether that gap is deliberate caution or an off-by-one between two
   constants chosen in different milestones is worth settling
   explicitly, because a great deal of this substrate's observed
   behaviour follows from it.
6. **Is a divergent agent's own sensor trustworthy?** `SelfDivergence`
   can now say "you are the outlier," which immediately raises the
   question no layer here can answer: is the outlier broken, or is it
   the only one seeing something real? Nothing in the substrate
   distinguishes those, and — consistent with decision 6 — nothing
   should be allowed to settle it by asking the peers who disagree.
7. **The lone-dissenter ceiling (gap 8b) is the sharpest structural
   question this milestone surfaced, and it is not reflection's to
   fix.** `0.6*local + 0.4*peerSignal` means a single agent cannot reach
   ALERT against a calm neighbourhood even at maximum local danger, and
   trust weighting silences the alarmed peer further. Whether the answer
   is a floor on local authority (an agent's own eyes should be able to
   carry it to ALERT alone), a trust rule that stops penalising alarm
   specifically, or an explicit acceptance that this substrate only
   hears choruses, it is a **cooperation-layer** decision — Objective 4
   territory, with Objective 18's adversarial framing as the reason to
   be careful about it. Reflection's contribution is that the ceiling is
   now measured rather than suspected.

## Running it

```bash
cd anw/src
go build ./...
go test ./internal/agent/ -v -run "TestVerdict|TestReflection|TestEfficacy|TestAutoimmunity|TestLedger|TestSelf|TestSeeded|TestAbstention"
go test ./...   # full suite, confirms Milestones 1-9 unmodified
```

The visual demo (three arms: reflect, an identically-seeded control, and
one with a genuine anomaly):

```bash
./scripts/run-reflection-demo.sh 8 150       # nodes, seconds per arm
./scripts/run-reflection-demo.sh 8 150 99    # a different random world
```

Live, by hand:

```bash
./agent -id node-a -listen 127.0.0.1:9101 -peers 127.0.0.1:9102 \
        -events -world -plan -reflect -picture-interval 10s &
```

To produce an agent whose alarm its peers can actually *see* — which is
what any experiment touching substantiation or efficacy needs — the
sensor has to clear `alertThreshold` (0.70). The default `-spike-mag` of
8 against a mean of 10 peaks around 0.38 and never will:

```bash
./agent -id node-anomaly -spike-prob 0.3 -spike-mag 40 -seed 42 \
        -listen 127.0.0.1:9103 -peers 127.0.0.1:9101 \
        -events -world -plan -reflect -picture-interval 10s &
```

`-seed` makes two runs observe identical sensor streams, which is what
lets a control arm actually control for anything.

## Suggested next step

Milestone 11 (Objective 13 — Explainability) inherits a concrete task
rather than an abstract one: produce the trace that proves the
autoimmunity verdict, peer by peer, so a human can see *which*
disagreements drove a healthy neighbour below `initialTrust`. The
measurement now exists; what is missing is the audit trail that makes it
actionable — and that is exactly the milestone Objective 13 is for.

`SelfDivergence` sharpens that task rather than replacing it. The
indicator can now say *whether* the distrust is the neighbourhood's
fault or this agent's own; it still cannot say **which specific
disagreements** spent the trust, and those are exactly the rows a human
would need to decide whether the outlier is broken or is the only one
paying attention.

One methodological note worth carrying forward, because it cost this
milestone three false positives: **every reading in a demo should be
checked against what it would print if the mechanism it measures were
removed.** 100% abstention, a zero-efficacy no-op, and an autoimmunity
flag all looked like confirmations and were all forced — by an
unreachable threshold, an empty control arm, and a missing self-check
respectively. The abstention rate caught its own bug once (gap 3) and
was itself uninterpretable for a different reason nobody checked. A
metric that cannot move is not evidence, however much it agrees.
