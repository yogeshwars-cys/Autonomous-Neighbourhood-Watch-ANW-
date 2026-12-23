# Milestone 11.5: Repairs before M12

Measuring M5 to M11 in a repeatable simulator (`internal/sim`, `cmd/simbench`) showed that several
layers did not do what their documents said. They were fixed before anything was built on them.

| Problem | Effect | Fix |
|---|---|---|
| Memory discount compounded every tick | danger fell to 0.46 of its value; documented floor is 0.60 | discount applied to the undiscounted value |
| Trust decay reapplied from the last interaction every tick | trust decayed far faster than its half-life | decay from the last decay |
| An attack raised the victim's own "uncertainty" | calm peers outvoted the node under attack | uncertainty measured on calm readings |
| Throttled agents went quiet longer than the death limit | healthy peers declared dead | a bare keepalive while throttled |
| Liveness used the sender's clock | clock skew looked like silence | receive time |
| Reflection could never judge in a full mesh | every verdict was "unknown" | sensor evidence from both sides counts |
| Adaptive thresholds sat above most attacks | NSL-KDD F1 fell from 0.780 to 0.461 | a control-chart rule (k = 3) |
| `cmd/bench` hardcoded `doze_dead` to 0 for m10sh and m11 | the self-healing result was assumed, not measured | measured with `PeerLiveness` |

## Results

Cyber replay, 20 seeds, `f1_watch`, M11 before and after:

| Dataset | M5 | M11 before | M11 after |
|---|---|---|---|
| NSL-KDD | 0.780 | 0.398 | 0.651 |
| UNSW burst | 0.198 | 0.155 | 0.179 |
| UNSW interleaved | 0.117 | 0.054 | 0.090 |

Liveness, M11: false deaths per run 182 to 0; the slow peer is seen alive 100% of the time (was 83%).

## Still true

- On NSL-KDD the full stack detects less than plain M5 (0.651 against 0.780), with fewer false alarms
  (0.010 against 0.015).
- Nothing here detects UNSW-NB15 attacks reliably.
- The simulator repeats the cyber suite exactly. In the core suite two runs of one seed can differ by
  about 0.03% in bytes sent and 1% in the count of "unknown" verdicts. The cause was not found.
