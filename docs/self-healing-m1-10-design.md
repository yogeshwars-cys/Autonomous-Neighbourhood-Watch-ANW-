# Self-Healing Layer for Milestones 1–10

## Scope and architectural mapping

This layer integrates the parts of `Autonomous_DTN_Self_Healing_Architecture.md` that fit within ANW's existing Milestones 1–10 without breaking any milestone invariant. Everything is opt-in via `Agent.WithSelfHealing()` ([selfheal.go](file:///D:/Downloads/projects/Autonomous-Neighbourhood-Watch-ANW-/anw/src/internal/agent/selfheal.go)); when nil, every code path runs the legacy M1–M10 logic unchanged.

| Architecture section | ANW milestone | What was built |
|---|---|---|
| §6 Sense (observational ambiguity, missing ≠ adverse) | M4 (liveness) & tree need `n4` | Tiered liveness (`Alive → Silent → Dead`) with per-peer EWMA adaptive stale windows (`staleFor`, `deadAfter`). Silent clears `RelReachableVia` in `WorldModel` as expired evidence without declaring death. |
| §7.1 / §7.2 Judge (local uncertainty, influence without authority) | M5 (cooperation) | `State.localUncertainty()` from sample sparsity + robust dispersion (`1.4826 * MAD / |med|`), mapping to `effectiveLocalWeight` in `[LocalWeightMin, LocalWeightMax]`. Added `TrustTable.Uncertainty(id)`. |
| §10 Re-admit (returning ≠ recovered) | M4 recovery & M5 trust | Peers returning from `Dead` enter probation (`probationWeight = 0.25`, `Trust` capped at `initialTrust` in `planInputs` and `refreshAffordances` without mutating `TrustTable`) until `probationHeartbeats` on-time heartbeats and `probationAgreements` consensus agreements. |

## Constants and rationale

| Constant | Value | Rationale |
|---|---|---|
| `uncertaintyWindow` | `20` | Recent sample window matching `State.History` scale; 20 samples give a stable median/MAD without lagging far behind. |
| `uncertaintyCVRef` | `0.3` | Normalizes robust coefficient of variation (`1.4826*MAD/|med|`) into `[0, 1]`. |
| `LocalWeightMin` | `0.4` | Influence without authority (§7.2): even at maximum local uncertainty, peers never exceed 60% combined weight. |
| `LocalWeightMax` | `0.8` | At zero local uncertainty, local observation dominates (80%) while still leaving 20% for peer context. |
| `gapEWMAAlpha` | `0.2` | Smooths inter-heartbeat gaps (`<= 2*staleFor`) into `meanGap` without overreacting to single jittered packets. |
| `minGapSamples` | `3` | Requires 3 valid gaps before adapting `staleFor` away from `StaleThreshold`. |
| `silentGapFactor` | `3` | Allows 3× a peer's normal cadence before marking it `Silent`, clamped below by `StaleThreshold`. |
| `maxSilentFactor` | `10` | Caps `staleFor <= 10 * StaleThreshold` so an arbitrarily slow peer cannot keep stale beliefs alive forever. |
| `deadFactor` | `5` | `deadAfter = 5 * staleFor`: distinguishes brief dozes/silence from sustained outages. |
| `probationHeartbeats` | `5` | Minimum consecutive on-time heartbeats required after returning from `Dead`. |
| `probationAgreements` | `3` | Minimum new consensus agreements (`TrustTable.Agreements`) required before re-admission. |
| `probationWeight` | `0.25` | Scales a probationary peer's cooperation weight by 0.25× until re-admitted. |
| `peerUncertaintyK` | `10` | Prior pseudo-count for per-peer epistemic uncertainty `k / (k + agreements + disagreements)`. |

## Deferred to later milestones

- **Repair (§9):** Milestone 9 actions deliberately adjust only the agent's own posture and never act on the monitored system. Deferred to **M17 / Objective 19** (Autonomous Infrastructure).
- **Individual audit consumer for `ActObserveCloser` (§7.3):** Consuming `Planner.attention` to alter sampling/thresholds conflicts with Milestone 9 Decision 7 (planner never writes thresholds). Deferred to **M11+** once an audit-safe consumer exists.
- **Resource scheduling for Adapt (§8):** Utility-based job/buffer scheduling is **M12 / Objective 14** (Distributed task allocation).
- **Integrity and resource sensing (§6):** No attestation or resource-telemetry source exists in M1–10; deferred to **M16 / M17**.
- **Learning from past cases:** **M14 / Objective 16** (Collective learning).
- **Adversarial & cryptographic guarantees (SDKD-DTN):** **M16** (Adversarial resilience) and **M17** (Real-world deployment).

## Benchmark method

Implemented in [cmd/bench/main.go](file:///D:/Downloads/projects/Autonomous-Neighbourhood-Watch-ANW-/anw/src/cmd/bench/main.go):
- **Topology & cadence:** 8 nodes over real local UDP (`127.0.0.1:0`), `tick=100ms`, `heartbeat=200ms` (base `StaleThreshold=1.2s`), `duration=90s`, warmup = first 20% excluded from metrics, 3 seeds per scenario.
- **Arms:** `m5` (M1–5), `m7` (+ adaptive thresholds, semantic events, 50-tick learning, memory suppression), `m10` (+ world model, planner, reflection), `m10sh` (`m10` + `WithSelfHealing()`).
- **Scenarios:** `calm`, `cluster` (+8 offset on nodes 0–2 over `[0.4D, 0.7D)`), `liar` (node 7 sends `ALERT / 0.9`), `liveness` (node 7 drops 3.6s doze, node 6 drops 12s outage, node 5 sends every 8th heartbeat = 1.6s cadence), `noisy` (odd nodes `sd=3`, even `sd=1`, +8 on nodes 0,2 over `[0.4D, 0.7D)`), `partition` (4+4 split over `[0.3D, 0.6D)`).
- Runs use wall-clock UDP timers, so results are seed-reproducible in distribution rather than bit-identical. Full tables are in [summary.md](file:///D:/Downloads/projects/Autonomous-Neighbourhood-Watch-ANW-/experiments/bench-m10/summary.md) and [raw.jsonl](file:///D:/Downloads/projects/Autonomous-Neighbourhood-Watch-ANW-/experiments/bench-m10/raw.jsonl).

## Headline results and regressions

- **Liveness (`liveness`):** `slow_live_frac` rose from `0.5507` (`m10`) to `0.8779` (`m10sh`, **+0.3272**); `slow_flaps` dropped from `230.67` to `9.33` (**-221.33**, ~96% reduction); `doze_dead` dropped from `7.00` to `0.00` (**-7.00**); returning outage nodes completed probation in `readmit_s = 1.46s ± 0.25s`.
- **Uncertainty weighting (`noisy`):** Calm nodes (`sd=1`) averaged `u = 0.3172` (`w = 0.6731`), while noisy nodes (`sd=3`) averaged `u = 0.8812` (`w = 0.4475`); `fp_alert_frac` dropped from `0.0004` to `0.0000`.
- **Partition recovery (`partition`):** `reconverge_s` improved from `24.42s` (`m10`) to `15.13s` (`m10sh`, **-9.28s**).
- **Honest regressions & findings:**
  - `autoimmune_nodes` increased slightly in `m10sh` vs `m10` in `calm` (`0.00 → 0.33`), `liveness` (`0.33 → 0.67`), `noisy` (`2.33 → 3.33`), and `partition` (`0.33 → 0.67`), while dropping in `cluster` (`0.33 → 0.00`).
  - `false_death_events` in `liveness` jumped from `12.00` (`m5`) to `74.33` (`m10`) and `75.33` (`m10sh`) because `ActThrottleGossip` skips heartbeats, causing healthy peers to cross `StaleThreshold`.
  - In `cluster` and `noisy`, `borne_out = 0` and `falsified = 0` (`AbstentionRate = 1.0000`) in both `m10` and `m10sh`: `State.Baseline`'s EMA absorbs the `+8` step offset within ~10 ticks (`tp_alert_frac ≈ 0.001`), so no cluster of peers stays in `StatusAlert` long enough to trigger `AdviseEscalate` / `BorneOut`.

## Open questions handed to Milestone 11 (Explainability)

1. Surface `LivenessState` (`ALIVE`/`SILENT`/`DEAD`), probation status, `LocalUncertainty`, and `EffectiveLocalWeight` in `NetworkPicture` and agent explanations.
2. Explain why `ActThrottleGossip` induces `SILENT`/`DEAD` transitions on healthy peers and how M11 should distinguish self-throttling from peer failure.
3. Explain why `State.Baseline` EMA absorption suppresses sustained step anomalies (relevant to integrating a retrospective change-point organ such as `vtrend` in M11+).
