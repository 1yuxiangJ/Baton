<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/hero-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/hero-light.svg" />
    <img alt="Baton — 给并行 Coding Agent 用的 macOS 本机构建调度器" src="./docs/assets/hero-dark.svg" width="100%" />
  </picture>
</p>

<p align="center">
  <a href="https://github.com/1yuxiangJ/Baton/actions/workflows/ci.yml"><img src="https://github.com/1yuxiangJ/Baton/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>&nbsp;
  <img src="https://img.shields.io/badge/macOS-Apple%20Silicon-21262D?style=flat-square&labelColor=161B22&logo=apple&logoColor=white" alt="macOS Apple Silicon" />&nbsp;
  <img src="https://img.shields.io/badge/Go-1.26%2B-21262D?style=flat-square&labelColor=161B22&logo=go&logoColor=00ADD8" alt="Go 1.26+" />&nbsp;
  <a href="https://github.com/1yuxiangJ/homebrew-tap"><img src="https://img.shields.io/badge/Homebrew-1yuxiangJ%2Ftap-21262D?style=flat-square&labelColor=161B22&logo=homebrew&logoColor=FBB040" alt="Homebrew Tap" /></a>&nbsp;
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-21262D?style=flat-square&labelColor=161B22&logoColor=3FB950" alt="MIT License" /></a>
</p>

<p align="center">
  <a href="#架构总览">架构总览</a> ·
  <a href="#核心能力">核心能力</a> ·
  <a href="#实测效果">实测效果</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#实时面板与常用命令">实时面板</a> ·
  <a href="#工具支持">工具支持</a> ·
  <a href="#安全与卸载">安全与卸载</a>
</p>

---

## 架构总览

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/architecture-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/architecture.svg" />
    <img alt="Baton 系统架构总览" src="./docs/architecture-dark.svg" width="100%" />
  </picture>
</p>

---

## 核心能力

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/feat-budget-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/feat-budget-light.svg" />
    <img alt="统一并发预算与优先级排队" src="./docs/assets/feat-budget-dark.svg" width="49%" />
  </picture>&nbsp;<picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/feat-qos-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/feat-qos-light.svg" />
    <img alt="人优先 P/E 核隔离" src="./docs/assets/feat-qos-dark.svg" width="49%" />
  </picture>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/feat-adaptive-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/feat-adaptive-light.svg" />
    <img alt="内存与热压力自适应" src="./docs/assets/feat-adaptive-dark.svg" width="49%" />
  </picture>&nbsp;<picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/feat-exec-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/feat-exec-light.svg" />
    <img alt="零包装进程与 Fail-Open" src="./docs/assets/feat-exec-dark.svg" width="49%" />
  </picture>
</p>

---

## 实测效果

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/bench-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/bench-light.svg" />
    <img alt="Baton 实测基准对比图表" src="./docs/assets/bench-dark.svg" width="100%" />
  </picture>
</p>

<details>
<summary><b>展开查看完整基准数据表</b></summary>

#### 三路并发构建（`gmake` + `ninja` + `cargo`，各传 `-j16`）

| 模式 | 峰值并发 | 平均并发 | 说明 |
| :--- | :---: | :---: | :--- |
| 不受管 | `32` | `6.89` | 三路各自打满 `-j16`，CPU 争抢与内存抖动明显 |
| **Baton（`--budget 6`）** | **`6`** | **`4.60`** | 峰值严格封顶于全局预算（**↓ 81%**） |

#### 8 线程满载下的前台响应延迟（`baton qos-bench`）

| 阶段 | E 核 / P 核占用 | 前台唤醒 p99 | 相对吞吐 |
| :--- | :---: | :---: | :---: |
| 空闲基线 | `31% / 16%` | `288 µs` | — |
| 普通构建 | `100% / 100%` | `8.86 ms` | `100%` |
| **Baton 后台（E 核）** | `100% / 14%` | **`331 µs`**（**↓ 27×**） | `21%` |

</details>

> [!NOTE]
> 纯 E 核吞吐只有全核的 21%，因此 Baton 默认开启 **Auto-QoS**：操作键盘鼠标时立刻保护前台流畅度，离开 15s 后自动升回全核跑满吞吐。完整实验记录与 XNU 底层机制见 [docs/poc-report.md](docs/poc-report.md)。

---

## 快速开始

> [!TIP]
> 仅需 `macOS (Apple Silicon)`（Homebrew 安装无需 Go 环境）。如需 `make` / `ninja` 接入全局 FIFO 池，建议同时安装 `brew install make ninja`（GNU Make ≥ 4.4、Ninja ≥ 1.13）。

#### ![Step 1](https://img.shields.io/badge/Step%201-安装%20Baton-0071E3?style=flat-square&labelColor=161B22)

```bash
brew install 1yuxiangJ/tap/baton
# 或通过 Go 安装：go install github.com/1yuxiangJ/Baton/cmd/baton@latest
```

#### ![Step 2](https://img.shields.io/badge/Step%202-启动调度服务-0071E3?style=flat-square&labelColor=161B22)

```bash
baton service install           # 推荐：用户级 launchd 后台托管（日志：~/Library/Logs/baton.log）
# baton daemon --adaptive       # 或直接前台运行调试
```

#### ![Step 3](https://img.shields.io/badge/Step%203-无感接入终端与%20Agent-0071E3?style=flat-square&labelColor=161B22)

```bash
# 写入 ~/.zshrc，自动覆盖所有终端与 Claude Code / Codex / Cursor
eval "$(baton init zsh)"
```

<details>
<summary><b>不想修改 PATH？直接对单条命令试用</b></summary>

```bash
baton exec -- cargo build
baton exec -- go test ./...
```

</details>

---

## 实时面板与常用命令

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/terminal-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/terminal-light.svg" />
    <img alt="baton status --watch 实时面板" src="./docs/assets/terminal-dark.svg" width="100%" />
  </picture>
</p>

| 命令 | 作用 |
| :--- | :--- |
| `baton status --watch` | 实时查看并发预算、内存/热压力、运行中与排队中构建树 |
| `baton service status \| logs` | 查看 launchd 后台服务运行状态与实时日志 |
| `baton ctl qos auto\|bg\|fg` | 手动切换所有活跃构建树的 P/E 核调度策略 |
| `baton ctl resize <N>` | 手动调整全局并发总预算（非 `--adaptive` 模式） |
| `baton probe --watch` | 实时观测内存压力、5 档热压力、键鼠空闲与每核占用 |
| `baton qos-bench` | 一键复现 P/E 核隔离与前台唤醒延迟 p99 基准测试 |

---

## 工具支持

| 调度模式 | 覆盖工具 | 自动处理机制 |
| :--- | :--- | :--- |
| ![Jobserver](https://img.shields.io/badge/Jobserver-1F6FEB?style=flat-square) | ![GNU Make](https://img.shields.io/badge/gmake%20%E2%89%A54.4-21262D?style=flat-square) ![Ninja](https://img.shields.io/badge/ninja%20%E2%89%A51.13-21262D?style=flat-square) ![Cargo](https://img.shields.io/badge/cargo-21262D?style=flat-square&logo=rust&logoColor=DEA584) | 剥离 `-jN`，注入 `MAKEFLAGS` 接入全局可动态伸缩 FIFO 池 |
| ![Capped](https://img.shields.io/badge/Capped-8250DF?style=flat-square) | ![Go](https://img.shields.io/badge/go-21262D?style=flat-square&logo=go&logoColor=00ADD8) ![Gradle](https://img.shields.io/badge/gradle-21262D?style=flat-square&logo=gradle&logoColor=4FD1C5) ![Maven](https://img.shields.io/badge/mvn-21262D?style=flat-square&logo=apachemaven&logoColor=C71A36) ![Jest](https://img.shields.io/badge/jest-21262D?style=flat-square&logo=jest&logoColor=C21325) ![Vitest](https://img.shields.io/badge/vitest-21262D?style=flat-square&logo=vitest&logoColor=6E9F18) ![pytest](https://img.shields.io/badge/pytest-21262D?style=flat-square&logo=pytest&logoColor=0A9EDC) ![pnpm](https://img.shields.io/badge/npm%20%2F%20pnpm%20%2F%20yarn-21262D?style=flat-square&logo=pnpm&logoColor=F69220) ![Xcode](https://img.shields.io/badge/xcodebuild-21262D?style=flat-square&logo=xcode&logoColor=147EFB) | 按当前可用预算公平分槽，自动注入 `-p N` / `--max-workers` / `--maxWorkers` |
| ![Bypass](https://img.shields.io/badge/Bypass-2EA043?style=flat-square) | `go version` · `cargo --version` · `pnpm -v` · `make -n` 等只读命令 | 零延迟直接透传，不进入调度队列 |

---

## 安全与卸载

> [!IMPORTANT]
> 全程普通用户权限（无 `sudo`），不触碰任何系统目录；运行时文件仅存放在 `$TMPDIR/baton-<uid>/`（daemon 退出自动清理）；`PRIO_DARWIN_BG` 仅作用于注册进 Baton 的受管构建树。

```bash
baton service uninstall         # 如已安装 launchd 后台服务
baton shim uninstall            # 移除 PATH shim 软链
brew uninstall baton            # 如通过 Homebrew 安装
# 再删掉 ~/.zshrc 中的 `eval "$(baton init zsh)"` 即可彻底还原
```

---

<p align="center">
  <a href="docs/research.md"><img src="https://img.shields.io/badge/Docs-调研笔记-21262D?style=flat-square&labelColor=161B22" alt="调研笔记" /></a>&nbsp;
  <a href="docs/poc-report.md"><img src="https://img.shields.io/badge/Docs-PoC%20报告-21262D?style=flat-square&labelColor=161B22" alt="PoC 报告" /></a>&nbsp;
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-21262D?style=flat-square&labelColor=161B22" alt="MIT License" /></a>
</p>
