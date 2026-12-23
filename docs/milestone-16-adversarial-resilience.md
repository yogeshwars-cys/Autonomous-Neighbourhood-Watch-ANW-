# Milestone 16: Adversarial resilience

`WithGuard(identity, roster)`, `internal/agent/security.go`

- **Signed heartbeats** (ed25519). An ID belongs to the first key seen with it, or to the roster's key.
- **Replay protection.** A sender's timestamps must increase.
- **Newcomers share one voice.** Unproven peers together weigh as much as one, and cannot vote.
- **Own evidence stands.** An agent whose sensor holds at alert grade raises ALERT whatever peers say.
- **Hoarding.** Claims that never finish are taken back, and the claimant loses its say after two.

## Results (`simbench -suite attack`, 8 agents, 5 seeds)

| Attack | Measure | No guard | Guard | Guard + roster |
|---|---|---|---|---|
| Impersonation | innocent node quarantined | 73% | 0% | 0% |
| Replayed alarms | recovered node still blamed | 68% | 0% | 0% |
| 24 fake nodes crying alarm | honest nodes falsely watching | 57% | 2% | 0% |
| 24 fake nodes claiming calm | real anomaly alerted | 37% | 100% | 100% |
| Task hoarding | tasks finished | 50% | 100% | 100% |
| None | real anomaly alerted | 66% | 100% | 100% |

## Limits

- Without a roster, a patient attacker can build up many trusted identities, or take an ID before its
  owner first speaks. Use a roster for anything that matters.
- A trusted node that is taken over was **not** tested. It can still lie within its own weight.
- Heartbeats are signed, not encrypted. Flooding the network port is not addressed.
