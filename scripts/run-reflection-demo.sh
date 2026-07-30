#!/usr/bin/env bash
# run-reflection-demo.sh — Milestone 10 visual demo (Objective 12: Reflection)
#
# The earlier demos show what an agent DOES. This one shows what the
# agent society LEARNS ABOUT ITSELF — and, critically, verifies that
# learning it changed nothing.
#
# Reflection is the first milestone whose entire deliverable is a
# READING rather than a behaviour. So this script is built around a
# different question than its predecessors: not "did the feature fire?"
# but "is the measurement honest, and does the society look healthy?"
#
# ── The seven things this checks ────────────────────────────────────
#
#   1. NO BEHAVIOUR CHANGE — the same network is run twice, identically
#      seeded, once with -reflect and once without. Danger scores,
#      statuses and plan mixes must match. This is the milestone's
#      central claim and the script tests it directly rather than
#      trusting the doc.
#   2. Prediction accuracy, and the ABSTENTION RATE — which should be
#      HIGH. A reflection layer that resolves most commitments
#      confidently is reading its own echo, not reality.
#   3. Action efficacy, including the no-op self-test: ActObserveCloser
#      consumes nothing, so it MUST measure near zero. A high reading
#      would falsify the metric, not vindicate the action.
#   4. The echo guards actually rejecting things — verify-grade replies,
#      relayed digests and unstamped beliefs must not become evidence.
#   5. SOCIETY HEALTH over the run: how trust across the whole
#      neighbourhood moves, aggregated across every agent.
#   6. The AUTOIMMUNITY VERDICT — the milestone's actual deliverable,
#      and the mechanical answer to the question Milestone 9 could only
#      ask: is the observed trust collapse caution, or malfunction?
#   7. Bounded resources — the ledger stays capped under real load.
#
# ── What "healthy" looks like here ──────────────────────────────────
#
# Counter-intuitively: LOTS of "unknown" verdicts, near-zero efficacy
# for the no-op action, and an autoimmunity warning if trust has
# collapsed. All three are the system being honest. A run that reported
# confident verdicts everywhere and a big effect for a no-op would mean
# the measurement is broken — which is exactly why this milestone
# changes no behaviour until the measurement has been checked.
#
# Usage: ./run-reflection-demo.sh [node-count] [duration-seconds]
#   ./run-reflection-demo.sh          # 8 nodes, 150s
#   ./run-reflection-demo.sh 12 200   # 12 nodes, 200s
#
# NOTE ON DURATION: verdictWindow is 60s and reflection resolves every
# 30s, so a run shorter than ~120s produces no resolved verdicts at all.
# The default is deliberately long enough to see the full cycle.

set -euo pipefail

# latest_block FILE HEADER_REGEX CONTENT_REGEX — last block's contents.
latest_block() {
  awk -v hdr="$2" -v cnt="$3" '
    $0 ~ hdr { inblk=1; delete lines; n=0; next }
    inblk && $0 ~ cnt { lines[n++]=$0; next }
    inblk { inblk=0 }
    END { for (i=0; i<n; i++) print lines[i] }
  ' "$1" 2>/dev/null || true
}

count_matches() { { grep -ho "$1" "${@:2}" 2>/dev/null || true; } | wc -l | tr -d ' '; }

N="${1:-8}"
DURATION="${2:-150}"
BASE_PORT=9600
BIN=/tmp/anw-agent-reflect
LOG_DIR=$(mktemp -d)
[ "$N" -ge 4 ] || { echo "need at least 4 nodes for independent-origin substantiation to be possible"; exit 1; }

cd "$(dirname "$0")/../anw/src"

echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  ANW Milestone 10 — Reflection Demo (Objective 12)"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo
echo "  Nodes:      $N (sparse open chain, no wraparound)"
echo "  Duration:   ${DURATION}s per arm, run TWICE (with and without -reflect)"
echo "  Windows:    verdict=60s, resolution every 30s"
echo "  Pipeline:   ... → advisory → planner → REFLECTION (reads all, writes none)"
echo "  Logs:       $LOG_DIR"
echo
echo "Building agent binary..."
go build -o "$BIN" ./cmd/agent
echo

# run_arm <label> <port-base> <extra-flags...>
run_arm() {
  local label="$1" portbase="$2"; shift 2
  local pids=()
  mkdir -p "$LOG_DIR/$label"
  for i in $(seq 1 "$N"); do
    local port=$((portbase + i)) id="node-$i" spike
    # Deterministic-ish mix: every third node is noisy.
    if [ $((i % 3)) -eq 0 ]; then spike="0.6"; else spike="0.05"; fi
    local args=(-id="$id" -tick=250ms -heartbeat=300ms -spike-prob="$spike"
      -listen="127.0.0.1:${port}" -events -world -plan -picture-interval=10s "$@")
    if [ "$i" -lt "$N" ]; then args+=(-peers="127.0.0.1:$((portbase + i + 1))"); fi
    "$BIN" "${args[@]}" > "$LOG_DIR/$label/${id}.log" 2>&1 &
    pids+=($!)
  done
  sleep "$DURATION"
  for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
  sleep 1
}

echo "┌─────────────────────────────────────────────────────┐"
echo "│  Arm A: WITH reflection  (${DURATION}s)                     │"
echo "└─────────────────────────────────────────────────────┘"
run_arm reflect "$BASE_PORT" -reflect
echo "  done."
echo
echo "┌─────────────────────────────────────────────────────┐"
echo "│  Arm B: WITHOUT reflection — the control  (${DURATION}s)    │"
echo "└─────────────────────────────────────────────────────┘"
run_arm control $((BASE_PORT + 100))
echo "  done."

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  RESULTS"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

# ── 1. No behaviour change ──────────────────────────────────────────
echo
echo "=== 1. THE CENTRAL CLAIM: reflection changed no behaviour ==="
echo "(same topology, same flags, only -reflect differs; the plan mix and"
echo " status distribution should be materially the same in both arms)"
for act in "will ask peers" "attending closely" "withholding" "recorded evidence"; do
  A=$(count_matches "plan: ${act}" "$LOG_DIR"/reflect/*.log)
  B=$(count_matches "plan: ${act}" "$LOG_DIR"/control/*.log)
  printf "  %-20s reflect=%-6s control=%-6s\n" "${act}:" "$A" "$B"
done
for st in "CALM:" "WATCHING:" "ALERT:"; do
  A=$(count_matches "$st" "$LOG_DIR"/reflect/*.log)
  B=$(count_matches "$st" "$LOG_DIR"/control/*.log)
  printf "  %-20s reflect=%-6s control=%-6s\n" "status ${st}" "$A" "$B"
done
echo "  (exact equality is NOT expected — independent processes, real"
echo "   timing, random sensors. Order-of-magnitude agreement is.)"

# ── 2. Prediction accuracy and abstention ───────────────────────────
echo
echo "=== 2. Prediction accuracy — and why HIGH abstention is correct ==="
RESOLVED=$(count_matches "reflection: resolved" "$LOG_DIR"/reflect/*.log)
echo "  resolution passes that judged something: $RESOLVED"
FOUND=0
for i in $(seq 1 "$N"); do
  LINE=$( { grep -h "prediction:" "$LOG_DIR/reflect/node-$i.log" 2>/dev/null || true; } | tail -1 )
  if [ -n "$LINE" ]; then
    FOUND=1
    printf "  node-%-3s %s\n" "$i" "$(echo "$LINE" | sed 's/^ *//')"
  fi
done
if [ "$FOUND" -eq 0 ]; then
  echo "  (no verdicts resolved — run longer than $((2 * 60))s so the 60s verdict"
  echo "   window can close at least once)"
else
  echo
  echo "  READING THIS: abstention near 100% is the HONEST result. There is"
  echo "  no oracle in this substrate, the sensor is synthetic, and the echo"
  echo "  guards reject verify-grade replies, relayed digests and beliefs"
  echo "  formed after the concern. A LOW abstention rate here would mean the"
  echo "  gates are too loose and reflection is confirming its own echo."
fi

# ── 3. Action efficacy, incl. the no-op self-test ───────────────────
echo
echo "=== 3. Action efficacy — including the no-op self-test ==="
echo "(observe_closer consumes nothing, so it MUST read ~0.00 or n/a;"
echo " a large reading would falsify the METRIC, not vindicate the action)"
EFF=0
for i in $(seq 1 "$N"); do
  BLOCK=$( { grep -hA4 "efficacy:" "$LOG_DIR/reflect/node-$i.log" 2>/dev/null || true; } | tail -4 )
  if [ -n "$BLOCK" ]; then
    EFF=1
    echo "  --- node-$i ---"
    echo "$BLOCK" | sed 's/^ */    /'
    break
  fi
done
[ "$EFF" -eq 1 ] || echo "  (no efficacy table yet — needs 8 fired AND 8 withheld samples per action)"

# ── 4. Echo guards ──────────────────────────────────────────────────
echo
echo "=== 4. Echo guards: what was REFUSED as evidence ==="
echo "(cooperation makes belief spread by design — 40% of every peer's score"
echo " comes from its peers — so agreement is echo until proven otherwise)"
REPLIES=$(count_matches "reply(ies)" "$LOG_DIR"/reflect/*.log)
VERIFY=$(count_matches "says verify about" "$LOG_DIR"/reflect/*.log)
ESCAL=$(count_matches "says escalate about" "$LOG_DIR"/reflect/*.log)
printf "  corroboration replies seen:      %s\n" "$REPLIES"
printf "  of which verify-grade (REFUSED): %s\n" "$VERIFY"
printf "  of which escalate-grade (signal):%s\n" "$ESCAL"
echo "  → guard (a): only escalate is signal. In a network where trust has"
echo "    collapsed, essentially every advisory reads 'verify', so counting"
echo "    it would yield ~100% confirmation independent of reality."

# ── 5. Society health ───────────────────────────────────────────────
echo
echo "=== 5. SOCIETY HEALTH — the neighbourhood, not any one agent ==="
echo "(attributed to nothing: local trust is never transmitted, so a"
echo " network-wide pattern is many agents independently agreeing)"
for i in $(seq 1 "$N"); do
  LINE=$( { grep -h "cluster:" "$LOG_DIR/reflect/node-$i.log" 2>/dev/null || true; } | tail -1 )
  [ -n "$LINE" ] && printf "  node-%-3s %s\n" "$i" "$(echo "$LINE" | sed 's/^ *cluster: *//')"
done

echo
echo "  trust trajectory across the whole society (first vs last reading):"
for i in $(seq 1 "$N"); do
  FIRST=$( { grep -ho "below_initial=[0-9.]*" "$LOG_DIR/reflect/node-$i.log" 2>/dev/null || true; } | head -1 )
  LAST=$( { grep -ho "below_initial=[0-9.]*" "$LOG_DIR/reflect/node-$i.log" 2>/dev/null || true; } | tail -1 )
  [ -n "$FIRST" ] && printf "  node-%-3s %s  →  %s\n" "$i" "$FIRST" "$LAST"
done

# ── 6. The autoimmunity verdict ─────────────────────────────────────
echo
echo "=== 6. THE DELIVERABLE: autoimmunity verdict ==="
echo "(Milestone 9 asked whether the observed trust collapse is caution or"
echo " malfunction. This converts that judgement call into a reading.)"
AUTO=$(count_matches "AUTOIMMUNITY" "$LOG_DIR"/reflect/*.log)
FLAGGED=0
for i in $(seq 1 "$N"); do
  LINE=$( { grep -h "society:" "$LOG_DIR/reflect/node-$i.log" 2>/dev/null || true; } | tail -1 )
  if [ -n "$LINE" ]; then
    printf "  node-%-3s %s\n" "$i" "$(echo "$LINE" | sed 's/^ *society: *//')"
    FLAGGED=1
  fi
done
echo
if [ "$AUTO" -gt 0 ]; then
  echo "  ⚠ VERDICT: MALFUNCTION, not caution."
  echo "    Agents distrust most of their neighbourhood while nothing is"
  echo "    visibly alarming. trustLoss's asymmetry penalises DISAGREEMENT,"
  echo "    not being wrong — and in a noisy network peers disagree"
  echo "    constantly, so the society turns on its own healthy members."
  echo "    This is the digital analogue of an autoimmune reaction, and"
  echo "    the substrate has no tolerance mechanism to damp it."
  echo "    ($AUTO autoimmunity reading(s) across the run.)"
elif [ "$FLAGGED" -eq 1 ]; then
  echo "  VERDICT: no autoimmunity detected this run — distrust either has"
  echo "  visible cause, or trust stayed broadly intact. Compare against a"
  echo "  longer run: the collapse is cumulative."
else
  echo "  (no society readings yet — run longer)"
fi

# ── 7. Bounded resources ────────────────────────────────────────────
echo
echo "=== 7. Bounded under real load ==="
PEND=$( { grep -ho "REFLECTION ([a-z0-9-]*): [0-9]* pending" "$LOG_DIR"/reflect/*.log 2>/dev/null || true; } \
        | grep -o "[0-9]* pending" | sort -rn | head -1 )
DROPS=$(count_matches "dropped (ledger full)" "$LOG_DIR"/reflect/*.log)
printf "  peak ledger occupancy: %s (cap 32)\n" "${PEND:-none observed}"
printf "  ledger overflow events: %s  (counted into abstention, never silent)\n" "$DROPS"

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  Logs: $LOG_DIR  (reflect/ and control/)"
echo "  Full reflection blocks: grep -A6 'REFLECTION' $LOG_DIR/reflect/node-1.log"
echo "  Society over time:      grep 'society:' $LOG_DIR/reflect/node-1.log"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
