# simbench: org

Virtual-time simulation of the production agents, 10 seeds, mean ± sample SD. `n` is shown when a metric was undefined for some seeds.

## loss00

| metric | sentinels4 | workers | adaptive |
|---|---|---|---|
| `first_leader_s` | 2.600 ± 0.105 | 2.600 ± 0.105 | 2.600 ± 0.105 |
| `leader_changes_per_node` | 1.117 ± 0.189 | 1.117 ± 0.189 | 1.117 ± 0.189 |
| `one_leader_frac` | 1.000 ± 0.001 | 1.000 ± 0.001 | 1.000 ± 0.001 |
| `watching_when_idle_frac` | 0.333 ± 0.000 | 0.000 ± 0.000 | 1.000 ± 0.000 |

## loss20

| metric | sentinels4 | workers | adaptive |
|---|---|---|---|
| `first_leader_s` | 2.740 ± 0.070 | 2.740 ± 0.070 | 2.740 ± 0.070 |
| `leader_changes_per_node` | 1.233 ± 0.314 | 1.233 ± 0.314 | 1.233 ± 0.314 |
| `one_leader_frac` | 0.999 ± 0.002 | 0.999 ± 0.002 | 0.999 ± 0.002 |
| `watching_when_idle_frac` | 0.333 ± 0.000 | 0.000 ± 0.000 | 1.000 ± 0.000 |

## crash

| metric | sentinels4 | workers | adaptive |
|---|---|---|---|
| `first_leader_s` | 2.600 ± 0.105 | 2.600 ± 0.105 | 2.600 ± 0.105 |
| `leader_changes_per_node` | 3.975 ± 0.794 | 3.975 ± 0.794 | 3.975 ± 0.794 |
| `new_leader_s` | 1.300 ± 0.067 | 1.300 ± 0.067 | 1.300 ± 0.067 |
| `one_leader_frac` | 1.000 ± 0.000 | 1.000 ± 0.000 | 1.000 ± 0.000 |
| `watching_when_idle_frac` | 0.333 ± 0.000 | 0.000 ± 0.000 | 1.000 ± 0.000 |

## burst

| metric | sentinels4 | workers | adaptive |
|---|---|---|---|
| `burst_makespan_s` | 25.840 ± 0.084 | 13.300 ± 0.183 | 13.370 ± 0.125 |
| `first_leader_s` | 2.600 ± 0.105 | 2.600 ± 0.105 | 2.600 ± 0.105 |
| `leader_changes_per_node` | 1.150 ± 0.238 | 1.150 ± 0.238 | 1.150 ± 0.238 |
| `one_leader_frac` | 1.000 ± 0.001 | 1.000 ± 0.001 | 1.000 ± 0.001 |
| `watching_when_idle_frac` | 0.333 ± 0.000 | 0.000 ± 0.000 | 1.000 ± 0.000 |
