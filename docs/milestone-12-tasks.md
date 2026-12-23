# Milestone 12: Distributed task allocation

`WithTasks(caps, rate, executor)`, `internal/agent/task.go`

Every agent holds a copy of one task board and gossips changes. Copies merge by a fixed total order,
so they converge whatever order messages arrive in. There is no dispatcher.

- **Claiming.** The agent that expects to finish soonest claims a task. Others leave it alone for a
  few heartbeats, then step in if it is still open. An agent holds at most two tasks.
- **Failure.** A claim is a lease renewed by heartbeats. When the claimant goes silent the task reopens.
- **Duty roster.** Two agents per uncertain peer do the checking, chosen by hashing, instead of all.

## Results (`simbench -suite tasks`, 10 agents, 60 tasks, 10 seeds)

| | Keep where it arrived | Random agent | Task board |
|---|---|---|---|
| Steady: time to finish all | 100 s | 51 s | **25 s** |
| Steady: fairness (1 = even) | 0.25 | 0.75 | **0.93** |
| 3 of 10 crash: finished | 72% | 85% | **100%** |
| 28 s network split: done twice | 0% | 0% | 44% |

Duty roster (4 seeds): with 32 agents, peers that get checked rise from 38% to 100%, and agents out of
budget fall from 71% to 1%. With 8 agents it checks slightly fewer (84% against 100%).

## Limits

During a network split both halves do the same work, because neither can know the other is alive. Tasks
must be safe to run twice, or go through a joint plan (M13).
