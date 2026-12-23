# Milestone 14: Collective learning

`WithLessons(share)`, `internal/agent/lessons.go`

Agents remember the coarse shape of how events began and whether they turned out serious or harmless,
and share those counts. Readings, baselines and trust stay local.

A lesson from others needs two peers behind it, and can only raise an agent to WATCHING. It can never
raise ALERT and never calm anyone down, so a bad peer cannot teach the network to ignore an attack.

## Results (`simbench -suite lessons`, 12 seeds): mostly negative

F1 on a second wave of attacks, after other agents lived through a first wave:

| | No lessons | Own only | Shared |
|---|---|---|---|
| Synthetic | 0.584 | 0.615 | 0.634 |
| NSL-KDD | 0.712 | 0.714 | 0.713 |
| UNSW-NB15 | 0.087 | 0.087 | 0.088 |

- Learning from its own events helps an agent on synthetic data (better in 11 of 12 seeds).
- **Sharing adds nothing proven.** The synthetic gain appears in only 6 of 12 seeds, and on real
  datasets there is no gain.
- No false ALERTs were added.

The mechanism is safe but is not yet useful on real traffic. A likely reason is that four coarse
features of one signal carry too little to recognise an attack by. Richer sensing should come first.
