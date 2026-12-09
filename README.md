<div align="center">

# Baton

**给并行 Coding Agent 用的 macOS（Apple Silicon）本机构建调度器**

让 4～8 个并行 Agent 共享一份全机并发预算，并在你打字时自动把编译压到 E 核，把 P 核留给编辑器。

[![macOS Apple Silicon](https://img.shields.io/badge/macOS-Apple%20Silicon-111827?logo=apple&logoColor=white)](#实机基准测试)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](#快速开始)
[![License: MIT](https://img.shields.io/badge/License-MIT-34D399.svg)](LICENSE)

[为什么需要 Baton](#为什么需要-baton) · [架构设计](#架构设计) · [实机基准测试](#实机基准测试) · [快速开始](#快速开始) · [工具兼容矩阵](#工具兼容矩阵) · [安全与卸载](#安全与卸载)

</div>

---

## 为什么需要 Baton

如果你习惯同时开 4～8 个 coding agent（Claude Code、Codex、Cursor 各自占一个 Git worktree），你大概率已经踩过这个坑：

Worktree 隔离了文件，但**没隔离 CPU 和内存**。每个 agent 跑的 `cargo build`、`make -j`、`ninja`、`go test ./...`、`./gradlew test` 都以为整台电脑归自己用，叠加起来就是 N × CPU 个重编译进程同时抢核。结果是一连串正反馈：

> **并发爆炸 → 内存打满开始 swap → 机身发烫降频 → IDE 输入卡顿 → Agent 等不到输出触发超时重试 → 越试越卡。**

现有做法各有明显短板：

| 方案 | 局限性 |
|---|---|
| Git worktree 管理工具 | 只隔离文件目录和端口，不管 CPU、内存和编译并发 |
| 手动给每个工具写死 `-j4` | 单个构建时白白浪费算力，开 6 个 agent 时依然是 `6 × 4 = 24` 线程打满 |
| 搬去云端沙箱跑构建 | 架构重、要改工作流、吃网络延迟和额外费用 |
| **Baton** | **贴在 OS 层的全机准入控制：跨厂商、零侵入、按系统压力与键鼠状态实时调度** |

---

## 核心特性

- **全机统一并发预算**：不管是原生支持 GNU Make 4.4 FIFO jobserver 的 `gmake` / `ninja` / `cargo`，还是不支持 jobserver 的 `go` / `gradle` / `mvn` / `jest` / `vitest` / `pytest` / `pnpm`，全部共用同一份 `Budget` 账本。jobserver 工具共享动态令牌池（精确到单个编译单元），非 jobserver 工具按公平份额领槽并自动注入并行上限参数。
- **对 Agent 友好的 FIFO 排队**：预算满时严格排队，并通过 unix socket 长连接往 `stderr` 推送结构化状态，agent 一眼就能看出自己在排队而不是进程卡死；排队中按 `Ctrl-C` 或超时断开，队列项立刻清理、绝不泄漏槽位。
- **人优先的 Apple Silicon P/E 核隔离（`--qos auto`）**：通过 CoreGraphics 监测键鼠空闲时间。只要你开始打字，立刻给活跃构建树打上外部 Darwin 后台策略（`PRIO_DARWIN_BG`），编译线程全部退守 **E 核**，把 **P 核** 让给 IDE；等你离开键盘 15 秒后，自动升回 P+E 全核满速跑完。
- **内存与热压力自适应（`--adaptive`）**：基于 macOS 内存压力（`kern.memorystatus_vm_pressure_level`）与 5 档热压力（`com.apple.system.thermalpressurelevel`），用 AIMD 算法高压减半、平稳线性恢复。缩容靠 daemon 自己从 FIFO 里回收 token，渐进生效，不杀任何正在跑的编译任务。
- **零包装进程 & Fail-Open**：shim 通过 `unix.Exec` 原地替换为真实二进制，不残留父进程、不破坏 TTY 与信号；daemon 用 `kqueue(EVFILT_PROC, NOTE_EXIT)` 毫秒级回收退出槽位。daemon 没开时默认原样放行，绝不会把构建卡坏。

---

## 长什么样

当预算已满、新的构建进入排队时，Agent 在终端里会看到清晰的进度提示：

```text
[baton] queued #1 behind cargo build (wt-auth) +1 more (active=2 queued=1)
[baton] admitted: go test ./internal/controller/ -count=1 (jobs=2 bg=true)
```

随时运行 `baton status --watch`，可以一眼看清整台机器的预算、压力、QoS 状态与队列：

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

## 架构设计

<p align="center">
  <img src="docs/architecture.svg" alt="Baton 架构总览" width="100%">
</p>

一条构建命令从触发到退出的完整生命周期：

1. **拦截与分流**：PATH 里的 shim 软链捕获调用，先由 `adapter` 分类——像 `go version`、`cargo --version` 这类只读查询直接 `unix.Exec` 透传，不打扰 daemon；嵌套调用（如 `make` 里调 `cargo`）检测到 `BATON_ACTIVE=1` 直接放行，避免自我死锁。
2. **准入与排队**：shim 通过 unix socket 发送 `acquire`。预算有余量时立刻放行；预算用满时保持长连接排队，实时把排队位置打到 `stderr`。
3. **注册退出监听与外部 QoS**：放行前，daemon 先对该 PID 注册 `kqueue(EVFILT_PROC, NOTE_EXIT)`，再按当前 Auto-QoS 状态从外部施加 `PRIO_DARWIN_BG`（外部策略会被子进程继承，且后续人离开键盘时可随时撤销升回全核）。
4. **原地执行**：shim 拿到准入许可后，剥离冲突参数（如 `gmake`/`ninja` 的 `-jN`）、注入 `MAKEFLAGS` 或并行上限（如 `go -p N`），最后 `unix.Exec` 原地替换成真实工具。
5. **毫秒级回收**：构建正常结束或被 `SIGKILL` 杀掉后，内核通过 `NOTE_EXIT` 立刻通知 daemon 释放槽位、唤醒队列下一位，并同步伸缩 FIFO token 池。

---

## 实机基准测试

测试环境：**Apple M2（4P + 4E，16GB），macOS 15.7.5**，`gmake 4.4.1`、`ninja 1.13.2`、`cargo 1.97.1`。

### 1. 三路并发构建合流（`gmake` + `ninja` + `cargo`，各传 `-j16`）

| 模式 | 总任务数 | 峰值并发 | 平均并发 |
|---|---:|---:|---:|
| 不受管 | 60 | **32**（16 + 16 + 8） | 6.89 |
| **Baton（`--budget 6`）** | 60 | **6**（严格 ≤ 预算） | 4.60 |

### 2. 8 线程满载下的前台响应延迟（`baton qos-bench`）

| 阶段 | E 核占用 | P 核占用 | 前台唤醒 p99 | 前台唤醒 max | 相对构建吞吐 |
|---|---:|---:|---:|---:|---:|
| 空闲（idle） | 31% | 16% | 288 µs | 11.1 ms | — |
| 普通构建 | 100% | **100%** | **8.86 ms** | **18.9 ms** | 100% |
| **Baton 后台（E 核）** | 100% | **14%** | **331 µs**（↓ 27×） | **863 µs** | 21% |

> **为什么默认做 Auto-QoS 而不是常驻 E 核？** 从最后这一列就能看出来：纯 E 核能把前台唤醒延迟拉回接近空闲水平，但编译吞吐只有全核的 21%。所以 Baton 采用「快降慢升」的迟滞策略——你在打字时优先保手感，你离开键盘去喝口水或等 agent 跑完时，自动释放全部 P+E 核。

完整的实验记录以及实测踩出的 4 个 macOS/XNU 底层细节（`int_darwinbg` vs `ext_darwinbg`、Darwin FIFO 的 `FIONREAD` 差异、`O_NONBLOCK` 注册 kqueue 等）见 [docs/poc-report.md](docs/poc-report.md)。

---

## 快速开始

### 1. 安装

要求：macOS（Apple Silicon）、Go 1.26+。如需 `make`/`ninja` 接入 FIFO jobserver，建议装 `brew install make ninja`（GNU Make ≥ 4.4，命令名为 `gmake`；Ninja ≥ 1.13）。

```bash
go install github.com/1yuxiangJ/Baton/cmd/baton@latest
```

或从源码编译：

```bash
git clone https://github.com/1yuxiangJ/Baton.git
cd Baton
go build -o bin/baton ./cmd/baton
```

### 2. 启动调度进程

```bash
# 推荐：自适应预算（AIMD）+ 人优先 Auto-QoS（默认 15s 无操作升回全核）
baton daemon --adaptive
```

### 3. 接入构建命令

**方式 A：透明 PATH shim（推荐，所有 Agent 终端自动生效）**

在 `~/.zshrc` 末尾加一行（幂等，只为本机已安装的工具建软链）：

```bash
eval "$(baton init zsh)"
```

**方式 B：先对单条命令试用（不改 PATH）**

```bash
baton exec -- cargo build
baton exec -- go test ./...
baton exec -- gmake -j16
```

---

## 工具兼容矩阵

| 工具 | 调度模式 | 参数/环境改写 | 自动透传的只读子命令 |
|---|---|---|---|
| `gmake` / `make` (≥4.4) | Jobserver | 剥离 `-jN`，注入 `MAKEFLAGS` | `--version`, `-h`, `-n` |
| `ninja` (≥1.13) | Jobserver | 剥离 `-jN`，注入 `MAKEFLAGS` | `--version`, `-h`, `-n` |
| `cargo` | Jobserver | 注入 `MAKEFLAGS`（Cargo 原生优先服从池子） | `--version`, `metadata`, `tree`, `fmt` 等 |
| `go` | Capped | 注入 `-p N` + `GOMAXPROCS=N` | `version`, `env`, `list`, `fmt`, `mod` 等 |
| `gradle` / `gradlew` | Capped | 注入 `--max-workers=N` | `-v`, `--version`, `-h` |
| `mvn` / `mvnw` | Capped | 仅在显式传 `-T` 时限流为 `-T N` | `-v`, `--version`, `-h` |
| `jest` / `vitest` | Capped | 注入 `--maxWorkers=N` | `-v`, `--version`, `-h` |
| `pytest` | Capped | 仅在显式传 `-n` 时限流为 `-n N` | `-V`, `--version`, `--co` |
| `npm` / `pnpm` / `yarn` | Capped | 命令级排队（最多占 2 槽）+ BG QoS | `-v`, `ls`, `view`, `config` 等 |
| `xcodebuild` | Capped | 注入 `-jobs N` | `-version`, `-list`, `-showsdks` |

---

## 常用命令速查

| 命令 | 说明 |
|---|---|
| `baton daemon [--budget N \| --adaptive] [--qos auto\|bg\|fg]` | 启动全机调度守护进程 |
| `baton status [--watch]` | 终端实时面板：预算、系统压力、运行中与排队中构建 |
| `baton init [zsh\|bash\|fish]` | 安装已存在工具的 shim 并输出幂等 `PATH` 配置 |
| `baton shim install \| list \| uninstall` | 手动管理 PATH shim 目录 |
| `baton exec [--fg] [--wait-timeout D] -- <cmd>` | 显式托管单条命令（`--fg` 豁免 E 核限制） |
| `baton ctl stats \| resize N \| qos auto\|bg\|fg` | JSON 状态查询、手动调预算、实时切所有构建的 QoS |
| `baton probe [--watch]` | 查看本机内存压力、热压力、键鼠空闲与每核利用率 |
| `baton qos-bench [--threads N] [--dur D]` | 在本机一键复现 P/E 核隔离与前台延迟对比测试 |

---

## 安全与卸载

- **最小权限**：全程普通用户权限运行，不需要 `sudo`，不触碰系统目录或内核参数。
- **只动受管进程**：`PRIO_DARWIN_BG` 仅作用于注册进 Baton 的构建进程树，绝不触碰浏览器、IDE 或其他用户应用；构建退出后策略自动失效。
- **运行文件干净**：仅在 `$TMPDIR/baton-<uid>/` 下存放 `jobserver.fifo` 与 `baton.sock`，daemon 退出自动清理；shim 默认放在 `~/.local/share/baton/shims`。
- **随时一键卸载**：

```bash
baton shim uninstall
# 然后删掉 ~/.zshrc 里的 `eval "$(baton init zsh)"` 即可彻底还原
```

---

## 目录结构与延伸文档

```text
cmd/baton/            CLI 入口与各子命令
internal/adapter/     工具分类、只读子命令放行、并发参数改写
internal/scheduler/   统一并发预算与 FIFO 准入队列
internal/jobserver/   可动态伸缩的 GNU Make 4.4 FIFO jobserver
internal/controller/  AIMD 自适应并发控制器
internal/qos/         Darwin 外部 PRIO_DARWIN_BG 与人优先迟滞状态机
internal/procwatch/   基于 kqueue EVFILT_PROC / NOTE_EXIT 的进程退出监听
internal/sysmon/      macOS sysctl、thermalpressurelevel、CoreGraphics 空闲与每核负载
internal/shim/        PATH shim 安装与防递归二进制解析
internal/ipc/         unix socket 控制协议与流式排队通知
experiments/          可复现的压测 fixture 与实验脚本
docs/                 调研笔记（research.md）、PoC 报告（poc-report.md）与架构图
```

- [docs/research.md](docs/research.md) — 立项前的技术调研与系统接口核验
- [docs/poc-report.md](docs/poc-report.md) — 完整 PoC 实验数据与 XNU 底层坑点记录

### Roadmap（v0.2 计划）

- [ ] FIFO token 泄漏定期对账与自动自愈（应对子进程被 `kill -9` 未归还 token）
- [ ] `baton service install/uninstall`（macOS `launchd` 后台托管，开机即用）
- [ ] Claude Code / Codex hook 集成（在排队提示和 `baton status` 中标注具体 Agent 会话名）
- [ ] Linux 移植（cgroup v2 + PSI 内存/CPU 压力信号）与 Homebrew tap

## License

[MIT](LICENSE)
