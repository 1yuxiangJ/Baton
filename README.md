<div align="center">

# Baton

**给并行 Coding Agent 用的 macOS（Apple Silicon）本机构建调度器**

[![macOS Apple Silicon](https://img.shields.io/badge/macOS-Apple%20Silicon-111827?logo=apple&logoColor=white)](#实测数据)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](#快速开始)
[![License: MIT](https://img.shields.io/badge/License-MIT-34D399.svg)](LICENSE)

</div>

同时开 4～8 个 coding agent（Claude Code / Codex / Cursor，多 worktree）时，每个 `cargo`、`make`、`ninja`、`go test`、`gradle` 都以为整台电脑归自己用，叠加起来就是 swap、发烫降频、IDE 卡顿和 agent 超时重试。

Baton 在 OS 层加了一套**全机共享的准入控制**，跨厂商、零侵入、不要 `sudo`：

- **统一并发预算 + FIFO 排队**：`gmake` / `ninja` / `cargo` 共享同一个可动态伸缩的 GNU Make 4.4 FIFO jobserver；`go` / `gradle` / `mvn` / `jest` / `vitest` / `pytest` / `npm` / `pnpm` / `xcodebuild` 从同一份预算按公平份额领槽并自动注入并发上限。预算满时严格排队，并把进度打到 `stderr`（`[baton] queued #1 behind ...`），让 agent 知道自己在等而不是卡死。
- **人优先 P/E 核隔离（`--qos auto`）**：监测键鼠空闲时间。打字时立刻对活跃构建树施加外部 `PRIO_DARWIN_BG`（锁在 **E 核**，把 **P 核** 留给 IDE）；离开键盘 15 秒后自动升回 P+E 全核。
- **压力自适应（`--adaptive`）**：基于 macOS 内存压力与 5 档热压力跑 AIMD 伸缩预算，缩容靠回收 FIFO token 平滑生效，不杀进程。
- **零包装进程 & Fail-Open**：shim 通过 `unix.Exec` 原地替换，daemon 用 `kqueue(NOTE_EXIT)` 毫秒级回收槽位；daemon 离线时默认原样放行。

---

## 架构

<p align="center">
  <img src="docs/architecture.svg" alt="Baton 架构总览" width="100%">
</p>

---

## 实测数据

测试环境：Apple M2（4P + 4E，16GB），macOS 15.7.5。

**1. 三路并发构建（`gmake` + `ninja` + `cargo`，各 `-j16`）**

| 模式 | 总任务 | 峰值并发 | 平均并发 |
|---|---:|---:|---:|
| 不受管 | 60 | **32**（16 + 16 + 8） | 6.89 |
| **Baton（`--budget 6`）** | 60 | **6**（严格 ≤ 预算） | 4.60 |

**2. 8 线程满载下的前台响应延迟（`baton qos-bench`）**

| 阶段 | E 核 | P 核 | 前台唤醒 p99 | 前台唤醒 max | 相对吞吐 |
|---|---:|---:|---:|---:|---:|
| 空闲 | 31% | 16% | 288 µs | 11.1 ms | — |
| 普通构建 | 100% | **100%** | **8.86 ms** | **18.9 ms** | 100% |
| **Baton 后台（E 核）** | 100% | **14%** | **331 µs**（↓ 27×） | **863 µs** | 21% |

纯 E 核吞吐只有全核的 21%，所以 Baton 默认用 Auto-QoS（操作时保手感，离开键盘后放全核）。完整数据与 XNU 底层细节见 [docs/poc-report.md](docs/poc-report.md)。

---

## 快速开始

> 要求：macOS（Apple Silicon）、Go 1.26+。如需 `make` / `ninja` 接入 FIFO 池，建议 `brew install make ninja`（GNU Make ≥ 4.4、Ninja ≥ 1.13）。

```bash
# 1. 安装
go install github.com/1yuxiangJ/Baton/cmd/baton@latest

# 2. 启动调度进程（AIMD 自适应 + Auto-QoS）
baton daemon --adaptive

# 3. 接入构建（二选一）
eval "$(baton init zsh)"        # 透明 PATH shim，写入 ~/.zshrc 即可全终端生效
baton exec -- cargo build       # 或不改 PATH，单条命令显式试用
```

### 常用命令

```bash
baton status --watch            # 实时面板：预算、压力、运行中与排队中构建
baton ctl qos auto|bg|fg        # 手动切换所有活跃构建树的 P/E 核策略
baton ctl resize 4              # 手动调整总预算（非 adaptive 模式）
baton probe --watch             # 查看内存/热压力、键鼠空闲与每核占用
baton qos-bench                 # 复现 P/E 核隔离与前台延迟测试
```

`baton status` 效果：

```text
Baton  [████████████]  budget 2/2 (fixed)  fifo 0/0  qos auto -> E-cores
Host   mem=normal (free 53%, swap 958/2048M)  thermal=nominal  idle=1.4s  load=2.05

Active (2):
  PID     MODE      SLOTS QOS  AGE     WORKDIR        COMMAND
  49700   jobserver 1     E    6.2s    wt-auth        cargo build
  49699   capped    1     E    4.8s    wt-api         go test ./...

Queued (1):
  POS  PID     WAIT    WORKDIR        COMMAND
  #1   49703   1.3s    wt-web         gmake -j16
```

---

## 工具支持

| 模式 | 工具 | 自动处理 |
|---|---|---|
| **Jobserver** | `gmake` / `make` (≥4.4)、`ninja` (≥1.13)、`cargo` | 剥离 `-jN`，注入 `MAKEFLAGS` 接入全局 FIFO |
| **Capped** | `go`、`gradle`、`mvn`、`jest`、`vitest`、`pytest`、`npm`/`pnpm`/`yarn`、`xcodebuild` | 按预算分槽，注入 `-p N` / `--max-workers` / `--maxWorkers` 等 |
| **Bypass** | `go version`、`cargo --version`、`pnpm -v`、`make -n` 等只读命令 | 零延迟直接透传，不进队列 |

---

## 安全与卸载

全程普通用户权限，不碰系统目录，运行时文件只放在 `$TMPDIR/baton-<uid>/`（daemon 退出自动删）；`PRIO_DARWIN_BG` 仅作用于受管构建树。随时一键卸载：

```bash
baton shim uninstall
# 再删掉 ~/.zshrc 里的 `eval "$(baton init zsh)"` 即可
```

更多细节：[调研笔记](docs/research.md) · [PoC 报告](docs/poc-report.md) · [MIT License](LICENSE)
