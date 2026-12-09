<div align="center">

<h1>Baton</h1>

<p><strong>给并行 Coding Agent 用的 macOS（Apple Silicon）本机构建调度器</strong></p>

<p>
  <a href="https://github.com/1yuxiangJ/Baton/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/1yuxiangJ/Baton/ci.yml?branch=main&style=flat-square&label=CI" alt="CI"></a>
  <img src="https://img.shields.io/badge/macOS-Apple%20Silicon-1D1D1F?style=flat-square&logo=apple&logoColor=white" alt="macOS Apple Silicon">
  <img src="https://img.shields.io/badge/Go-1.26+-0071E3?style=flat-square&logo=go&logoColor=white" alt="Go 1.26+">
  <img src="https://img.shields.io/badge/License-MIT-34C759?style=flat-square" alt="MIT License">
</p>

<p>同时开 4～8 个 Agent（Claude Code / Codex / Cursor）时，每个构建工具都以为整台电脑归自己用。<br/>
Baton 在 OS 层提供<strong>全机共享的准入控制</strong>：统一并发预算、按压力自适应、打字时自动退守 E 核。</p>

</div>

<br/>

<p align="center">
  <img src="docs/architecture.svg" alt="Baton 架构总览" width="100%">
</p>

<br/>

## 核心能力

#### 统一并发预算与优先级排队
`gmake`、`ninja`、`cargo` 共享可动态伸缩的 GNU Make 4.4 FIFO jobserver（子进程被 `kill -9` 泄漏的 token 会自动对账自愈）；`go`、`gradle`、`mvn`、`jest`、`pnpm` 等按公平份额领槽并自动注入并发上限。预算满时排队并向 `stderr` 推送进度，同时自动识别调用方（`claude` / `codex` / `cursor` / `human`）与 Git `仓库@分支`，**你自己在终端敲的构建自动排在后台 Agent 前面**。

#### 人优先 P/E 核隔离 · `--qos auto`
通过 CoreGraphics 监测键鼠空闲。打字时立刻对活跃构建树施加外部 `PRIO_DARWIN_BG`，将编译压至 **E 核**、把 **P 核** 留给 IDE；离开键盘 15s 后自动升回 P+E 全核。

#### 内存与热压力自适应 · `--adaptive`
基于 macOS 内存压力与 5 档热压力运行 AIMD 动态伸缩预算。缩容靠 daemon 主动回收 FIFO token，渐进生效、不杀任何编译进程。

#### 零包装进程与 Fail-Open
PATH shim 通过 `unix.Exec` 原地替换，不残留父进程；daemon 用 `kqueue(NOTE_EXIT)` 毫秒级回收槽位，<kbd>Ctrl</kbd>+<kbd>C</kbd> 断连即刻取消排队。daemon 离线时默认原样放行。

<br/>

## 实测效果

测试环境：`Apple M2 (4P + 4E, 16GB)` · `macOS 15.7.5`

#### 三路并发构建（`gmake` + `ninja` + `cargo`，各传 `-j16`）

| 模式 | 峰值并发 | 可视化对比 | 平均并发 |
|---|---:|---|---:|
| 不受管 | **32** | `████████████████` | 6.89 |
| **Baton（`--budget 6`）** | **6** | `███` | 4.60 |

#### 8 线程满载下的前台响应延迟（`baton qos-bench`）

| 阶段 | E 核 / P 核 | 前台唤醒 p99 | 延迟对比 | 相对吞吐 |
|---|---|---:|---|---:|
| 空闲 | 31% / 16% | `288 µs` | `▏` | — |
| 普通构建 | 100% / **100%** | **`8.86 ms`** | `████████████████` | 100% |
| **Baton 后台（E 核）** | 100% / **14%** | **`331 µs`**（↓ 27×） | `▏` | 21% |

> [!NOTE]
> 纯 E 核吞吐只有全核的 21%，因此 Baton 默认开启 **Auto-QoS**：操作时保前台手感，停手后自动放开全核。完整实验记录与 XNU 底层细节见 [docs/poc-report.md](docs/poc-report.md)。

<br/>

## 快速开始

> [!TIP]
> 仅需 `macOS (Apple Silicon)`（Homebrew 安装无需 Go 环境）。如需 `make` / `ninja` 接入 FIFO 池，建议同时装 `brew install make ninja`（GNU Make ≥ 4.4、Ninja ≥ 1.13）。

```bash
# 1. 安装（推荐 Homebrew，也支持 go install github.com/1yuxiangJ/Baton/cmd/baton@latest）
brew install 1yuxiangJ/tap/baton

# 2. 启动调度进程（二选一：后台托管，或前台运行）
baton service install           # 推荐：用户级 launchd，日志在 ~/Library/Logs/baton.log
baton daemon --adaptive         # 或前台运行

# 3. 无感接入所有终端与 Agent（写入 ~/.zshrc）
eval "$(baton init zsh)"
```

不想修改 `PATH` 时，也可以直接对单条命令试用：

```bash
baton exec -- cargo build
baton exec -- go test ./...
```

### 实时面板与常用命令

```text
Baton  [████████████]  budget 2/2 (adaptive)  fifo 0/0  qos auto -> E-cores
Host   mem=normal (free 53%, swap 958/2048M)  thermal=nominal  idle=1.4s  load=2.05

Active (2):
  PID     AGENT       MODE      SLOTS QOS  AGE     REPO@BRANCH        COMMAND
  49700   claude      jobserver 1     E    6.2s    app@wt-auth        cargo build
  49699   codex       capped    1     E    4.8s    app@wt-api         go test ./...

Queued (2):
  POS  PID     AGENT       PRIO WAIT    REPO@BRANCH        COMMAND
  #1   49710   human       high 0.4s    app@main           go test ./pkg/auth
  #2   49703   cursor      norm 1.3s    app@wt-web         gmake -j16
```

```bash
baton status --watch            # 实时查看预算、压力、运行中与排队中构建
baton service status | logs     # 查看 launchd 后台服务状态与日志
baton ctl qos auto|bg|fg        # 手动切换所有活跃构建树的 P/E 核策略
baton ctl resize 4              # 手动调整总预算（非 adaptive 模式）
baton probe --watch             # 查看内存/热压力、键鼠空闲与每核占用
baton qos-bench                 # 复现 P/E 核隔离与前台延迟基准测试
```

<br/>

## 工具支持

| 调度模式 | 覆盖工具 | 自动处理 |
|---|---|---|
| **Jobserver** | `gmake` / `make` (≥4.4)、`ninja` (≥1.13)、`cargo` | 剥离 `-jN`，注入 `MAKEFLAGS` 接入全局 FIFO |
| **Capped** | `go`、`gradle`、`mvn`、`jest`、`vitest`、`pytest`、`npm`/`pnpm`/`yarn`、`xcodebuild` | 按预算分槽，注入 `-p N` / `--max-workers` / `--maxWorkers` |
| **Bypass** | `go version`、`cargo --version`、`pnpm -v`、`make -n` 等只读命令 | 零延迟直接透传，不进队列 |

<br/>

## 安全与卸载

> [!IMPORTANT]
> 全程普通用户权限（无 `sudo`），不碰系统目录；运行时文件仅存放在 `$TMPDIR/baton-<uid>/`（daemon 退出自动删）；`PRIO_DARWIN_BG` 仅作用于注册进 Baton 的构建树。

```bash
baton service uninstall         # 如果装了后台服务
baton shim uninstall
brew uninstall baton            # 如果通过 Homebrew 安装
# 再删掉 ~/.zshrc 里的 `eval "$(baton init zsh)"` 即可彻底还原
```

---

<div align="center">
  <a href="docs/research.md">调研笔记</a> ·
  <a href="docs/poc-report.md">PoC 报告</a> ·
  <a href="LICENSE">MIT License</a>
</div>
