# simbench: tasks

Virtual-time simulation of the production agents, 10 seeds, mean ± sample SD. `n` is shown when a metric was undefined for some seeds.

## steady

| metric | self | random | board |
|---|---|---|---|
| `done_frac` | 1.000 ± 0.000 | 1.000 ± 0.000 | 1.000 ± 0.000 |
| `duplicate_frac` | 0.000 ± 0.000 | 0.000 ± 0.000 | 0.000 ± 0.000 |
| `fairness_jain` | 0.254 ± 0.018 | 0.745 ± 0.050 | 0.930 ± 0.035 |
| `latency_median_s` | 23.914 ± 1.883 | 7.503 ± 1.263 | 6.098 ± 0.638 |
| `latency_p95_s` | 81.447 ± 11.770 | 32.666 ± 8.701 | 13.934 ± 2.176 |
| `makespan_s` | 100.170 ± 12.213 | 51.420 ± 10.846 | 25.330 ± 2.267 |

## crash

| metric | self | random | board |
|---|---|---|---|
| `done_frac` | 0.723 ± 0.048 | 0.848 ± 0.054 | 1.000 ± 0.000 |
| `duplicate_frac` | 0.000 ± 0.000 | 0.003 ± 0.007 | 0.003 ± 0.007 |
| `latency_median_s` | 18.253 ± 1.793 | 6.255 ± 0.995 | 6.099 ± 0.638 |
| `latency_p95_s` | 42.838 ± 8.046 | 29.200 ± 11.611 | 15.757 ± 0.969 |
| `makespan_s` | — | — | 26.340 ± 1.891 |

## partition

| metric | self | random | board |
|---|---|---|---|
| `done_frac` | 1.000 ± 0.000 | 1.000 ± 0.000 | 1.000 ± 0.000 |
| `duplicate_frac` | 0.000 ± 0.000 | 0.000 ± 0.000 | 0.443 ± 0.061 |
| `latency_median_s` | 23.914 ± 1.883 | 7.503 ± 1.263 | 6.462 ± 0.775 |
| `latency_p95_s` | 81.447 ± 11.770 | 32.666 ± 8.701 | 21.471 ± 2.251 |
| `makespan_s` | 100.170 ± 12.213 | 51.420 ± 10.846 | 35.180 ± 3.378 |
