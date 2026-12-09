# Baton

> 给并行 coding agent 用的 macOS 本机构建调度器（PoC 阶段）

同时开几个 agent（Claude Code / Codex / Cursor……）时，每个 agent 跑的 `cargo build`、`make -j`、`ninja` 都按「整台机器归我」来开并发，叠加起来就是 swap、发热降频和前台卡顿。Baton 在它们下面加一层**全机共享的准入控制**：

- **全局 jobserver**：一个由 daemon 托管的 GNU make fifo jobserver。make / ninja / cargo 原生就是它的客户端，所以能管到单个编译单元，而不只是整条命令。
- **自适应容量**：按 macOS 的内存压力和热压力，用 AIMD 动态伸缩 token 池。缩容靠 daemon 自己「吃掉」token，渐进生效，不杀进程。
- **E 核隔离**：构建进程树进入 Darwin 后台 QoS（`PRIO_DARWIN_BG`）。在 Apple Silicon 上它们只会跑在 E 核，P 核留给你的编辑器。

## 快速试用

```bash
go build -o bin/baton ./cmd/baton

bin/baton daemon --tokens 4            # 或 --adaptive
bin/baton exec -- gmake -j16           # -j16 会被剥掉，改走全局池
bin/baton exec -- cargo build
bin/baton exec -- ninja -C build
bin/baton ctl stats                    # 池子状态 + 系统信号
bin/baton ctl resize 1                 # 手动缩容
bin/baton probe --watch                # 内存/热压力、空闲时间、每核负载
bin/baton qos-bench                    # P/E 核分布 + 前台延迟对比
```

依赖：macOS on Apple Silicon、Go 1.26+、GNU make ≥ 4.4（`brew install make`，命令名是 `gmake`）、ninja ≥ 1.13。

## 目录

```
cmd/baton/            CLI（daemon / exec / ctl / probe / qos / 实验工具）
internal/jobserver/   fifo jobserver，支持运行时伸缩
internal/controller/  AIMD 自适应容量
internal/sysmon/      macOS 信号（sysctl、notify、CoreGraphics、host_processor_info）
internal/qos/         PRIO_DARWIN_BG 与进程树遍历
internal/ipc/         运行目录与 daemon 控制协议
experiments/          PoC 实验脚本与 fixture
docs/research.md      调研笔记
docs/poc-report.md    PoC 结论
```
