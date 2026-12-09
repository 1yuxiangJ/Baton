# Baton

**给并行 coding agent 用的 macOS（Apple Silicon）本机构建调度器。**

同时开 4～8 个 coding agent（Claude Code、Codex、Cursor、多 worktree……）时，每个 `cargo build`、`make -j`、`ninja`、`go test`、`gradle` 都默认「整台电脑归我用」。叠加起来就是 N×CPU 个编译线程互相抢核，MacBook 很快开始 swap、发热降频、编辑器卡死，agent 等不到结果还会超时重试，越试越卡。

Baton 在所有构建工具下面加了一层**全机共享的准入控制**——不依赖任何 agent 插件、不绑死某家厂商、不需要 `sudo`：

- **全机统一并发预算**：
  - 原生支持 GNU Make 4.4 FIFO jobserver 的工具（`gmake`、`ninja 1.13+`、`cargo`）共享同一个运行时可伸缩的 token 池，粒度精确到单个编译单元。
  - 不支持 jobserver 的工具（`go`、`gradle`、`mvn`、`jest`、`vitest`、`pytest`、`npm`/`pnpm`/`yarn`、`xcodebuild`）从同一份预算里按公平份额领槽，并自动注入并发上限参数（如 `-p N`、`--max-workers=N`、`--maxWorkers=N`）；像 `go version`、`cargo --version` 这类无害查询直接透传、零延迟。
  - 预算用满时严格 FIFO 排队，并向 `stderr` 输出一行结构化进度（`[baton] queued #2 behind …`），让 agent 知道自己在排队而不是卡死。
- **人优先的 Apple Silicon QoS（`--qos auto`）**：通过 CoreGraphics 读取键鼠空闲时间。只要你一开始打字或动鼠标，Baton 立刻给活跃构建树打上外部 Darwin 后台策略（`PRIO_DARWIN_BG`），把编译进程全压到 **E 核**，把 **P 核** 留给你的编辑器；等你停手超过阈值（默认 `--idle-after 15s`），再自动升回全核满速跑完。
- **系统压力自适应（`--adaptive`）**：基于 macOS 内存压力（`kern.memorystatus_vm_pressure_level`）和 5 档热压力（`com.apple.system.thermalpressurelevel`）跑 AIMD 动态伸缩预算。缩容靠 daemon 自己「吃掉」FIFO 里的 token，渐进生效、不杀进程。
- **零包装进程、默认 Fail-Open**：shim 通过 `unix.Exec` 原地替换成真实命令（不残留父进程，TTY 和信号语义完全不变），daemon 用 `kqueue(EVFILT_PROC, NOTE_EXIT)` 毫秒级感知构建退出回收槽位；daemon 没开或重启时直接放行，绝不卡死你的构建。

---

## 架构

```
  Claude Code / Codex / Cursor / 终端标签页
        │  （透明 PATH shim：go, cargo, gmake, ninja, gradle, …）
        ▼
  ┌──────────────────────────┐    unix socket (queued -> granted)    ┌──────────────────────────┐
  │  baton shim (unix.Exec)  │ ────────────────────────────────────► │       baton daemon       │
  └──────────────────────────┘                                       │                          │
        │  原地 exec 真实构建工具：                                     │  • 统一预算与 FIFO 队列   │
        │  - 注入 MAKEFLAGS=--jobserver-auth=fifo:...                │  • 可动态伸缩 FIFO 池     │
        │  - 注入 -p N / --max-workers=N / 剥离 -jN                  │  • kqueue NOTE_EXIT 回收  │
        ▼                                                            │  • AIMD 自适应（内存+热） │
  构建进程树  ◄─────────── 外部 PRIO_DARWIN_BG ────────────────────── │  • Auto-QoS（键鼠空闲）   │
        │                  （人在操作 → 锁 E 核，                     └──────────────────────────┘
        │                   人离开   → 放开 P+E 全核）
        ▼
  全机共享 GNU Make FIFO Jobserver
```

---

## 实测数据（Apple M2，4P + 4E，16GB，macOS 15.7）

### 1. 三路并发构建（`gmake` + `ninja` + `cargo`，各传 `-j16`）

| 模式 | 总任务数 | 峰值并发 | 平均并发 |
|---|---:|---:|---:|
| 不受管 | 60 | **32**（16 + 16 + 8） | 6.89 |
| **Baton（`--budget 6`）** | 60 | **6**（严格 ≤ 预算） | 4.60 |

### 2. 8 线程满载下的前台响应延迟（`baton qos-bench`）

| 阶段 | E 核均值 | P 核均值 | 前台唤醒 p99 | 前台唤醒 max |
|---|---:|---:|---:|---:|
| 空闲（idle） | 31% | 16% | 288 µs | 11.1 ms |
| 普通构建 | 100% | **100%** | **8.86 ms** | **18.9 ms** |
| **Baton 后台（E 核）** | 100% | **14%** | **331 µs**（下降 27 倍） | **863 µs** |

完整实验数据以及实测踩出来的 macOS/XNU 底层坑（包括 `int_darwinbg` vs `ext_darwinbg`、Darwin FIFO 上 `FIONREAD` 的行为差异、Go `O_NONBLOCK` 注册 kqueue 等）见 [docs/poc-report.md](docs/poc-report.md)。

---

## 快速上手

### 安装

```bash
go install github.com/1yuxiangJ/Baton/cmd/baton@latest
```

或从源码编译：

```bash
git clone https://github.com/1yuxiangJ/Baton.git
cd Baton
go build -o bin/baton ./cmd/baton
```

### 启动 daemon

```bash
# 默认：budget = CPU 核数，Auto-QoS（操作时压 E 核，空闲 15s 后放开全核）
baton daemon --adaptive
```

### 开启透明 PATH shim（可选）

在 `~/.zshrc` 里加一行即可（只会为本机实际已安装的构建工具建软链）：

```bash
eval "$(baton init zsh)"
```

不想配全局 shim 的话，也可以对单条命令显式使用：

```bash
baton exec -- cargo build
baton exec -- go test ./...
```

### 实时查看与控制

```bash
baton status --watch           # 实时查看预算、压力、运行中与排队中的构建
baton ctl qos auto|bg|fg       # 手动切换所有活跃构建树的 P/E 核策略
baton ctl resize 4             # 手动调整总并发预算（非 adaptive 模式）
baton probe --watch            # 查看 macOS 内存/热压力、空闲秒数与每核占用
baton qos-bench                # 复现 P/E 核隔离与前台唤醒延迟基准测试
```

### 干净卸载

```bash
baton shim uninstall
# 然后删掉 ~/.zshrc 里的 `eval "$(baton init zsh)"` 即可
```

Baton 全程以普通用户权限运行，运行时文件只放在 `$TMPDIR/baton-<uid>/`（daemon 退出自动清理），不改任何系统文件。

---

## 目录结构

```
cmd/baton/            CLI（daemon, status, init, shim, exec, ctl, probe, qos-bench）
internal/adapter/     工具分类、无害子命令放行、并发参数改写
internal/scheduler/   全机统一并发预算与 FIFO 准入队列
internal/jobserver/   可运行时动态伸缩的 GNU Make 4.4 FIFO jobserver
internal/controller/  AIMD 自适应并发控制器
internal/qos/         Darwin 外部 PRIO_DARWIN_BG 与人优先迟滞状态机
internal/procwatch/   基于 kqueue EVFILT_PROC / NOTE_EXIT 的进程退出监听
internal/sysmon/      macOS sysctl、thermalpressurelevel、CoreGraphics 空闲与每核负载
internal/shim/        PATH shim 管理与防递归二进制解析
internal/ipc/         unix socket 控制协议与流式排队通知
experiments/          可复现的压测 fixture 与实验脚本
docs/                 前置调研笔记与 PoC 验证报告
```

## License

[MIT](LICENSE)
