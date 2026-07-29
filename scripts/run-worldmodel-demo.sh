#!/usr/bin/env bash
# run-worldmodel-demo.sh — Milestone 8 visual demo (Objective 10: World Model)
#
# go test only ever proves the WorldModel's RULES are correct in
# isolation (see anw/src/internal/agent/{world,correlation,inference,
# advisory,affordance}_test.go) — like every milestone in this project,
# the test suite is pass/fail assertions, not a visualization. This
# script is the thing that actually SHOWS it working: real agent
# processes, real UDP heartbeats, and the real WorldModel each one
# builds from nothing but the packets that hit its socket.
#
# Deliberately a SPARSE chain (node-1 -> node-2 -> ... -> node-N, no
# wraparound), same reasoning run-network.sh already used for gossip:
# if every node were seeded with every other node, "the graph was
# built from evidence" would be meaningless. Two of the nodes
# (SICK_A, SICK_B) alert far more often than the rest, so the
# correlation tracker has a real co-occurring pair to notice.
#
# What this proves, pulled straight from each node's own log — nothing
# here is asserted, only what the agents themselves reported:
#   1. reachable_via facts populate from real heartbeats (Source=observed)
#      and real KnownPeers gossip (Source=gossiped), per decision 6 of
#      docs/milestone-8-design.md — zero new wire bytes.
#   2. trusts facts mirror each node's own TrustTable, cross-checked
#      against that node's ReputationTrace line for the same peer.
#   3. same_segment facts, if the two sick nodes' alerts actually
#      co-occurred often enough — reported honestly either way, since
#      whether real, noisy, independently-timed processes clear
#      correlationConfidenceFloor in one short run is genuinely not
#      guaranteed (that determinism lives in inference_test.go's
#      fixtures, not here).
#   4. Advisory recommendations, the first real consumer of all of the
#      above.
#
# Usage: ./run-worldmodel-demo.sh [node-count] [duration-seconds]
#   ./run-worldmodel-demo.sh          # 5 nodes, 30s
#   ./run-worldmodel-demo.sh 6 45     # 6 nodes, 45s

set -euo pipefail

# latest_block FILE HEADER_REGEX CONTENT_REGEX
# Prints the lines matching CONTENT_REGEX from the LAST block introduced
# by HEADER_REGEX in FILE — picture-interval fires repeatedly over the
# run, so a node's log holds several NETWORK PICTURE snapshots; this
# always reports the most-converged one, not whichever came first.
latest_block() {
  awk -v hdr="$2" -v cnt="$3" '
    $0 ~ hdr { inblk=1; delete lines; n=0; next }
    inblk && $0 ~ cnt { lines[n++]=$0; next }
    inblk { inblk=0 }
    END { for (i=0; i<n; i++) print lines[i] }
  ' "$1" 2>/dev/null || true
}

N="${1:-5}"
DURATION="${2:-30}"
BASE_PORT=9200
BIN=/tmp/anw-agent-worldmodel
LOG_DIR=$(mktemp -d)
SICK_A=1
SICK_B=3
[ "$N" -ge 4 ] || { echo "need at least 4 nodes so SICK_A and SICK_B are distinct and non-adjacent"; exit 1; }

cd "$(dirname "$0")/../anw/src"

echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  ANW Milestone 8 — World Model Demo (Objective 10)"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo
echo "  Nodes:          $N (sparse open chain, no wraparound)"
echo "  Duration:       ${DURATION}s"
echo "  Alerting often: node-${SICK_A}, node-${SICK_B} (spike-prob=0.6)"
echo "  Calm:           all others (spike-prob=0.05)"
echo "  Logs:           $LOG_DIR"
echo
echo "Building agent binary..."
go build -o "$BIN" ./cmd/agent
echo

echo "┌─────────────────────────────────────────────────────┐"
echo "│  Launching $N agents                                  │"
echo "└─────────────────────────────────────────────────────┘"

PIDS=()
for i in $(seq 1 "$N"); do
  PORT=$((BASE_PORT + i))
  ID="node-$i"

  if [ "$i" -eq "$SICK_A" ] || [ "$i" -eq "$SICK_B" ]; then
    SPIKE_PROB="0.6"
  else
    SPIKE_PROB="0.05"
  fi

  ARGS=(-id="$ID" -tick=250ms -heartbeat=300ms -spike-prob="$SPIKE_PROB" \
    -listen="127.0.0.1:${PORT}" -events -world -picture-interval=5s)
  if [ "$i" -lt "$N" ]; then
    NEXT_PORT=$((BASE_PORT + i + 1))
    ARGS+=(-peers="127.0.0.1:${NEXT_PORT}")
  fi

  "$BIN" "${ARGS[@]}" > "$LOG_DIR/${ID}.log" 2>&1 &
  PIDS+=($!)
  if [ "$i" -eq "$SICK_A" ] || [ "$i" -eq "$SICK_B" ]; then
    echo "  ⚠ Started $ID on :${PORT} (PID ${PIDS[-1]}) — alerts often (spike-prob=$SPIKE_PROB)"
  else
    echo "  ✦ Started $ID on :${PORT} (PID ${PIDS[-1]})"
  fi
done

echo
echo "  Running for ${DURATION}s..."
sleep "$DURATION"

echo
echo "Stopping all agents..."
for pid in "${PIDS[@]}"; do
  kill "$pid" 2>/dev/null || true
done
sleep 1

# ── Results, read straight out of each agent's own log ──────────────
echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  RESULTS"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

echo
echo "=== 1. Reachability: observed vs gossiped, straight from the wire ==="
echo "(decision 6 — no new heartbeat bytes; this is Milestone 3's KnownPeers,"
echo " read a second time, with attribution)"
FOUND_OBSERVED=0
FOUND_GOSSIPED=0
for i in $(seq 1 "$N"); do
  ID="node-$i"
  LINE=$(grep -m1 -- "--> .*observed, hops=0" "$LOG_DIR/${ID}.log" 2>/dev/null | sed 's/^[0-9/: ]*//' || true)
  if [ -n "$LINE" ]; then
    FOUND_OBSERVED=1
    echo "  ✦ $ID directly observed: $LINE"
  fi
  LINE=$(grep -m1 -- "--> .*gossiped, hops=0" "$LOG_DIR/${ID}.log" 2>/dev/null | sed 's/^[0-9/: ]*//' || true)
  if [ -n "$LINE" ]; then
    FOUND_GOSSIPED=1
    echo "  ↷ $ID learned via gossip:  $LINE"
  fi
done
[ "$FOUND_OBSERVED" -eq 1 ] || echo "  (no direct reachability logged — network may not have converged; try a longer duration)"
[ "$FOUND_GOSSIPED" -eq 1 ] || echo "  (no gossiped reachability logged in this run)"

echo
echo "=== 2. Transitive inference: facts this agent never witnessed directly ==="
echo "(inferTransitiveReachability — Source=inferred, Hops>=1; a small, fast-"
echo " converging demo network often reaches these peers directly before this"
echo " prints, which is not a bug — see inference_test.go for a fixture that"
echo " isolates the rule deterministically)"
FOUND_INFERRED=0
for i in $(seq 1 "$N"); do
  ID="node-$i"
  LINE=$(grep -m1 -- "--> .*inferred, hops=[1-9]" "$LOG_DIR/${ID}.log" 2>/dev/null | sed 's/^[0-9/: ]*//' || true)
  if [ -n "$LINE" ]; then
    FOUND_INFERRED=1
    echo "  ⇢ $ID inferred (never a direct heartbeat): $LINE"
  fi
done
[ "$FOUND_INFERRED" -eq 1 ] || echo "  (no multi-hop inferred fact observed this run — the chain converged to a full mesh first)"

echo
echo "=== 3. Trust mirrored into the graph, cross-checked against TrustTable ==="
for i in $(seq 1 "$N"); do
  ID="node-$i"
  ARROW='[-][-][>]'
  GRAPH_LINE=$(latest_block "$LOG_DIR/${ID}.log" 'trusts:$' "$ARROW" | sed 's/^ *//' | tail -1)
  TABLE_LINE=$(grep -m1 "trust=.*agree.*disagree" "$LOG_DIR/${ID}.log" 2>/dev/null | sed -n 's/.*\] \(.*\)$/\1/p' | tail -c 200 || true)
  if [ -n "$GRAPH_LINE" ]; then
    echo "  $ID graph: $GRAPH_LINE"
    [ -n "$TABLE_LINE" ] && echo "  $ID table: $TABLE_LINE"
  fi
done

echo
echo "=== 4. Same-segment correlation (the stigmergic path: Status timing,"
echo "    read off traffic Milestone 2 already sends for another reason) ==="
FOUND_SAMESEG=0
for i in $(seq 1 "$N"); do
  ID="node-$i"
  LINE=$(latest_block "$LOG_DIR/${ID}.log" 'same_segment:$' '[-][-][>]' | sed 's/^ *//' | tail -1)
  if [ -n "$LINE" ]; then
    FOUND_SAMESEG=1
    echo "  ⟷ $ID: $LINE"
  fi
done
if [ "$FOUND_SAMESEG" -eq 0 ]; then
  echo "  (node-${SICK_A} and node-${SICK_B} never cleared correlationConfidenceFloor"
  echo "   in this run — real timing is noisy; re-run, or raise DURATION, or see"
  echo "   TestWorldModelCorrelationFeedsSameSegment for a deterministic proof)"
fi

echo
echo "=== 5. Advisories: the first real consumer of the graph ==="
for i in $(seq 1 "$N"); do
  ID="node-$i"
  ADVISORIES=$(latest_block "$LOG_DIR/${ID}.log" '^  advisories:$' '\->')
  if [ -n "$ADVISORIES" ]; then
    echo "  --- $ID ---"
    echo "$ADVISORIES" | sed 's/^/    /'
  fi
done

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  Full logs: $LOG_DIR"
echo "  Full graph snapshots: grep -A30 'WORLD MODEL' \$LOG_DIR/*.log"
echo "  Every NETWORK PICTURE tick:   grep -A40 'NETWORK PICTURE' $LOG_DIR/node-1.log"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
