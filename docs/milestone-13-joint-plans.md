# Milestone 13: Collaborative planning

`WithCouncil(size)`, `internal/agent/jointplan.go`

Agents that see the same problem merge their ideas into one plan, vote, and run it through the task
board. Steps can depend on each other, exclude each other (`Choice`) or share a `Resource`. An agent can
veto steps aimed at itself.

**Safety.** A plan needs a majority. An agent may change its vote only when its earlier choice provably
cannot win any more. So two different plans can never both be agreed, whatever is lost or delayed.
Votes are saved before they are sent, and finished plans cannot be reopened.

## Results (`simbench -suite plans`, 7 agents, 3 conflicting ideas, 10 seeds)

| | Each acts alone | Council |
|---|---|---|
| Contradictory actions taken | 100% of runs | **0%** |
| Agreement, no loss / 40% loss | none | 1.5 s / 1.6 s |
| Agreement through a 21 s split | none | 20 s, once a majority reconnects |

`TestVotingIsSafeUnderAdversarialDelivery` runs 4000 random schedules (3922 reached agreement) without
two plans being agreed. Three deliberately broken versions of the voting rule were all caught by it.

## Limits

- The network size must be configured. If agents disagree on it, the guarantee is lost.
- A minority cannot agree on anything. That is the price of safety.
- `Council.Faulty` exists for agents that vote twice, but was not benchmarked.
