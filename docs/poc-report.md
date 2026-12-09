# Baton PoC 验证报告

> 测试环境：Apple M2（4P + 4E，16GB），macOS 15.7.5，Go 1.26.6，GNU Make 4.4.1（`gmake`），Ninja 1.13.2，Cargo 1.97.1。

## 结论先行

**核心技术路径全部跑通，可行性成立**。同时 PoC 挖出了 4 个不实测根本踩不到的底层坑，直接决定了后续正式版的架构设计。

---

## 1. PoC-1：全局 FIFO jobserver（多工具共享 + 动态伸缩）

### 1.1 单工具接入（pool = 2，工具传 `-j16`）

协议规定每个客户端自带 1 个隐式 slot，因此期望峰值并发 = `1 + 2 = 3`。

| 工具 | 剥掉 `-j16`（受管） | 不剥 `-j16`（逃逸测试） | 结论 |
|---|---|---|---|
| `gmake` 4.4.1 | peak = **3**，avg = 2.72 | peak = **16**（警告 `resetting jobserver mode`） | 必须剥 `-jN` |
| `ninja` 1.13.2 | peak = **3**，avg = 2.74 | peak = **16**（无警告，直接覆盖 jobserver） | 必须剥 `-jN` |
| `cargo` 1.97.1 | peak = **3**，avg = 2.58 | peak = **3**（jobserver 优先，忽略 `-j16`） | 原生服从池子 |

### 1.2 三工具并行共享同一个池（make + ninja + cargo，各传 `-j16`）

| 模式 | 总 jobs | 峰值并发 | 平均并发 | BG 占比 |
|---|---|---|---|---|
| 不受管 | 60 | **33**（make 16 + ninja 16 + cargo 9） | 9.20 | 0/60 |
| Baton（pool = 4） | 60 | **7**（严格 ≤ 3 客户端 + 4 token） | 5.00 | 60/60 |

每个工具的独立峰值都被压到 5（1 隐式 + 4 池），且三者合计从未超过 7。

### 1.3 运行中动态缩容与扩容（`make`，130 × 300ms jobs）

第 3s 执行 `baton ctl resize 1`，第 7s 执行 `baton ctl resize 6`，每 500ms 桶内峰值并发：

```
0.0s - 3.0s  7 ███████   (1 + 6)
3.5s - 6.5s  2 ██        (1 + 1，无报错、无杀进程，一个桶内平滑收敛)
7.0s - 9.0s  7 ███████   (立即弹回 1 + 6)
9.5s         3 ███       (收尾)
```

---

## 2. PoC-2：系统信号读取

`baton probe` 实测全部可用，无需 root：

- `kern.memorystatus_vm_pressure_level`：正常（`1/2/4`）
- `kern.memorystatus_level`：可用内存百分比（如 `60%`）
- `vm.swapusage`：swap 已用 / 总量
- `com.apple.system.thermalpressurelevel`（`notify_get_state`）：5 档热压力（`0` nominal）
- `CGEventSourceSecondsSinceLastEventType`：用户键鼠空闲秒数（注：`ioreg IOHIDSystem` 在沙箱下不可见，CoreGraphics 方案更稳）
- `host_processor_info(PROCESSOR_CPU_LOAD_INFO)`：每核利用率（实测 M2 上 `cpu0..3` = E 核，`cpu4..7` = P 核）

注：`memory_pressure -S` 的模拟触发需要 root（`kern.memorypressure_manual_trigger: EPERM`），AIMD 控制器通过单元测试覆盖全部状态转移。

---

## 3. PoC-3：Darwin 后台 QoS（E 核隔离 + 前台延迟 + 动态切换）

### 3.1 8 线程满载对比（`baton qos-bench --dur 5s`）

| 阶段 | E 核均值 | P 核均值 | 前台唤醒 p50 | 前台唤醒 p99 | 前台唤醒 max | 构建吞吐（iters） |
|---|---|---|---|---|---|---|
| `idle` | 31% | 16% | 271µs | 288µs | 11.1ms | — |
| `normal` | **100%** | **100%** | 312µs | **8.86ms** | **18.9ms** | 269,545（100%） |
| `background` | **100%** | **14%** | 284µs | **331µs** | **863µs** | 55,827（21%） |

- BG 模式下 P 核占用从 100% 降到 14%（与空闲底噪一致），前台唤醒 p99 延迟下降 **27 倍**（8.86ms → 331µs）。
- 代价同样明显：纯 E 核吞吐只有全核的 **21%**，所以 BG 不能常开，必须与「用户是否在操作」联动。

### 3.2 端到端动态切换（`baton daemon` + `baton exec` + `baton ctl qos`）

8 线程构建运行期间实时切换 QoS，每核占用变化：

```
[exec bg]  cpu=[100 100 100 100   6   2   2   0]   <- 启动即落 E 核
[ctl fg]   cpu=[100 100 100 100 100 100 100 100]   <- 实时升回全核
[ctl bg]   cpu=[100 100 100 100  13   8   0   2]   <- 实时压回 E 核
```

---

## 4. PoC 挖出的 4 个底层坑（关键收获）

1. **XNU 的 `int_darwinbg` vs `ext_darwinbg`（最重要）**
   - 进程对自己调用 `setpriority(PRIO_DARWIN_PROCESS, 0, PRIO_DARWIN_BG)` 设置的是 `TASK_POLICY_INTERNAL`，**任何外部进程（包括 `taskpolicy -B`）都无法撤销**，构建会被永久锁死在 E 核。
   - 改由 daemon 在 `attach` 时从外部对 shim PID 设置 BG（`TASK_POLICY_EXTERNAL`）：不仅子进程 `fork` 后自动继承，而且 daemon 随时可以 `SetTreeBackground(pid, false)` 升回 P+E 核。PoC 已改为该架构并验证通过。

2. **Darwin FIFO 上 `O_RDWR` 的 `FIONREAD` 永远返回 0**
   - 必须拆成两个 fd：`O_RDONLY|O_NONBLOCK` 负责读 token 与 `FIONREAD`，`O_WRONLY` 负责写 token 并防止 EOF。

3. **Go 的 `os.OpenFile` 打开 FIFO 必须带 `O_NONBLOCK`**
   - 否则 fd 不会注册进 Go runtime 的 kqueue poller，`SetReadDeadline` 无效，读操作会卡死在阻塞 syscall 里。

4. **客户端隐式 slot 上限**
   - jobserver 只能控制单个构建内部的额外并发，N 个客户端同时跑至少会占 N 个隐式 slot。下一阶段给不支持 jobserver 的工具（`go` / `gradle` / `jest`）加**命令级排队**时，同时也把并发客户端总数管住，就能把总并发严格压到目标值。

---

## 5. 下一阶段（MVP）路线

PoC 已经把最危险的底层假设全部验证完，后续可以直接按这个顺序做正式版：

1. **自动人优先（Auto-QoS）**：daemon 周期读 `UserIdle`，人在打字（如 `< 10s`）时自动把活跃构建树切 BG，离开后切回全核。
2. **命令级准入队列 + 并发参数注入**：接管不支持 jobserver 的工具（`go build/test`、`gradle`、`mvn`、`jest/vitest`、`pytest`、`pnpm`），排队时往 stderr 输出结构化进度给 agent 看。
3. **透明 shim 目录（`baton init`）**：类似 `mise/asdf` 的 PATH shim，并支持 Claude Code / Codex hook 透传 agent 身份与 worktree 名称。
4. **token 泄漏对账 + `baton status` TUI**。
