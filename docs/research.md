# Baton 调研笔记（PoC 前置）

> 环境：MacBook Air M2（4P + 4E，16GB），macOS 15.7.5，Go 1.26.6，GNU Make 4.4.1（`gmake`），Ninja 1.13.2，Cargo 1.97.1。

## 1. 问题定义

多个 coding agent 并行时，每个构建工具都按「整机归我」来开并发：`cargo` 默认 `-j ncpu`，`gmake -j`、ninja 默认 `ncpu+2`，jest/gradle/go test 同理。N 个 agent 叠加后实际并发 ≈ N × ncpu，结果是 swap、热降频、前台卡顿、agent 超时重试的正反馈。

Baton 要做的是**全机共享的准入控制**：一个全局并发预算 + 按系统压力自适应 + 前台优先。

## 2. 关键技术事实

### 2.1 GNU jobserver（fifo 模式）

- Make 4.4+ 在 POSIX 上默认用命名管道：`MAKEFLAGS=" -j4 --jobserver-auth=fifo:/path"`（本机实测格式）。
- 协议：每个客户端自带 **1 个隐式 slot**，额外并发需从 FIFO `read` 1 字节拿 token，结束后**原样写回同一字节**。退出前必须归还所有借到的 token，隐式 slot 不归还。
- 推论：全局实际并发上限 = `活跃客户端数 + 池中 token 数`。所以 token 池只能管「每个构建内部」的并发，**客户端数本身要靠命令级排队来限**（这正是 shim/daemon 的职责）。
- 多个 `MAKEFLAGS` 中的 `--jobserver-auth`，只认最后一个。
- 子 make 遇到显式 `-jN` 会 `resetting jobserver mode`，脱离全局池 → shim 必须剥掉 `-jN`。

### 2.2 各工具作为 jobserver 客户端

| 工具 | fifo 客户端 | 备注 |
|---|---|---|
| GNU make 4.4+ | ✅ | `-jN` 会脱离池，需剥离 |
| cargo / rustc（jobserver crate） | ✅ | 继承到 jobserver 时优先用它，`-j` 被忽略 |
| ninja 1.13+ | ✅（仅 fifo） | 只当客户端；pipe 模式会被忽略并警告 |
| go build / go test | ❌ | 走命令级排队 + `-p N` / `GOMAXPROCS` |
| gradle / mvn | ❌ | `org.gradle.workers.max` / `-T` |
| jest / vitest / pytest-xdist | ❌ | `--maxWorkers` / `-n` |

以上 make/cargo/ninja 的行为**需要在本机实测确认**（PoC-1 的任务）。

### 2.3 用 daemon 托管 FIFO 并动态伸缩

- daemon `mkfifo` 后以 `O_RDWR` 持有，保证没有客户端时 FIFO 也不会 EOF。
- **扩容**：往 FIFO 写 k 个 token。
- **缩容**：daemon 自己从 FIFO 读走 k 个 token（「吃掉」）。如果此刻 token 都在客户端手里，读会阻塞，直到有 job 结束归还——缩容天然是「渐进生效、不杀进程」的。
- **观测**：`ioctl(FIONREAD)` 能拿到 FIFO 中可用 token 数 → `in_use = capacity - available`，不用侵入客户端。
- 需要实测：macOS 上 FIFO 的 `O_RDWR` 打开语义、Go runtime 对 FIFO fd 的 kqueue 轮询与 deadline 取消。

### 2.4 系统信号（macOS）

| 信号 | 接口 | 本机实测 |
|---|---|---|
| 内存压力 | `sysctl kern.memorystatus_vm_pressure_level`（1 正常 / 2 警告 / 4 危险） | `1` |
| 可用内存百分比 | `sysctl kern.memorystatus_level` | `59` |
| swap | `sysctl vm.swapusage` | used 974M / 2048M |
| 热压力 | `notify_get_state("com.apple.system.thermalpressurelevel")`（0 nominal / 1 moderate / 2 heavy / 3 trapping / 4 sleeping），比 `NSProcessInfo.thermalState` 更细 | `0` |
| 用户空闲 | `CGEventSourceSecondsSinceLastEventType`（CoreGraphics，cgo）；`ioreg IOHIDSystem` 在沙箱内不可见 | 待测 |
| 每核负载 | `host_processor_info(PROCESSOR_CPU_LOAD_INFO)`（cgo），M2 上 cpu0-3 = E 核、cpu4-7 = P 核 | 待测 |
| 压力模拟 | `memory_pressure -S -l warn|critical`（不真正分配内存） | 待测（可能需 root） |

### 2.5 前后台 QoS（Apple Silicon 的 P/E 核）

- `setpriority(PRIO_DARWIN_PROCESS, pid, PRIO_DARWIN_BG)`（`taskpolicy -b [-p pid]` 是它的前端）：降 CPU 优先级 + I/O 节流，在 Apple Silicon 上**只调度到 E 核**。
- 子进程继承该策略 → shim 只需在 `exec` 真正的工具前把**自己**设成 BG，整棵构建进程树就都在 E 核上。
- 对已运行进程（用户回到前台/离开时动态切换）：`setpriority` 只作用于单个进程，需要遍历进程树逐个设置。需要实测：能否对同用户的其他进程设置、能否撤销（设回 0）。

## 3. PoC 范围

| # | 验证什么 | 成功标准 |
|---|---|---|
| PoC-1 | 全局 FIFO jobserver：gmake / cargo / ninja 并行接入同一个池 | 多个构建同时跑，观测到的峰值并发 ≤ 客户端数 + 池大小 |
| PoC-1b | 动态缩容 / 扩容 | 运行中把池从 6 缩到 1，并发随 job 结束逐步下降；扩回后回升 |
| PoC-2 | 系统信号读取 | 内存压力、热压力、空闲时间、每核负载都能在 Go 里读到 |
| PoC-3 | BG QoS 把负载挪到 E 核 | 8 线程烧 CPU：普通模式 P 核满载；BG 模式负载集中在 E 核；前台调度抖动明显下降 |
| PoC-4 | 端到端雏形 | `baton daemon` + 多个 `baton exec -- <tool>` 并行，全局上限生效、自动剥 `-jN`、BG QoS 生效 |

刻意不在 PoC 里做：unix socket 协议、命令级排队、agent 身份识别、TUI、菜单栏。

## 4. 已知风险

- **嵌套死锁**：make → cargo → make 的嵌套调用如果每层都被 shim 拦截排队，会自己等自己。用环境变量（如 `BATON_DEPTH`）标记，只在最外层排队。
- **客户端崩溃丢 token**：客户端被 `kill -9` 时借走的 token 不会归还，池会悄悄变小。make 自己也有这个问题；daemon 可定期用「活跃客户端数 + FIONREAD」对账来补 token。
- **daemon 挂掉**：shim 必须 fail-open（daemon 不在就直接 exec 原命令）。
- **BG 太狠**：纯 E 核构建在用户离开时是浪费，所以 QoS 要跟空闲检测联动，离开时切回正常。
