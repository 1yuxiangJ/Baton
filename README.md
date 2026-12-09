# Baton

**A machine-wide build scheduler for parallel coding agents on macOS (Apple Silicon).**

When you run 4–8 coding agents in parallel (Claude Code, Codex, Cursor, worktrees…), every `cargo build`, `make -j`, `ninja`, `go test`, or `gradle` assumes it owns the entire laptop. Together they spawn N×CPU compiler threads, push macOS into swap and thermal throttling, freeze your editor, and trigger agent timeout retries.

Baton puts a single **host-level admission controller** underneath all of them—no agent plugins, no vendor lock-in, no root privileges:

- **One shared concurrency budget**:
  - Tools that speak GNU Make 4.4's FIFO jobserver (`gmake`, `ninja 1.13+`, `cargo`) share one live, dynamically resizable token pool down to individual compilation units.
  - Non-jobserver tools (`go`, `gradle`, `mvn`, `jest`, `vitest`, `pytest`, `npm`/`pnpm`/`yarn`, `xcodebuild`) reserve fair-share slots from the same budget with parallelism flags (`-p`, `--max-workers`, `--maxWorkers`, …) injected automatically, while cheap queries (`go version`, `cargo --version`) bypass with zero overhead.
  - When the budget is full, extra builds queue in strict FIFO order and emit one-line progress (`[baton] queued #2 behind …`) to `stderr` so agents know they are waiting rather than hung.
- **Human-first Apple Silicon QoS (`--qos auto`)**: monitors keyboard/mouse idle time via CoreGraphics. The moment you start typing, Baton applies external Darwin background QoS (`PRIO_DARWIN_BG`) to active build trees—pinning them strictly to **Efficiency (E) cores** and leaving Performance (P) cores for your IDE. After inactivity (`--idle-after 15s`), builds seamlessly promote back to all P+E cores.
- **Adaptive pressure control (`--adaptive`)**: shrinks and grows the global budget via AIMD using macOS memory pressure (`kern.memorystatus_vm_pressure_level`) and 5-level thermal pressure (`com.apple.system.thermalpressurelevel`). Shrinking eats tokens gradually without killing any job.
- **Zero-wrapper, fail-open**: shims replace themselves via `unix.Exec` (no extra parent process, intact TTY/signals); the daemon tracks build exits in milliseconds via `kqueue(EVFILT_PROC, NOTE_EXIT)`. If the daemon isn't running, shims fail open and run builds directly.

---

## Architecture

```
  Claude Code / Codex / Cursor / Terminal tabs
        │  (transparent PATH shims: go, cargo, gmake, ninja, gradle, …)
        ▼
  ┌──────────────────────────┐    unix socket (queued -> granted)    ┌──────────────────────────┐
  │  baton shim (unix.Exec)  │ ────────────────────────────────────► │       baton daemon       │
  └──────────────────────────┘                                       │                          │
        │  execs real binary with:                                   │  • Unified Budget Queue  │
        │  - MAKEFLAGS=--jobserver-auth=fifo:...                     │  • Resizable FIFO Pool   │
        │  - -p N / --max-workers=N / stripped -jN                   │  • kqueue NOTE_EXIT      │
        ▼                                                            │  • AIMD (mem + thermal)  │
  Build Process Trees  ◄─────── external PRIO_DARWIN_BG ──────────── │  • Auto-QoS (HID idle)   │
        │                       (E-cores while typing,               └──────────────────────────┘
        │                        P+E full when idle)
        ▼
  Shared GNU Make FIFO Jobserver
```

---

## Benchmarks (Apple M2, 4P + 4E, 16 GB, macOS 15.7)

### 1. Three concurrent builds (`gmake` + `ninja` + `cargo`, each asked for `-j16`)

| Mode | Total Jobs | Peak Concurrency | Average Concurrency |
|---|---:|---:|---:|
| Unmanaged | 60 | **32** (16 + 16 + 8) | 6.89 |
| **Baton (`--budget 6`)** | 60 | **6** (strictly ≤ budget) | 4.60 |

### 2. Foreground responsiveness under 8-thread CPU load (`baton qos-bench`)

| Phase | E-cluster | P-cluster | Foreground wake p99 | Foreground wake max |
|---|---:|---:|---:|---:|
| Idle | 31% | 16% | 288 µs | 11.1 ms |
| Normal build | 100% | **100%** | **8.86 ms** | **18.9 ms** |
| **Baton BG (E-cores)** | 100% | **14%** | **331 µs** (27× lower) | **863 µs** |

Full PoC measurements and macOS/XNU findings (including `int_darwinbg` vs `ext_darwinbg`, Darwin FIFO `FIONREAD`, and `O_NONBLOCK` kqueue registration) are documented in [docs/poc-report.md](docs/poc-report.md).

---

## Quick Start

### Install

```bash
go install github.com/1yuxiangJ/Baton/cmd/baton@latest
```

Or build from source:

```bash
git clone https://github.com/1yuxiangJ/Baton.git
cd Baton
go build -o bin/baton ./cmd/baton
```

### Run the daemon

```bash
# Default: budget = ncpu, Auto-QoS (E-cores while active, P+E when idle >= 15s)
baton daemon --adaptive
```

### Enable transparent PATH shims (optional)

Add one line to `~/.zshrc` (only installed build tools are shimmed):

```bash
eval "$(baton init zsh)"
```

Or govern a single command explicitly without installing shims:

```bash
baton exec -- cargo build
baton exec -- go test ./...
```

### Inspect & control live

```bash
baton status --watch           # live budget, pressure, active & queued builds
baton ctl qos auto|bg|fg       # override P/E-core policy on all running builds
baton ctl resize 4             # manually adjust concurrency budget (non-adaptive)
baton probe --watch            # raw macOS memory/thermal/idle/per-core telemetry
baton qos-bench                # reproduce the P/E-core + foreground jitter benchmark
```

### Uninstall cleanly

```bash
baton shim uninstall
# and remove the `eval "$(baton init zsh)"` line from ~/.zshrc
```

Baton runs with regular user privileges, stores runtime state only in `$TMPDIR/baton-<uid>/` (cleaned on exit), and never modifies system files.

---

## Project Layout

```
cmd/baton/            CLI (daemon, status, init, shim, exec, ctl, probe, qos-bench)
internal/adapter/     tool classification, bypass rules, and concurrency flag rewriting
internal/scheduler/   unified concurrency budget + FIFO admission queue
internal/jobserver/   dynamically resizable GNU Make 4.4 FIFO jobserver
internal/controller/  AIMD adaptive concurrency controller
internal/qos/         Darwin external PRIO_DARWIN_BG & human-first hysteresis policy
internal/procwatch/   kqueue EVFILT_PROC / NOTE_EXIT process tracker
internal/sysmon/      macOS sysctl, thermalpressurelevel, CoreGraphics idle, CPU ticks
internal/shim/        PATH shim installation & recursion-safe binary resolution
internal/ipc/         unix socket control & streaming acquire protocol
experiments/          reproducible benchmark fixtures & scripts
docs/                 research notes & PoC report
```

## License

[MIT](LICENSE)
