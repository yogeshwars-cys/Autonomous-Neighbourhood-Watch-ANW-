# Milestone 17: Real-world deployment

`cmd/anwd`, `internal/deploy`

`anwd` runs one agent as a service. It reads real CPU, memory and disk use (Windows and Linux), probes
real services over HTTP or TCP, and with its peers agrees on and carries out repairs.

## What happens when a service goes down

1. Each node notices for itself (3 failed probes).
2. The leader proposes confirm, repair, verify. **A node votes only if it also sees the outage.**
3. With a majority, one node confirms again, one with a repair command runs it, one checks the result.

## Setup

Make a key on each machine (`anwd -key node1.key` prints the public half), then:

```json
{
  "id": "node1",
  "listen": "0.0.0.0:9001",
  "peers": ["192.168.1.11:9001", "192.168.1.12:9001"],
  "key_file": "node1.key",
  "state_file": "node1.json",
  "roster": {"node1": "<public key>", "node2": "<public key>", "node3": "<public key>"},
  "host": ["cpu", "mem", "disk:/"],
  "assets": [{"id": "web", "probe": "http://192.168.1.20/", "repair": ["systemctl", "restart", "web"]}],
  "upkeep": [{"metric": "disk:/", "limit": 90, "within": "72h"}],
  "allow_commands": false,
  "status": "127.0.0.1:9100"
}
```

`anwd -config node1.json -check` checks it; without `-check` it runs. List the same assets on every node,
and `repair` only where the command can run. The command must return (start services in the background).

## Safety

- Commands come only from the local file. Peers can ask for "repair web", never say how.
- `allow_commands` is off by default: a dry run logs what would have run. It requires a roster.
- Three repairs an hour per asset, then it is left to a person.
- The status page is read-only and answers on this machine only.
- Votes, trust and keys survive a restart.

## Tested on one PC

Four `anwd` processes and a real web server process, with other programs loading the CPU:

| Event | Result |
|---|---|
| Web server killed | answering again in 6 s, restarted exactly once |
| Leader killed | new leader in 2.4 s |
| Web server killed again, leader still gone | repaired once, in 8 to 55 s depending on when the next attempt is due |
| Killed node restarted | full member again in 15 s |
| Only 2 of 4 nodes left | no repair, as intended: there is no majority |

An earlier run found a design flaw: nodes shared their CPU readings and took different loads for
dishonesty, so trust collapsed and a restarted node was not readmitted within 60 s. Nodes now share only
readings of assets they can all see.

## Limits

- **Not yet run on separate machines.** That needs real hardware and a real network.
- The Linux code compiles but has only been run on Windows.
- After one repair, the next attempt on the same asset waits for the next minute.
- An asset that only one node can reach will not get a majority, so it will not be repaired.
- Upkeep forecasts were tested on generated data, not on a disk filling up.
