# Milestone 11 — Explainability (Objective 13: Bitplane Traces, Decision Trees, Autoimmunity Audit)

## Scope and architectural fit

Milestone 11 answers Objective 13 ("Why was a decision made? Can another agent understand it? Can a human inspect it?") using a dual representation that preserves ANW's zero-ML rule and Milestone 9's Decision 7 (organs remain non-volatile). Opt-in via `Agent.WithExplainability()` ([explain.go](file:///D:/Downloads/projects/Autonomous-Neighbourhood-Watch-ANW-/anw/src/internal/agent/explain.go)).

## Core mechanisms

1. **Chronological bitplane trace slices (`ProjectBitplane`, `DecisionTrace`):**
   - Each tick projects the pipeline state (`SelfStatus`, `EventType`, `LocalUncertainty` quartile, subject `AffordanceFlags`, `Goal`, `Action`, `FirstHand`, `Probation`, `Quarantined`, `Autoimmune`, `SelfOutlier`, `Silent`/`Dead` buckets, raw/effective `Advisory`, `Throttled`) into a compact `uint64` bitplane slice.
   - Each committed non-`ActNone` decision accumulates up to `traceSliceLen = 8` chronological slices over its lifecycle and supports O(N) Hamming matching (`bits.OnesCount64`) within `traceMatchRadius = 4`.
2. **PDV-SSE-style conflict masking & bounded learnable preference (`Explainer.ResolveOutcome`, `ActionBias`):**
   - When Milestone 10 resolves a `PendingVerdict`, `ResolveOutcome` evaluates the environmental effect (`OutcomePositive`, `OutcomeNegative`, `OutcomeNeutral`) against `Verdict` and `ClusterHealth.Autoimmune()`.
   - If a resolved trace for the same `Action` within `traceMatchRadius` produced the opposite outcome, both are marked `TraceConflict` and excluded from updates and matching.
   - Non-conflicting outcomes adjust a bounded nuclear bias `ActionBias(a)` in `[-0.25, +0.25]` (`biasStep = 0.05`) without touching `State.Baseline`, `TrustTable`, or thresholds.
3. **Human decision tree traversal logs (`FormatDecisionTree`):**
   - Deterministic ASCII tree rendering `Goal → Advisory (raw → effective) → Peer (ReputationTrace, PeerU, Liveness, Probation) → Gates (FirstHand, Throttled, Quarantined, LocalU/W) → Action (withheld, bias) → Bitplane + NearestMatch`.
4. **Autoimmunity peer audit (`Agent.AutoimmunityAudit`):**
   - Completes Milestone 10's inherited task: lists every tracked peer with its exact `agree / disagree` counts, epistemic `Uncertainty`, liveness state, and probation status, appended to `NetworkPicture()`.

## Verification

- `go vet ./...` and `go test ./... -count=1` pass (`ok anw/internal/agent 16.881s`), including 6 new tests in [explain_test.go](file:///D:/Downloads/projects/Autonomous-Neighbourhood-Watch-ANW-/anw/src/internal/agent/explain_test.go).
