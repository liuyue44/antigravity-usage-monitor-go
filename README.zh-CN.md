<div align="center">

<img src="assets/logo.svg" alt="Antigravity Usage & Speed Monitor Logo" width="84" />

# Antigravity Usage & Speed Monitor (Go)

面向 **Google Antigravity 2.0 桌面端**、**Antigravity IDE**、**Antigravity CLI (`agy`)** 与 **独立 Web** 的超轻量纯 Go（`CGO_ENABLED=0`）本地用量、速率、上下文与配额监控插件。

[![Release](https://img.shields.io/github/v/release/liuyue44/antigravity-usage-monitor-go?style=flat-square&color=2A5E76&label=release)](https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/liuyue44/antigravity-usage-monitor-go/total?style=flat-square&color=0ea5e9)](https://github.com/liuyue44/antigravity-usage-monitor-go/releases)
[![License](https://img.shields.io/github/license/liuyue44/antigravity-usage-monitor-go?style=flat-square&color=3b82f6)](LICENSE)
[![Pure Go](https://img.shields.io/badge/backend-Pure%20Go%20(CGO__ENABLED%3D0)-00ADD8?style=flat-square)](#架构与实测性能)
[![Platforms](https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux-6366f1?style=flat-square)](#客户端支持)

[English](README.md) · 简体中文

[架构与性能](#架构与实测性能) · [功能](#功能) · [截图](#截图) · [客户端支持](#客户端支持) · [安装](#安装) · [使用方式](#使用方式) · [开发](#本地开发)

<br />

<img src="assets/preview.png" alt="Antigravity Usage Monitor 界面预览" width="100%" />

<br />

[下载最新版本 (GitHub Releases)](https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest)

</div>

---

## 架构与实测性能

v1.5.7 面板同步了越南语与 VND、12 列 Bento 布局、VS Code 与 Remote SSH 集成、Swarm 界面翻译，以及仅显示运行中会话和关闭已保存账号配额自动刷新的选项。

本仓库基于上游重构为**单文件纯 Go 静态二进制后端**（`bin/usage-monitor` / `bin/usage-monitor.exe`，`CGO_ENABLED=0`，内置纯 Go SQLite 驱动 `modernc.org/sqlite`），同时 100% 兼容原有本地 SQLite 轨迹账本、配置与预编译面板前端（`defineComponent` + `domPatch` 增量修补与 Shadow DOM 隔离）：

- **常驻内存直降约 86%**：实机总常驻物理内存仅 **~45 MB**（`serve-sidecar` 约 33 MB + 休眠 `serve-mcp` 约 11 MB），原版约 322 MB。
- **极低 CPU 与零无效写盘**：运行期 CPU 仅 ~0.19% 单核，静置趋近 0%；状态持久化全链路脏检查，前端分级自适应轮询（活跃 1.8 s / 空闲 6.5–8 s / 后台失焦 25 s），稳态 CDP 探测拉长至 12 s 并消除主界面回流抖动。
- **单二进制覆盖全部客户端形态**：
  - `usage-monitor serve-sidecar`：Antigravity 桌面端 / Sidecar HTTP 面板服务 + CDP 胶囊注入。
  - `usage-monitor serve-mcp`：零工具 MCP 保活入口；Sidecar 活跃时纯休眠零消耗，在未开启 Sidecar 的 Antigravity IDE 或无头 `agy --hub` 环境下同进程自动接管 CDP 注入与独立端口。
  - `usage-monitor statusline`：Antigravity CLI（`agy`）高速原生 24-bit ANSI 底栏状态胶囊。
  - `usage-monitor standalone`：无头服务器 / SSH 隧道独立 Web 监控。
- **历史数据无损继承**：直接兼容读写 `~/.gemini/antigravity/sidecar_data/usage-monitor/panel/data/` 下原有的 `settings.json`、`trajectory_store.sqlite`、`account_quota_history.json`、`quota_reservation_state.json`、`cli-status-snapshot.json` 与 `window-bridge-lease.json`。

---

## 功能

- **实时指标与版面编排**：统计单步输出速度（`tok/s`）、首字延迟（`TTFT`）、会话平均速度、单步/累计费用、缓存命中率、最紧缺配额与已用 Token；可在设置中自由勾选并拖拽排序指标卡与模块顺序。
- **10 类上下文窗口构成**：展示最近一次请求的上下文占比（模型回复、工具结果、用户消息、子代理通知、压缩摘要、系统提示词、系统工具、MCP 工具、Skill 与用户规则），支持主代理与任意子代理切换查看。
- **配额池监控与历史曲线**：追踪 `Gemini`、`Gemini 4 Argon`、`Gemini 4 Carbon` 及 `Claude & GPT` 配额池的 5 小时及每周用量、重置倒计时与周期累计消耗，支持平坦段合并持久化与上游暂不可用时的缓存回退提示。
- **主/子代理与 Swarm 蜂群聚合**：按时间归并展示主代理、子代理及原生 Swarm Worker 调用步骤（也可按单一代理过滤），支持轮次分组导轨与运行中任务原地展开。
- **调用明细、耗时拆解与异常筛选**：包含「按步查看」与「按模型汇总」（含多模型 LOESS 吞吐/TTFT 拟合曲线）；支持表头排序、TTFT/总耗时悬停拆解、压缩行高亮诊断及异常快捷筛选条。
- **历史用量、项目工作区归因与日历热力图**：按今天、1 天、7 天、14 天、30 天、全部或自定义时间窗统计总 Token、缓存节省金额、输出/思考拆分、小时/日趋势折线（超过 90 天自动切换每日日历热力图）、**模型 / 项目工作区 / 会话**排行与客户端来源归因。
- **原生多表 `.xlsx` 导出与配置备份**：支持将用量统计与调用明细导出为双语 Excel（`.xlsx`）或 Markdown 汇总并定位至 `~/Downloads`，同时支持 JSON 偏好配置备份与恢复。
- **多端胶囊与 CLI `statusLine` 多模式**：支持 Antigravity 2.0 顶栏/输入框胶囊与右侧辅助栏、Antigravity IDE 顶栏/输入框胶囊、Antigravity CLI（`agy`）单行 24-bit ANSI `statusLine` 以及独立 Web 页面。
- **不修改 `app.asar`**：桌面端与 IDE 的胶囊挂载完全通过本地 CDP（`DevToolsActivePort`）内存注入实现，不修改宿主安装包或 `app.asar`。
- **外观定制、离线读取与云端价格同步**：支持简体中文 / English / 跟随宿主语言、无边框 Modern UI、字号缩放与主题强调色；离线直读 SQLite + WAL、`annotations/*.pbtxt` 与 `transcript.jsonl`，支持同步 [`pricing-catalog.json`](pricing-catalog.json)。

---

## 截图

### IDE 与 CLI

<table>
  <tr>
    <td align="center">
      <img src="assets/ide-preview.png" alt="Antigravity IDE 顶栏胶囊与悬浮速览" width="100%" />
      <br />
      <b>Antigravity IDE</b>
      <br />
      <sub>顶栏悬浮胶囊与速览浮窗，显示当前步骤费用、上下文占用与配额状态</sub>
    </td>
  </tr>
  <tr>
    <td align="center">
      <img src="assets/cli-preview.png" alt="Antigravity CLI 原生底部 statusLine 胶囊" width="100%" />
      <br />
      <b>Antigravity CLI (<code>agy</code>)</b>
      <br />
      <sub>终端底栏单行 24-bit ANSI <code>statusLine</code>，支持彩色胶囊/进度条/紧凑三档样式，实时显示活跃数、输出速率、首字延迟、单步费用与配额/上下文占比</sub>
    </td>
  </tr>
</table>

### 面板标签页

<table>
  <tr>
    <td align="center" width="33.3%">
      <img src="assets/context.png" alt="实时监控及上下文窗口" />
      <br />
      <b>实时监控</b>
      <br />
      <sub>输出速率、首字延迟、10 类上下文构成、配额池及蜂群/子代理运行任务</sub>
    </td>
    <td align="center" width="33.3%">
      <img src="assets/analytics.png" alt="历史用量及趋势统计" />
      <br />
      <b>用量统计</b>
      <br />
      <sub>Token 汇总、缓存命中率、平滑趋势曲线及模型/项目/会话三合一排行</sub>
    </td>
    <td align="center" width="33.3%">
      <img src="assets/subagents.png" alt="主代理、蜂群及子代理调用明细" />
      <br />
      <b>调用明细</b>
      <br />
      <sub>支持排序的主代理、蜂群及子代理调用记录，含轮次导轨、压缩行高亮及费用拆解</sub>
    </td>
  </tr>
</table>

---

## 客户端支持

| 客户端 / 运行环境 | 二进制子命令 | 状态胶囊 / 底栏 | 监控面板 | 离线 SQLite 及日志读取 | 修改 `app.asar` |
| :--- | :--- | :---: | :---: | :---: | :---: |
| **Antigravity 2.0 桌面端** | `serve-sidecar` + 休眠 `serve-mcp` | 顶栏 / 输入框停靠 | 悬浮窗 + 右侧辅助栏 | 支持（纯 Go SQLite + `.pbtxt`） | 否 |
| **Antigravity IDE** | `serve-mcp`（进程内 CDP 桥接） | 顶栏 / 输入框停靠 | 点击胶囊展开面板 | 支持 | 否 |
| **Antigravity CLI (`agy`)** | `statusline` + `serve-mcp` / `standalone` | 终端底栏 `statusLine` | 独立 Web (`--port`) | 支持 | 否 |
| **无头 Linux / SSH 远程** | `standalone` / `statusline` | ANSI `statusLine` | `--token` Web / `ssh -L` | 支持 | 否 |

> [!NOTE]
> 日常全部常驻监控均为纯 Go 原生运行。偏好设置中的少量低频管理按钮（账号切换、会话迁移/清理、宿主汉化注入、插件自更新）仅在点击时按需执行并在完成后立即退出，平时不占任何后台进程或内存。

---

## 安装

插件目录名需保持为 `usage-monitor`，放在 `~/.gemini/config/plugins/` 下。

### 方式一：下载 GitHub Releases 预编译包（推荐）

前往 [GitHub Releases](https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest) 下载对应系统的压缩包：

- **Windows (`x86_64`)**：`usage-monitor-windows-amd64.zip`
- **macOS (`Apple Silicon`)**：`usage-monitor-darwin-arm64.zip`
- **macOS (`Intel`)**：`usage-monitor-darwin-amd64.zip`
- **Linux (`x86_64`)**：`usage-monitor-linux-amd64.zip`
- **Linux (`arm64`)**：`usage-monitor-linux-arm64.zip`

解压到 `~/.gemini/config/plugins/`，确保最终路径为 `~/.gemini/config/plugins/usage-monitor`。

<details>
<summary>Windows PowerShell 一键下载并解压</summary>

```powershell
$pluginsDir = "$env:USERPROFILE\.gemini\config\plugins"
New-Item -ItemType Directory -Path $pluginsDir -Force | Out-Null
Invoke-WebRequest -Uri "https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest/download/usage-monitor-windows-amd64.zip" -OutFile "$env:TEMP\usage-monitor.zip"
Expand-Archive -Path "$env:TEMP\usage-monitor.zip" -DestinationPath $pluginsDir -Force
```

</details>

<details>
<summary>macOS / Linux 命令行一键下载并解压</summary>

```bash
# 按平台将 linux-amd64 替换为 darwin-arm64 / darwin-amd64 / linux-arm64
mkdir -p ~/.gemini/config/plugins
curl -fL "https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest/download/usage-monitor-linux-amd64.zip" -o /tmp/usage-monitor.zip
unzip -o /tmp/usage-monitor.zip -d ~/.gemini/config/plugins
chmod +x ~/.gemini/config/plugins/usage-monitor/bin/usage-monitor
```

</details>

### 方式二：从源码用 Go 编译（Go 1.24+）

```bash
git clone https://github.com/liuyue44/antigravity-usage-monitor-go.git ~/.gemini/config/plugins/usage-monitor
cd ~/.gemini/config/plugins/usage-monitor/go-backend
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../bin/usage-monitor ./cmd/usage-monitor
```

（Windows 下输出路径改为 `../bin/usage-monitor.exe`；macOS / Linux 源码编译后，请将 `mcp_config.json` 与 `sidecars/panel/sidecar.json` 中的 `.exe` 后缀去掉——通过 GitHub Releases 下载的平台压缩包已预配置完毕，无需手动修改。）

---

## 使用方式

1. 打开左侧边栏 **Customizations → Installed**，找到 `usage-monitor` 并开启（从旧版升级时请关闭再开启一次或重启 Antigravity）。
2. **Antigravity 2.0 桌面端**：
   - 主窗口右上角或输入框停靠悬浮胶囊（**悬停**速览，**左键**打开四标签面板，**右键**强制刷新），同时可在右侧辅助栏打开「用量监控」。
3. **Antigravity IDE**：
   - 首次启用后重启一次 IDE；在无 Sidecar 环境下，`serve-mcp` 会自动在同进程内承载 CDP 胶囊挂载。
4. **Antigravity CLI (`agy`) 底部胶囊**：
   - 将 `~/.gemini/antigravity-cli/settings.json` 中的 `statusLine.command` 指向原生 Go 二进制：
     - Windows：`C:/Users/<你的用户名>/.gemini/config/plugins/usage-monitor/bin/usage-monitor.exe statusline`
     - macOS / Linux：`~/.gemini/config/plugins/usage-monitor/bin/usage-monitor statusline`
   - 支持 `--slots`、`--preset compact|balanced|full`、`--style pill|bar|compact`、`--multi`/`--no-multi`、`--anomaly`/`--no-anomaly`、`--lang`、`--no-color` 与 `--json`。
5. **独立 Web 服务（纯终端 / 远程服务器）**：

```bash
# 1. 在远程服务器上启动（默认监听 127.0.0.1:8787）
~/.gemini/config/plugins/usage-monitor/bin/usage-monitor standalone --port 8787

# 2. 本地端口转发后，浏览器访问 http://localhost:8787
ssh -L 8787:127.0.0.1:8787 user@your-server
```

<details>
<summary>独立 Web 参数、随 agy 自动启动与非回环令牌校验</summary>

- **随 `agy` 自动启动**：设置环境变量 `USAGE_MONITOR_STANDALONE_PORT=8787`，或在 `settings.json` 中配置 `"standalonePort": 8787`，随 `serve-sidecar` / `serve-mcp` 启动时自动托管 Web 端口。
- **非回环访问校验**：绑定 `0.0.0.0` 或局域网 IP 时必须提供 `--token <密钥>`（或环境变量 `USAGE_MONITOR_STANDALONE_TOKEN`）。
- **常用参数**：支持 `--data-dir`、`--app-data-dir`、`--gemini-dir`、`--ls-addr` 与 `--csrf-token`。
- **离线读取**：`agy` 未运行时直接读取 `conversation_summaries.db`、`conversations/*.db`、`annotations/*.pbtxt` 与 `transcript.jsonl`，启动后自动切换实时 RPC。

</details>

---

## 配置说明与计算口径

<details>
<summary>挂载模式、模型识别、费用折算与数据目录</summary>

- **挂载模式与槽位**：支持「双栖挂载」「输入框挂载」「仅侧边栏」，可在「偏好设置 → 界面编排」自定义 1–5 个胶囊指标槽位。
- **模型识别与费用估算**：直接读取每步原始用量与生成记录；美元金额基于 [`pricing-catalog.json`](pricing-catalog.json) 中的公开 API 单价折算，仅供本地对比参考，不代表订阅配额扣减比例。
- **数据持久化**：设置与 SQLite 轨迹账本保存在 `~/.gemini/antigravity/sidecar_data/usage-monitor/panel/data/`，升级或切换版本不会丢失历史记录。

</details>

---

## 本地开发

后端源码位于 [`go-backend/`](go-backend/)（纯 Go，`CGO_ENABLED=0`，依赖 `modernc.org/sqlite`、`github.com/gorilla/websocket` 与 `golang.org/x/sys`）。预编译面板界面（`sidecars/panel/app.js` 与 `styles.css`）基于自研轻量响应式组件与增量 DOM 修补内核（`defineComponent` + `domPatch`，宿主浮层采用 Shadow DOM 样式隔离）。

```bash
cd go-backend

# 运行全部 Go 单元测试
go test -p 4 -count=1 ./...

# 编译本机平台单文件二进制
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../bin/usage-monitor ./cmd/usage-monitor

# 从 Linux / macOS 交叉编译 Windows amd64 二进制
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o ../bin/usage-monitor.exe ./cmd/usage-monitor
```

领域词汇与架构决策见 [`GLOSSARY.md`](GLOSSARY.md) 与 [`docs/adr/`](docs/adr/)。

## 上游致谢与开源协议

本项目 Fork 自 [yuhuan-dev/antigravity-usage-monitor](https://github.com/yuhuan-dev/antigravity-usage-monitor)，面向低内存与低 CPU 占用重写为纯 Go 后端。

基于 [GNU General Public License v3.0](LICENSE) 开源。
