#!/usr/bin/env bash
# Generates a cargo workspace with N crates whose build scripts burn CPU and
# log to $BATON_LOG. Build scripts are jobs in cargo's scheduler, so their
# concurrency reflects how many jobserver tokens cargo obtained.
set -euo pipefail
dir="$(cd "$(dirname "$0")" && pwd)/cargo"
n="${1:-12}"
rm -rf "$dir"
mkdir -p "$dir"
members=""
for i in $(seq -w 1 "$n"); do
  c="c$i"
  members="$members\"$c\", "
  mkdir -p "$dir/$c/src"
  cat > "$dir/$c/Cargo.toml" <<EOF
[package]
name = "$c"
version = "0.1.0"
edition = "2021"
build = "build.rs"
EOF
  echo "pub fn id() -> &'static str { \"$c\" }" > "$dir/$c/src/lib.rs"
  cat > "$dir/$c/build.rs" <<'EOF'
use std::process::Command;
fn main() {
    // Re-run on every experiment run without `cargo clean`.
    println!("cargo:rerun-if-env-changed=BATON_RUN_ID");
    let baton = std::env::var("BATON_BIN").expect("BATON_BIN");
    let log = std::env::var("BATON_LOG").expect("BATON_LOG");
    let dur = std::env::var("BATON_DUR").unwrap_or_else(|_| "400ms".into());
    let name = format!("cargo-{}", std::env::var("CARGO_PKG_NAME").unwrap());
    let st = Command::new(baton)
        .args(["burn", "--dur", &dur, "--log", &log, "--name", &name])
        .env("BATON_TOOL", "cargo")
        .status()
        .expect("spawn burn");
    assert!(st.success());
}
EOF
done
cat > "$dir/Cargo.toml" <<EOF
[workspace]
resolver = "2"
members = [${members%, }]
EOF
echo "generated $n crates in $dir"
