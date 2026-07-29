#!/usr/bin/env bash
# run-planner-demo.sh — Milestone 9 visual demo (Objective 11: Planning)
#
# go test proves the ladder's RULES correct in isolation; like every
# milestone here, the suite is pass/fail assertions, not a
# visualization. This script shows the planner working on real traffic:
# real agent processes, real UDP, real timing, and the plans each agent
# actually commits to.
#
# What it pulls straight from each node's own logs:
#   1. Goals — which standing disposition was unsatisfied, and what the
#      planner chose to do about it.
#   2. The ladder as a PROGRESSION — an unresolved situation walking up
#      from record_evidence to observe_closer to request_corroboration
#      over successive ticks, rather than repeating the cheapest rung.
#   3. The corroboration exchange (the one peer-touching action), and
#      the replies that came back — conclusion-only, and never able to
#      satisfy the first-hand gate.
#   4. Budget exhaustion, named out loud, so a saturated agent is
#      visibly saturated rather than quietly inert.
#   5. Expiry — every committed plan carries a deadline.
#
# ── On escalation, stated honestly ──────────────────────────────────
#
# ActEscalate is the one irreversible rung, and it will almost certainly
# NOT appear in this demo. That is not a broken script; it is two real
# properties of the system interacting:
#
#   - Nothing broadcasts Status=ALERT unless its danger crosses
#     alertThreshold (0.70), which the synthetic sensor plus cooperative
#     blending rarely reaches. No ALERT means no `Alerted` affordance
#     bit, which means Advise never returns `escalate` at all.
#   - Milestone 5's trust dynamics are asymmetric (trustLoss > trustGain)
#     and, in a noisy network where peers constantly disagree, drive
#     nearly every peer to the trust floor. Decision 3's re-gate then
#     downgrades any escalate from a peer below CooperationThreshold.
#
# So the two gates guarding the irreversible action are, in a live noisy
# network, almost always both shut. Whether that is admirable caution or
# an over-tight coupling between two milestones' constants is a real
# open question, recorded in docs/milestone-9-design.md rather than
# tuned away here. The deterministic proof that escalation IS reachable
# when both gates genuinely pass lives in
# TestFirstHandEvidenceReachesEscalation.
#
# Usage: ./run-planner-demo.sh [node-count] [duration-seconds]
#   ./run-planner-demo.sh          # 4 nodes, 45s
#   ./run-planner-demo.sh 6 60     # 6 nodes, 60s

set -euo pipefail

# latest_block FILE HEADER_REGEX CONTENT_REGEX
# Prints the lines matching CONTENT_REGEX from the LAST block introduced
# by HEADER_REGEX — picture-interval fires repeatedly, so a log holds
# several snapshots and the most-converged one is the interesting one.
latest_block() {
  awk -v hdr="$2" -v cnt="$3" '
    $0 ~ hdr { inblk=1; delete lines; n=0; next }
    inblk && $0 ~ cnt { lines[n++]=$0; next }
    inblk { inblk=0 }
    END { for (i=0; i<n; i++) print lines[i] }
  ' "$1" 2>/dev/null || true
}

# richest_block FILE HEADER_REGEX CONTENT_REGEX WANTED_REGEX
# Like latest_block, but returns the last block that CONTAINS
# WANTED_REGEX, falling back to the last block of any kind.
#
# Needed because by the end of a run every plan has lapsed back to
# ActNone — a saturated, resting agent is the honest steady state, but
# it is not what "here is the planner working" should show. This picks
# the most recent snapshot with a live commitment in it.
richest_block() {
  awk -v hdr="$2" -v cnt="$3" -v want="$4" '
    $0 ~ hdr { inblk=1; delete cur; n=0; hit=0; next }
    inblk && $0 ~ cnt { cur[n++]=$0; if ($0 ~ want) hit=1; next }
    inblk {
      inblk=0
      if (n>0) { for(i=0;i<n;i++) last[i]=cur[i]; lastn=n
                 if (hit) { for(i=0;i<n;i++) best[i]=cur[i]; bestn=n } }
    }
    END {
      if (bestn>0) { for(i=0;i<bestn;i++) print best[i] }
      else if (lastn>0) { for(i=0;i<lastn;i++) print last[i] }
    }
  ' "$1" 2>/dev/null || true
}

N="${1:-4}"
DURATION="${2:-45}"
BASE_PORT=9400
BIN=/tmp/anw-agent-planner
LOG_DIR=$(mktemp -d)
[ "$N" -ge 3 ] || { echo "need at least 3 nodes for a corroboration exchange to be meaningful"; exit 1; }

cd "$(dirname "$0")/../anw/src"

echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  ANW Milestone 9 — Planner Demo (Objective 11)"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo
echo "  Nodes:      $N (sparse open chain, no wraparound)"
echo "  Duration:   ${DURATION}s"
echo "  Snapshots:  every 3s — deliberately SHORTER than most action"
echo "              durations (4-5s), so snapshots catch commitments while"
echo "              they are still live rather than after they have lapsed"
echo "  Pipeline:   sensor → state → cooperation → world → advisory → PLANNER"
echo "  Logs:       $LOG_DIR"
echo
echo "Building agent binary..."
go build -o "$BIN" ./cmd/agent
echo

PIDS=()
for i in $(seq 1 "$N"); do
  PORT=$((BASE_PORT + i))
  ID="node-$i"
  # Alternate noisy/calm so advisories actually differ between peers.
  if [ $((i % 2)) -eq 1 ]; then SPIKE="0.6"; else SPIKE="0.05"; fi

  ARGS=(-id="$ID" -tick=250ms -heartbeat=300ms -spike-prob="$SPIKE" \
    -listen="127.0.0.1:${PORT}" -events -world -plan -picture-interval=3s)
  if [ "$i" -lt "$N" ]; then
    ARGS+=(-peers="127.0.0.1:$((BASE_PORT + i + 1))")
  fi

  "$BIN" "${ARGS[@]}" > "$LOG_DIR/${ID}.log" 2>&1 &
  PIDS+=($!)
  echo "  ✦ Started $ID on :${PORT} (spike-prob=$SPIKE)"
done

echo
echo "  Running for ${DURATION}s..."
sleep "$DURATION"

echo
echo "Stopping all agents..."
for pid in "${PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
sleep 1

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  RESULTS"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

echo
echo "=== 1. Committed plans (most recent snapshot with a live commitment) ==="
echo "(every line names the goal that motivated it; live ones carry an expiry)"
for i in $(seq 1 "$N"); do
  ID="node-$i"
  BLOCK=$(richest_block "$LOG_DIR/${ID}.log" '^  plans:$' '\->' 'expires')
  if [ -n "$BLOCK" ]; then
    echo "  --- $ID ---"
    echo "$BLOCK" | sed 's/^ */    /'
  fi
done

echo
echo "=== 2. The ladder as a progression ==="
echo "(each rung suppresses itself after firing, so an unresolved situation"
echo " walks UP the ladder instead of repeating the cheapest response)"
TOTAL=0
for act in "recorded evidence" "attending closely" "will ask peers" "withholding" "throttling"; do
  C=$( { grep -ho "plan: ${act}" "$LOG_DIR"/*.log 2>/dev/null || true; } | wc -l | tr -d ' ')
  TOTAL=$((TOTAL + C))
  printf "  %-22s %s commitment(s)\n" "${act}:" "$C"
done
ESC=$( { grep -ho "ESCALATION" "$LOG_DIR"/*.log 2>/dev/null || true; } | wc -l | tr -d ' ')
printf "  %-22s %s  <- irreversible; see this script's header on why this is usually 0\n" "escalation:" "$ESC"
[ "$TOTAL" -gt 0 ] || echo "  (no actions committed — network may not have converged; try a longer duration)"

echo
echo "=== 3. Corroboration exchange (the one peer-touching action) ==="
echo "(a request is not a command: ignoring one costs the ignorer nothing)"
ASKED=$( { grep -ho "will ask peers about [a-z0-9-]*" "$LOG_DIR"/*.log 2>/dev/null || true; } | wc -l | tr -d ' ')
echo "  requests issued: $ASKED"
FOUND=0
for i in $(seq 1 "$N"); do
  ID="node-$i"
  BLOCK=$(latest_block "$LOG_DIR/${ID}.log" '^  corroborations heard:$' 'reply')
  if [ -n "$BLOCK" ]; then
    FOUND=1
    echo "  --- $ID ---"
    echo "$BLOCK" | sed 's/^ */    /'
  fi
done
[ "$FOUND" -eq 1 ] || echo "  (no replies came back this run — peers had no opinion worth the bytes)"

echo
echo "=== 4. Action budget: a saturated agent says so ==="
BUDGET=$( { grep -ho "BUDGET EXHAUSTED ([0-9]*/[0-9]* actions this window), wanted [a-z_]*" "$LOG_DIR"/*.log 2>/dev/null || true; } | sort | uniq -c | sort -rn | head -4)
if [ -n "$BUDGET" ]; then
  echo "$BUDGET" | sed 's/^ */    /'
else
  echo "    (budget never exhausted — this network never saturated the planner)"
fi

echo
echo "=== 5. Everything expires ==="
EXPIRING=$( { grep -ho "(expires [0-9smh]*)" "$LOG_DIR"/*.log 2>/dev/null || true; } | sort | uniq -c | sort -rn | head -5)
if [ -n "$EXPIRING" ]; then
  echo "$EXPIRING" | sed 's/^ */    /'
else
  echo "    (no live commitments in the final snapshots — all had lapsed to none)"
fi

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  Full logs: $LOG_DIR"
echo "  Plans over time:  grep -A6 'plans:' $LOG_DIR/node-1.log"
echo "  Every decision:   grep 'plan:' $LOG_DIR/*.log"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
