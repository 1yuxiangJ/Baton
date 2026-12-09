#!/usr/bin/env bash
# Baton PoC experiments. Run from anywhere:  experiments/run.sh [scenario...]
# Scenarios: attach | escape | combined | shrink | all
# Must run outside any sandbox that forbids setpriority (for BG QoS).
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BATON="$ROOT/bin/baton"
FIX="$ROOT/experiments/fixtures"
WORK="${BATON_EXP_DIR:-/tmp/baton-exp}"
export BATON_RUNDIR="$WORK/run"
export CARGO_HOME="$WORK/cargo-home"
export CARGO_TARGET_DIR="$WORK/target"
export BATON_BIN="$BATON"
GMAKE="$(command -v gmake)"
NINJA="$(command -v ninja)"
CARGO="$(command -v cargo)"
DAEMON_PID=""

mkdir -p "$WORK" "$BATON_RUNDIR"
(cd "$ROOT" && go build -o bin/baton ./cmd/baton) || exit 1
"$FIX/gen-cargo.sh" 12 >/dev/null

say() { printf '\n\033[1m== %s\033[0m\n' "$*"; }

start_daemon() {
  stop_daemon
  "$BATON" daemon --quiet --qos bg "$@" 2>"$WORK/daemon.log" &
  DAEMON_PID=$!
  for _ in $(seq 50); do "$BATON" ctl stats >/dev/null 2>&1 && return 0; sleep 0.1; done
  echo "daemon failed to start"; cat "$WORK/daemon.log"; exit 1
}
stop_daemon() {
  if [[ -n "$DAEMON_PID" ]]; then kill "$DAEMON_PID" 2>/dev/null; wait "$DAEMON_PID" 2>/dev/null; DAEMON_PID=""; fi
}
trap stop_daemon EXIT

# run_tool <tool> <log> <wrap: yes|no> [extra args...]
run_tool() {
  local tool=$1 log=$2 wrap=$3; shift 3
  local pre=()
  [[ $wrap == yes ]] && pre=("$BATON" exec --)
  [[ $wrap == nostrip ]] && pre=("$BATON" exec --no-strip --)
  case $tool in
    make)  ${pre[@]+"${pre[@]}"} "$GMAKE" -s -C "$FIX/make" BATON="$BATON" LOG="$log" N="${N:-24}" "$@" ;;
    ninja) "$FIX/gen-ninja.sh" "$BATON" "$log" "${N:-24}"
           ${pre[@]+"${pre[@]}"} "$NINJA" -C "$FIX/ninja" --quiet "$@" ;;
    cargo) BATON_LOG="$log" BATON_RUN_ID="$RANDOM$RANDOM" BATON_DUR="${CARGO_DUR:-2s}" \
           ${pre[@]+"${pre[@]}"} "$CARGO" build -q --offline --manifest-path "$FIX/cargo/Cargo.toml" "$@" ;;
  esac
}

analyze() { "$BATON" analyze "$@"; }

# run3 <log> <wrap>: make + ninja + cargo concurrently, each asked for -j16.
# Waits on explicit pids: a bare `wait` would also wait for the daemon.
run3() {
  local log=$1 wrap=$2 pids=()
  local start=$(date +%s)
  run_tool make  "$log" "$wrap" -j16 & pids+=($!)
  run_tool ninja "$log" "$wrap" -j16 & pids+=($!)
  run_tool cargo "$log" "$wrap" -j16 & pids+=($!)
  wait "${pids[@]}"
}

# 1) Does each tool attach to the external fifo jobserver? pool=2 => expect peak 3
#    (1 implicit slot + 2 tokens), with tools asked for -j16.
scenario_attach() {
  say "attach: each tool alone, pool=2, tool asked for -j16 (expect peak = 1 + 2 = 3)"
  start_daemon --tokens 2
  for t in make ninja cargo; do
    local log="$WORK/attach-$t.log"; rm -f "$log"
    run_tool "$t" "$log" yes -j16
    printf '%-6s ' "$t"; analyze "$log" | head -1
  done
  stop_daemon
}

# 2) Without stripping -j16, which tools escape the pool?
scenario_escape() {
  say "escape: pool=2, -j16 NOT stripped (peak > 3 means the tool left the pool)"
  start_daemon --tokens 2
  for t in make ninja cargo; do
    local log="$WORK/escape-$t.log"; rm -f "$log"
    run_tool "$t" "$log" nostrip -j16 2>"$WORK/escape-$t.err"
    printf '%-6s ' "$t"; analyze "$log" | head -1
    grep -v '^\s*$' "$WORK/escape-$t.err" | head -2 | sed 's/^/         stderr: /'
  done
  stop_daemon
}

# 3) Three "agents" building at once: unmanaged vs one shared pool of 4.
scenario_combined() {
  say "combined: make + ninja + cargo at once, each asked for -j16"
  local log="$WORK/combined-unmanaged.log"; rm -f "$log"
  local t0=$(date +%s.%N)
  run3 "$log" no
  echo "unmanaged:      $(analyze "$log" | head -1)"
  analyze "$log" | tail -n +2

  start_daemon --tokens 4
  log="$WORK/combined-baton.log"; rm -f "$log"
  run3 "$log" yes
  echo "baton pool=4:   $(analyze "$log" | head -1)   (expect peak <= 3 clients + 4 = 7)"
  analyze "$log" | tail -n +2
  stop_daemon
}

# 4) Resize while a long build runs: 6 -> 1 -> 6.
scenario_shrink() {
  say "shrink: make with 130 x 300ms jobs; pool 6 -> 1 at 3s -> 6 at 7s"
  start_daemon --tokens 6
  local log="$WORK/shrink.log"; rm -f "$log"
  ( sleep 3; "$BATON" ctl resize 1 >/dev/null; sleep 4; "$BATON" ctl resize 6 >/dev/null ) &
  local resizer=$!
  N=130 run_tool make "$log" yes DUR=300ms
  wait "$resizer"
  analyze --bucket 500ms "$log"
  stop_daemon
}

scenarios=("$@")
[[ ${#scenarios[@]} -eq 0 || ${scenarios[0]} == all ]] && scenarios=(attach escape combined shrink)
for s in "${scenarios[@]}"; do "scenario_$s"; done
