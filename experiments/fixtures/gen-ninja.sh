#!/usr/bin/env bash
# Generates build.ninja with N burn jobs (absolute paths baked in, since ninja
# has no command-line variable overrides).
set -euo pipefail
dir="$(cd "$(dirname "$0")" && pwd)/ninja"
baton="$1"; log="$2"; n="${3:-24}"; dur="${4:-400ms}"
mkdir -p "$dir"
{
  echo "rule burn"
  echo "  command = BATON_TOOL=ninja $baton burn --dur $dur --log $log --name ninja-\$name && touch \$out"
  echo
  all=""
  for i in $(seq 1 "$n"); do
    echo "build out/job$i: burn"
    echo "  name = job$i"
    all="$all out/job$i"
  done
  echo
  echo "build all: phony$all"
  echo "default all"
} > "$dir/build.ninja"
rm -rf "$dir/out" "$dir/.ninja_log" "$dir/.ninja_deps"
