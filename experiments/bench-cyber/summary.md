# ANW Zero-Shot Cyber Dataset Benchmark (UNSW-NB15 & NSL-KDD with FlowTranslator)

- **Setup:** 8 UDP nodes, 200 flows/node (`tick=15ms`, `heartbeat=30ms`, warmup=40 ticks, burst=ticks 60..140 on nodes 0..2).
- **Translator:** Unsupervised per-feature robust z-score (median/MAD calibrated on ticks 0..29, top-5 feature mean), zero labels.

## Scenario: `unsw_burst`

| Arm | TPR (Watch+) | FPR (Watch+) | F1 (Watch+) | TPR (Alert) | FPR (Alert) | F1 (Alert) | M11 Traces |
|---|---|---|---|---|---|---|---|
| `m5` | 0.667 | 0.073 | 0.672 | 0.171 | 0.000 | 0.292 | 0 |
| `m10` | 0.554 | 0.004 | 0.706 | 0.000 | 0.000 | 0.000 | 0 |
| `m10sh` | 0.604 | 0.012 | 0.730 | 0.000 | 0.000 | 0.000 | 0 |
| `m11` | 0.621 | 0.012 | 0.743 | 0.000 | 0.000 | 0.000 | 56 |

## Scenario: `unsw_interleaved`

| Arm | TPR (Watch+) | FPR (Watch+) | F1 (Watch+) | TPR (Alert) | FPR (Alert) | F1 (Alert) | M11 Traces |
|---|---|---|---|---|---|---|---|
| `m5` | 0.667 | 0.132 | 0.453 | 0.025 | 0.000 | 0.049 | 0 |
| `m10` | 0.350 | 0.027 | 0.433 | 0.000 | 0.000 | 0.000 | 0 |
| `m10sh` | 0.467 | 0.044 | 0.491 | 0.000 | 0.000 | 0.000 | 0 |
| `m11` | 0.475 | 0.044 | 0.498 | 0.000 | 0.000 | 0.000 | 56 |

## Scenario: `nsl_burst`

| Arm | TPR (Watch+) | FPR (Watch+) | F1 (Watch+) | TPR (Alert) | FPR (Alert) | F1 (Alert) | M11 Traces |
|---|---|---|---|---|---|---|---|
| `m5` | 0.767 | 0.013 | 0.842 | 0.000 | 0.000 | 0.000 | 0 |
| `m10` | 0.183 | 0.000 | 0.310 | 0.000 | 0.000 | 0.000 | 0 |
| `m10sh` | 0.113 | 0.000 | 0.202 | 0.000 | 0.000 | 0.000 | 0 |
| `m11` | 0.133 | 0.000 | 0.235 | 0.000 | 0.000 | 0.000 | 58 |

