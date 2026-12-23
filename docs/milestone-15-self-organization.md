# Milestone 15: Self organization

`WithOrganization()`, `internal/agent/org.go`

- **Communities.** Agents adopt the smallest root ID reachable over good links. A root that stops
  counting up is forgotten, so communities split and rejoin with the network.
- **Leaders.** Each agent votes for the member it rates best from its own experience. A leader has no
  authority: it goes first at proposing plans, and everything works without one.
- **Roles.** Agents become workers when unclaimed work piles up and return to watching when it clears.

## Results (`simbench -suite org`, 12 agents, 10 seeds)

| | |
|---|---|
| First leader | 2.6 s |
| New leader after the leader dies | 1.3 s |
| Time with exactly one agreed leader, 20% loss | 99.9% |

| Burst of 72 tasks, 4 agents lost | Fixed roles | Always workers | Adaptive |
|---|---|---|---|
| Time to finish | 25.8 s | 13.3 s | 13.4 s |
| Agents watching when idle | 33% | 0% | 100% |

The fixed-role arm loses half its workers in this test, so it is a hard case for fixed roles.
