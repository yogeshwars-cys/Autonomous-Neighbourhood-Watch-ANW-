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
# ── Three arms, because two could not answer the question ───────────
#
#   A. reflect, calm network  — the measurement, and the society reading
#   B. control, calm network  — IDENTICALLY SEEDED to arm A, so "changed
#                               no behaviour" is a real comparison rather
#                               than an order-of-magnitude shrug
#   C. reflect, a genuine anomaly CLUSTER — the arm that exercises the
#                               measurement machinery at all
#
# Arm C exists because the first version of this demo could not tell
# two very different things apart, and reported the wrong one as a
# success. With no node ever reaching StatusAlert:
#
#   * no peer ever advises `escalate`, so NO evidence is ever admissible,
#     so every verdict is `unknown` and abstention reads 100%. That is
#     not the echo guards being strict — it is the guards never being
#     reached. Abstention would read 100% with the guards DELETED.
#   * only one action is ever eligible, so the efficacy contrast has an
#     empty withheld arm and can never be computed.
#
# Arm C raises a correlated group of sensors past alertThreshold (0.70)
# so their peers genuinely see them alerting — a cluster and not a lone
# node, for a reason documented at ANOMALY_SPIKE_MAG below that turned
# out to be the more interesting half of this whole exercise. That
# unblocks escalate-grade corroboration (evidence the guards can accept
# OR refuse on the merits) and makes ActWithholdTrust eligible alongside
# ActRequestCorroboration, which is what populates the withheld arm.
#
# Note carefully what arm C is NOT: it is not an oracle. Nothing in it
# announces "that was a real anomaly." A BorneOut verdict there still
# means only what decision 2 says it means — several mutually unlinked
# peers, who believed it BEFORE being asked, independently reported
# alarm first-hand. Arm C makes that reachable; it does not make it
# automatic, and abstention is expected to stay high even there.
#
# ── The seven things this checks ────────────────────────────────────
#
#   1. NO BEHAVIOUR CHANGE — arms A and B run the same network on the
#      same seeds, once with -reflect and once without.
#   2. Prediction accuracy and the ABSTENTION RATE, in BOTH the calm and
#      the anomalous arm — because a rate that cannot move is not a
#      measurement, and only the contrast shows whether it can.
#   3. Action efficacy, including the no-op self-test.
#   4. The echo guards accepting AND refusing — refusals alone prove
#      nothing if nothing admissible was ever offered.
#   5. SOCIETY HEALTH over the run, aggregated across every agent.
#   6. The AUTOIMMUNITY VERDICT, now with its self-outlier check: an
#      agent that disagrees with everyone is not being attacked by its
#      neighbourhood, and the un-discriminated version could not tell
#      those apart.
#   7. Bounded resources — the ledger stays capped under real load.
#
# ── What "healthy" looks like here ──────────────────────────────────
#
# Counter-intuitively: LOTS of "unknown" verdicts, near-zero efficacy
# for the no-op action, and an autoimmunity warning if trust has
# collapsed for no visible reason. All three are the system being
# honest. A run that reported confident verdicts everywhere and a big
# effect for a no-op would mean the measurement is broken — which is
# exactly why this milestone changes no behaviour until the measurement
# has been checked.
#
# Usage: ./run-reflection-demo.sh [node-count] [duration-seconds] [seed]
#   ./run-reflection-demo.sh             # 8 nodes, 150s, seed 20260731
#   ./run-reflection-demo.sh 12 200      # 12 nodes, 200s
#   ./run-reflection-demo.sh 8 150 99    # a different random world
#
# NOTE ON DURATION: verdictWindow is 60s and reflection resolves every
# 30s, so a run shorter than ~120s produces no resolved verdicts at all.
# The default is deliberately long enough to see the full cycle.

set -euo pipefail

count_matches() { { grep -ho "$1" "${@:2}" 2>/dev/null || true; } | wc -l | tr -d ' '; }

# efficacy_block FILE — the LAST efficacy table in a log, continuation
# lines included.
#
# The obvious `grep -A4 "efficacy:" | tail -4` is wrong twice over, and
# was: `tail` cut off the matched line itself, so the section that
# exists to prove the no-op self-test displayed cluster and society
# lines and two unrelated log lines instead of any efficacy data at all.
# Only the FIRST row of the table carries the "efficacy:" label — every
# further action is an indented continuation — so the block has to be
# read to its terminator rather than by a fixed line count.
efficacy_block() {
  awk '
    /efficacy:/                                        { n=0; lines[n++]=$0; inblk=1; next }
    inblk && /cluster:|society:|prediction:|REFLECTION/ { inblk=0; next }
    inblk                                              { lines[n++]=$0; next }
    END { for (i=0; i<n; i++) print lines[i] }
  ' "$1" 2>/dev/null || true
}

# last_line FILE PATTERN — most recent matching line, indentation stripped.
last_line() {
  { grep -h "$2" "$1" 2>/dev/null || true; } | tail -1 | sed 's/^ *//'
}

N="${1:-8}"
DURATION="${2:-150}"
SEED="${3:-20260731}"
BASE_PORT=9600
BIN=/tmp/anw-agent-reflect
LOG_DIR=$(mktemp -d)
[ "$N" -ge 4 ] || { echo "need at least 4 nodes for independent-origin substantiation to be possible"; exit 1; }

# ── The anomaly in arm C, and why it is a CLUSTER ───────────────────
#
# First attempt: one node with a sensor tuned past alertThreshold
# (0.70). It did not work, and the reason is worth more than the fix.
#
# A raised sensor is necessary but nowhere near sufficient, because
# status is driven by the COOPERATIVE score, not the local one:
#
#   coop = 0.6*local + 0.4*peerSignal        (LocalWeight = 0.6)
#
# With calm neighbours (peerSignal ≈ 0.1), even a local score pinned at
# the maximum of 1.0 yields coop = 0.64 — under 0.70. **A lone
# anomalous node cannot reach StatusAlert in a calm neighbourhood no
# matter how alarming its sensor is.** Measured, not derived: a single
# node at spike-mag 40 sat at mean_danger 0.669 and logged WATCHING on
# 587 ticks against ALERT on 10.
#
# Trust weighting deepens it rather than relieving it. Peer signal is
# trust-weighted, and an alarmed peer disagrees with the calm consensus,
# so trustLoss drives it toward minTrust and its alarm is weighted at
# 0.05 against its calm neighbours' 0.5. **The mechanism that spreads
# belief systematically down-weights exactly the peers who are
# alarmed.**
#
# A correlated cluster clears both problems at once: its members agree
# with EACH OTHER, so they keep each other's trust, and their combined
# peerSignal is large enough to carry the blend past the threshold.
# Three of six nodes reached ALERT on 219/127/166 ticks and produced 60
# escalate-grade replies, against 8 for the lone-node version.
#
# This is not a demo convenience. It says something real about the
# substrate: in this architecture an alarm is only ever audible if
# several agents raise it together, and a single correct dissenter is
# structurally silenced. Objective 18's adversarial work should read
# that twice — it cuts both ways.
ANOMALY_SPIKE_PROB=0.3
ANOMALY_SPIKE_MAG=40
# Size of the correlated cluster: a third of the network, at least 3.
# Written as an `if` rather than `[ ... ] && ASSIGN=` on purpose: under
# `set -e` the && form aborts the whole script whenever the test is
# false, which is every N >= 9.
ANOMALY_COUNT=$(( N / 3 ))
if [ "$ANOMALY_COUNT" -lt 3 ]; then ANOMALY_COUNT=3; fi
ANOMALY_FROM=$(( N - ANOMALY_COUNT + 1 ))   # the last ANOMALY_COUNT nodes

cd "$(dirname "$0")/../anw/src"

echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  ANW Milestone 10 — Reflection Demo (Objective 12)"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo
echo "  Nodes:      $N (sparse open chain, no wraparound)"
echo "  Duration:   ${DURATION}s per arm, THREE arms"
echo "  Seed:       $SEED (arms A and B observe identical sensor streams)"
echo "  Anomaly:    arm C only — nodes $ANOMALY_FROM..$N as a CORRELATED CLUSTER, spike-mag=$ANOMALY_SPIKE_MAG"
echo "  Windows:    verdict=60s, resolution every 30s"
echo "  Pipeline:   ... → advisory → planner → REFLECTION (reads all, writes none)"
echo "  Logs:       $LOG_DIR"
echo
echo "Building agent binary..."
go build -o "$BIN" ./cmd/agent
echo

# run_arm <label> <port-base> <anomalies:0=none,1=cluster> <extra-flags...>
run_arm() {
  local label="$1" portbase="$2" anomaly="$3"; shift 3
  local pids=()
  mkdir -p "$LOG_DIR/$label"
  for i in $(seq 1 "$N"); do
    local port=$((portbase + i)) id="node-$i" spike mag
    # Deterministic-ish mix: every third node is noisy.
    if [ $((i % 3)) -eq 0 ]; then spike="0.6"; else spike="0.05"; fi
    mag="8"
    if [ "$anomaly" -eq 1 ] && [ "$i" -ge "$ANOMALY_FROM" ]; then
      spike="$ANOMALY_SPIKE_PROB"; mag="$ANOMALY_SPIKE_MAG"
    fi
    # Seed is per-NODE and independent of the arm, so node-3 in the
    # control arm sees exactly what node-3 in the reflect arm saw.
    local args=(-id="$id" -tick=250ms -heartbeat=300ms
      -spike-prob="$spike" -spike-mag="$mag" -seed=$((SEED + i))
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
echo "│  Arm A: WITH reflection, calm network  (${DURATION}s)       │"
echo "└─────────────────────────────────────────────────────┘"
run_arm reflect "$BASE_PORT" 0 -reflect
echo "  done."
echo
echo "┌─────────────────────────────────────────────────────┐"
echo "│  Arm B: WITHOUT reflection — the control  (${DURATION}s)    │"
echo "└─────────────────────────────────────────────────────┘"
run_arm control $((BASE_PORT + 100)) 0
echo "  done."
echo
echo "┌─────────────────────────────────────────────────────┐"
echo "│  Arm C: WITH reflection + a real anomaly  (${DURATION}s)    │"
echo "└─────────────────────────────────────────────────────┘"
run_arm anomaly $((BASE_PORT + 200)) 1 -reflect
echo "  done."

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  RESULTS"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

# ── 1. No behaviour change ──────────────────────────────────────────
echo
echo "=== 1. THE CENTRAL CLAIM: reflection changed no behaviour ==="
echo "(arms A and B: same topology, same flags, SAME PER-NODE SEEDS,"
echo " only -reflect differs. Because the sensor streams are now"
echo " identical, these counts should track closely — not merely agree"
echo " to an order of magnitude, which is all an unseeded run could"
echo " ever have claimed.)"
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
echo "  (residual difference is real process timing and UDP interleaving,"
echo "   not sensor luck. The in-process proof of the claim is"
echo "   TestReflectionChangesNoBehaviour, which admits no timing at all.)"

# ── 2. Prediction accuracy and abstention ───────────────────────────
echo
echo "=== 2. Prediction accuracy — and what makes HIGH abstention MEAN anything ==="
for arm in reflect anomaly; do
  case "$arm" in
    reflect) echo "  --- arm A: calm network ---" ;;
    anomaly) echo "  --- arm C: with a genuine anomaly (nodes $ANOMALY_FROM..$N) ---" ;;
  esac
  RESOLVED=$(count_matches "reflection: resolved" "$LOG_DIR/$arm"/*.log)
  echo "    resolution passes that judged something: $RESOLVED"
  FOUND=0
  for i in $(seq 1 "$N"); do
    LINE=$(last_line "$LOG_DIR/$arm/node-$i.log" "prediction:")
    if [ -n "$LINE" ]; then FOUND=1; printf "    node-%-3s %s\n" "$i" "$LINE"; fi
  done
  [ "$FOUND" -eq 1 ] || echo "    (no verdicts resolved — run longer than 120s)"
done
echo
echo "  READING THIS: high abstention is the HONEST result — there is no"
echo "  oracle here and the guards are strict. But high abstention only"
echo "  MEANS that if the rate is capable of moving. In arm A no node"
echo "  ever reaches ALERT, so no evidence is ever admissible and 100%"
echo "  abstention is arithmetically forced — it would read 100% with"
echo "  the echo guards deleted. Arm C is the control for the control:"
echo "  admissible evidence exists there, so whatever abstention reads"
echo "  is a measurement rather than a foregone conclusion."

# ── 3. Action efficacy, incl. the no-op self-test ───────────────────
echo
echo "=== 3. Action efficacy — including the no-op self-test ==="
echo "(observe_closer consumes nothing, so it MUST read ~0.00 or n/a;"
echo " a large reading would falsify the METRIC, not vindicate the action."
echo " 'n/a' means NO DATA and is never displayed as 'no effect'.)"
for arm in reflect anomaly; do
  case "$arm" in
    reflect) echo "  --- arm A: calm network ---" ;;
    anomaly) echo "  --- arm C: with a genuine anomaly ---" ;;
  esac
  EFF=0
  for i in $(seq 1 "$N"); do
    BLOCK=$(efficacy_block "$LOG_DIR/$arm/node-$i.log")
    if [ -n "$BLOCK" ]; then
      EFF=1
      echo "    node-$i:"
      echo "$BLOCK" | sed 's/^ */      /'
      break
    fi
  done
  [ "$EFF" -eq 1 ] || echo "    (no efficacy table yet — needs 8 fired AND 8 withheld samples per action)"
done
echo
echo "  In arm A only ActRequestCorroboration is ever eligible, so the"
echo "  withheld arm is empty and NOTHING can be scored. Arm C makes"
echo "  ActWithholdTrust eligible too (it requires an ALERTING untrusted"
echo "  peer, which a calm network never supplies), and an eligible rung"
echo "  that loses the cheapest-first tie IS the control group."

# ── 4. Echo guards ──────────────────────────────────────────────────
echo
echo "=== 4. Echo guards: what was refused, and what was ADMITTED ==="
echo "(cooperation makes belief spread by design — 40% of every peer's score"
echo " comes from its peers — so agreement is echo until proven otherwise)"
for arm in reflect anomaly; do
  REPLIES=$(count_matches "reply(ies)" "$LOG_DIR/$arm"/*.log)
  VERIFY=$(count_matches "says verify about" "$LOG_DIR/$arm"/*.log)
  ESCAL=$(count_matches "says escalate about" "$LOG_DIR/$arm"/*.log)
  case "$arm" in
    reflect) printf "  arm A (calm):    " ;;
    anomaly) printf "  arm C (anomaly): " ;;
  esac
  printf "%s replies, %s verify-grade (REFUSED), %s escalate-grade (admissible)\n" \
    "$REPLIES" "$VERIFY" "$ESCAL"
done
echo
echo "  → guard (a): only escalate is signal. In a network where trust"
echo "    has collapsed, essentially every advisory reads 'verify', so"
echo "    counting it would yield ~100% confirmation independent of"
echo "    reality. A guard that only ever REFUSES has not been tested,"
echo "    though — arm C is where it is offered something it could"
echo "    accept, and the remaining guards (timestamp, hops==0,"
echo "    structural independence) decide on the merits."

# ── 5. Society health ───────────────────────────────────────────────
echo
echo "=== 5. SOCIETY HEALTH — the neighbourhood, not any one agent ==="
echo "(attributed to nothing: local trust is never transmitted, so a"
echo " network-wide pattern is many agents independently agreeing)"
for i in $(seq 1 "$N"); do
  LINE=$(last_line "$LOG_DIR/reflect/node-$i.log" "cluster:")
  [ -n "$LINE" ] && printf "  node-%-3s %s\n" "$i" "$(echo "$LINE" | sed 's/^cluster: *//')"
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
echo " malfunction. This converts that judgement call into a reading —"
echo " and self_divergence is what stops it answering the wrong question.)"
AUTO=$(count_matches "AUTOIMMUNITY" "$LOG_DIR"/reflect/*.log)
OUTLIER=$(count_matches "THIS AGENT is the outlier" "$LOG_DIR"/reflect/*.log)
FLAGGED=0
for i in $(seq 1 "$N"); do
  LINE=$(last_line "$LOG_DIR/reflect/node-$i.log" "society:")
  if [ -n "$LINE" ]; then
    printf "  node-%-3s %s\n" "$i" "$(echo "$LINE" | sed 's/^society: *//')"
    FLAGGED=1
  fi
done
echo
if [ "$AUTO" -gt 0 ]; then
  echo "  ⚠ VERDICT: MALFUNCTION, not caution."
  echo "    Agents distrust most of their neighbourhood while nothing is"
  echo "    visibly alarming AND their own view is in step with it."
  echo "    trustLoss's asymmetry penalises DISAGREEMENT, not being"
  echo "    wrong — and in a noisy network peers disagree constantly, so"
  echo "    the society turns on its own healthy members. This is the"
  echo "    digital analogue of an autoimmune reaction, and the substrate"
  echo "    has no tolerance mechanism to damp it."
  echo "    ($AUTO autoimmunity reading(s) across the run.)"
elif [ "$FLAGGED" -eq 1 ]; then
  echo "  VERDICT: no autoimmunity detected this run — distrust either has"
  echo "  visible cause, is traced to this agent's own divergence, or"
  echo "  trust stayed broadly intact."
else
  echo "  (no society readings yet — run longer)"
fi
if [ "$OUTLIER" -gt 0 ]; then
  echo
  echo "  ── and the discrimination that was missing ──"
  echo "  $OUTLIER reading(s) were NOT autoimmunity: the agent itself was"
  echo "  the outlier. Reinforce penalises the GAP between a peer's danger"
  echo "  and this agent's own view, with no idea which side is right, so"
  echo "  a node whose sensor is genuinely noisier than its neighbourhood"
  echo "  distrusts EVERY peer it has within seconds. From the inside that"
  echo "  was indistinguishable from autoimmunity until self_divergence"
  echo "  was measured — and the two nodes this script deliberately makes"
  echo "  noisy were, in earlier runs, the ONLY two that ever flagged."
fi

# ── 7. Bounded resources ────────────────────────────────────────────
echo
echo "=== 7. Bounded under real load ==="
for arm in reflect anomaly; do
  PEND=$( { grep -ho "REFLECTION ([a-z0-9-]*): [0-9]* pending" "$LOG_DIR/$arm"/*.log 2>/dev/null || true; } \
          | grep -o "[0-9]* pending" | sort -rn | head -1 )
  DROPS=$(count_matches "dropped (ledger full)" "$LOG_DIR/$arm"/*.log)
  case "$arm" in
    reflect) printf "  arm A (calm):    " ;;
    anomaly) printf "  arm C (anomaly): " ;;
  esac
  printf "peak ledger %s (cap 32), %s overflow event(s)\n" "${PEND:-none observed}" "$DROPS"
done
echo "  (overflows are counted into abstention, never silent)"

echo
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  Logs: $LOG_DIR  (reflect/, control/, anomaly/)"
echo "  Full reflection blocks: grep -A6 'REFLECTION' $LOG_DIR/anomaly/node-1.log"
echo "  Society over time:      grep 'society:' $LOG_DIR/reflect/node-1.log"
echo "  The anomaly itself:     grep 'ALERT' $LOG_DIR/anomaly/node-$N.log"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
