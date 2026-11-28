<div align="center">

<img src="assets/logo.svg" alt="Antigravity Usage & Speed Monitor Logo" width="84" />

# Antigravity Usage & Speed Monitor (Go)

Lightweight pure-Go (`CGO_ENABLED=0`) local usage, speed, context, and quota monitor for **Google Antigravity 2.0 (Desktop)**, **Antigravity IDE**, **Antigravity CLI (`agy`)**, and **Standalone Web** mode.

[![Release](https://img.shields.io/github/v/release/liuyue44/antigravity-usage-monitor-go?style=flat-square&color=2A5E76&label=release)](https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/liuyue44/antigravity-usage-monitor-go/total?style=flat-square&color=0ea5e9)](https://github.com/liuyue44/antigravity-usage-monitor-go/releases)
[![License](https://img.shields.io/github/license/liuyue44/antigravity-usage-monitor-go?style=flat-square&color=3b82f6)](LICENSE)
[![Pure Go](https://img.shields.io/badge/backend-Pure%20Go%20(CGO__ENABLED%3D0)-00ADD8?style=flat-square)](#architecture--performance)
[![Platforms](https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux-6366f1?style=flat-square)](#client-support)

English · [简体中文](README.zh-CN.md)

[Architecture](#architecture--performance) · [Features](#features) · [Screenshots](#screenshots) · [Client Support](#client-support) · [Installation](#installation) · [Usage](#usage) · [Development](#local-development)

<br />

<img src="assets/preview.png" alt="Antigravity Usage Monitor Preview" width="100%" />

<br />

[Latest Release (GitHub Releases)](https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest)

</div>

---

## Architecture & Performance

The v1.5.7 panel includes Vietnamese and VND, the 12-column Bento layout, VS Code and Remote SSH integration, Swarm translations, a running-only session control, and an Off option for saved-account quota refresh.

This fork replaces the always-on backend with a **single statically compiled pure-Go binary** (`bin/usage-monitor` / `bin/usage-monitor.exe`) built with `CGO_ENABLED=0` and pure-Go SQLite (`modernc.org/sqlite`), while keeping full compatibility with the existing on-disk SQLite ledger, JSON caches, and prebuilt panel UI (`defineComponent` + `domPatch` with Shadow DOM isolation):

- **~86% Lower Resident Memory**: ~45 MB total across Sidecar + dormant MCP (`~33 MB` active Sidecar + `~11 MB` dormant MCP) vs ~322 MB before.
- **Near-Zero Idle CPU & Disk Churn**: ~0.19% single-core active / ~0% idle CPU, dirty-checked persistence, adaptive frontend polling (1.8 s active / 6.5–8 s idle / 25 s background), and 12 s steady-state CDP keep-alive.
- **Unified Single Binary for Every Client**:
  - `usage-monitor serve-sidecar`: Antigravity Desktop / Sidecar HTTP server + CDP overlay injector.
  - `usage-monitor serve-mcp`: Zero-tool MCP keep-alive; stays dormant when Sidecar holds a fresh lease and automatically hosts CDP overlay / standalone web in-process on Antigravity IDE or headless `agy --hub`.
  - `usage-monitor statusline`: Fast native 24-bit ANSI bottom status bar for Antigravity CLI (`agy`).
  - `usage-monitor standalone`: Headless / SSH-tunnel local web UI server.
- **Lossless Data Compatibility**: Reads and writes the exact same `settings.json`, `trajectory_store.sqlite`, `account_quota_history.json`, `quota_reservation_state.json`, `cli-status-snapshot.json`, and `window-bridge-lease.json` under `~/.gemini/antigravity/sidecar_data/usage-monitor/panel/data/`.

---

## Features

- **Live Metrics & Customizable Layout**: Tracks output speed (`tok/s`), time-to-first-token (`TTFT`), session average speed, step/session USD cost, cache hit rate, tightest remaining quota, and session tokens. Choose and reorder overview metric cards and section blocks.
- **10-Category Context Breakdown**: Shows the token breakdown of the latest request across assistant replies, tool results, user messages, subagent notifications, checkpoints, system prompts, system tools, MCP tools, skills, and user rules, with a switcher between the main agent and spawned subagents.
- **Quota Pool Tracking & History**: Reads 5-hour and weekly quotas, reset timers, and cycle consumption across `Gemini`, `Gemini 4 Argon`, `Gemini 4 Carbon`, and `Claude & GPT` pools (plus Ultra `5x / 20x` tier badges), persisting flat-merged history curves cleanly.
- **Main Agent, Subagents & Swarm Aggregation**: Merges main agent, subagent, and Native Swarm worker steps in chronological order (or filters by individual agent), renders optional turn rails, and expands running tasks inline.
- **Call Details, Timing Tooltips & Anomaly Chips**: Includes **By Step** and **By Model** tabs (with multi-model LOESS throughput/TTFT fit charts), clickable column sorting, hover TTFT/duration breakdowns, compaction rows with diagnostic tooltips, and live search & anomaly filter chips.
- **Historical Usage, Project Attribution & Heatmap**: Summarizes tokens, uncached input vs. cache-read savings, thinking/output split, hourly/daily trend curves (switching automatically to a daily calendar heatmap over `>90` days), **Model / Project (Workspace) / Session** rankings, and client attribution (`Desktop App` / `IDE` / `CLI`).
- **Native Exports & Settings Backup**: Exports multi-sheet localized Excel (`.xlsx`) workbooks and Markdown summaries directly to `~/Downloads` with an in-app reveal toast, plus portable JSON preference backup/import.
- **Multi-Client Capsules & CLI `statusLine` Modes**: Integrates as a titlebar or composer capsule and right auxiliary sidebar in Antigravity 2.0, a titlebar/composer capsule in Antigravity IDE, a single-line 24-bit ANSI `statusLine` in Antigravity CLI (`--style pill|bar|compact`, `--preset compact|balanced|full`, `--json`), and a standalone local web UI.
- **No `app.asar` Modification**: Titlebar/composer injection runs in memory over local CDP (`DevToolsActivePort`) without touching installation binaries or `app.asar`.
- **Appearance, Offline Storage & Cloud Catalog Sync**: Supports `zh-CN` / `en-US` / host language, borderless Modern UI, `sm / md / lg / xl` font scaling, 6 theme accents plus host matching, offline reading from SQLite + WAL, `annotations/*.pbtxt`, and `transcript.jsonl`, and GitHub [`pricing-catalog.json`](pricing-catalog.json) sync.

---

## Screenshots

### IDE & CLI

<table>
  <tr>
    <td align="center">
      <img src="assets/ide-preview.png" alt="Antigravity IDE Titlebar Capsule and Hover Overview" width="100%" />
      <br />
      <b>Antigravity IDE</b>
      <br />
      <sub>Titlebar capsule and hover popover showing step cost, context usage, and pool quotas</sub>
    </td>
  </tr>
  <tr>
    <td align="center">
      <img src="assets/cli-preview.png" alt="Antigravity CLI Native statusLine Capsule" width="100%" />
      <br />
      <b>Antigravity CLI (<code>agy</code>)</b>
      <br />
      <sub>Single-line 24-bit ANSI bottom <code>statusLine</code> with active count, TPS, TTFT, step cost, and color-coded quota/context pill gauges</sub>
    </td>
  </tr>
</table>

### Panel Tabs

<table>
  <tr>
    <td align="center" width="33.3%">
      <img src="assets/context.png" alt="Live Overview and Quotas" />
      <br />
      <b>Live Overview</b>
      <br />
      <sub>TPS, TTFT, 10-category context bar, quota pools, and live Swarm/subagent tasks</sub>
    </td>
    <td align="center" width="33.3%">
      <img src="assets/analytics.png" alt="Usage Statistics" />
      <br />
      <b>Usage Statistics</b>
      <br />
      <sub>Token totals, cache hit rate, smooth trend chart, and Model / Project / Session rankings</sub>
    </td>
    <td align="center" width="33.3%">
      <img src="assets/subagents.png" alt="Call Details and Subagents" />
      <br />
      <b>Call Details</b>
      <br />
      <sub>Sortable main, Swarm, and subagent step rows with turn rail, compaction highlight, tokens, and cost</sub>
    </td>
  </tr>
</table>

---

## Client Support

| Client | Binary Subcommand | Status Capsule / Bar | Panel UI | Offline SQLite &amp; Logs | Modifies `app.asar` |
| :--- | :--- | :---: | :---: | :---: | :---: |
| **Antigravity 2.0 (Desktop)** | `serve-sidecar` + dormant `serve-mcp` | Titlebar / Composer | Popover + Right Sidebar | Yes (pure-Go SQLite + `.pbtxt`) | No |
| **Antigravity IDE** | `serve-mcp` (in-process CDP bridge) | Titlebar / Composer | Capsule Popover | Yes | No |
| **Antigravity CLI (`agy`)** | `statusline` + `serve-mcp` / `standalone` | Native ANSI `statusLine` | Standalone Web (`--port`) | Yes | No |
| **Headless Linux / SSH** | `standalone` / `statusline` | ANSI `statusLine` | `--token` Web / `ssh -L` | Yes | No |

> [!NOTE]
> Always-on monitoring requires **zero background runtime dependencies**. Optional low-frequency management buttons in Preferences (account switching, session migration/cleanup, host UI i18n, plugin self-update) are invoked on demand only when clicked and exit immediately after finishing.

---

## Installation

Keep the plugin folder name as `usage-monitor` under `~/.gemini/config/plugins/`.

### Option 1: GitHub Releases (Recommended — Prebuilt Binaries)

Download the archive matching your OS & CPU architecture from [GitHub Releases](https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest):

- **Windows (`x86_64`)**: `usage-monitor-windows-amd64.zip`
- **macOS (`Apple Silicon`)**: `usage-monitor-darwin-arm64.zip`
- **macOS (`Intel`)**: `usage-monitor-darwin-amd64.zip`
- **Linux (`x86_64`)**: `usage-monitor-linux-amd64.zip`
- **Linux (`arm64`)**: `usage-monitor-linux-arm64.zip`

Extract the archive into `~/.gemini/config/plugins/` so the directory path is `~/.gemini/config/plugins/usage-monitor`.

<details>
<summary>Windows PowerShell one-liner</summary>

```powershell
$pluginsDir = "$env:USERPROFILE\.gemini\config\plugins"
New-Item -ItemType Directory -Path $pluginsDir -Force | Out-Null
Invoke-WebRequest -Uri "https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest/download/usage-monitor-windows-amd64.zip" -OutFile "$env:TEMP\usage-monitor.zip"
Expand-Archive -Path "$env:TEMP\usage-monitor.zip" -DestinationPath $pluginsDir -Force
```

</details>

<details>
<summary>macOS / Linux shell one-liner</summary>

```bash
# Replace linux-amd64 with darwin-arm64 / darwin-amd64 / linux-arm64 as needed
mkdir -p ~/.gemini/config/plugins
curl -fL "https://github.com/liuyue44/antigravity-usage-monitor-go/releases/latest/download/usage-monitor-linux-amd64.zip" -o /tmp/usage-monitor.zip
unzip -o /tmp/usage-monitor.zip -d ~/.gemini/config/plugins
chmod +x ~/.gemini/config/plugins/usage-monitor/bin/usage-monitor
```

</details>

### Option 2: Build from Source (Go 1.24+)

```bash
git clone https://github.com/liuyue44/antigravity-usage-monitor-go.git ~/.gemini/config/plugins/usage-monitor
cd ~/.gemini/config/plugins/usage-monitor/go-backend
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../bin/usage-monitor ./cmd/usage-monitor
```

*(On Windows, output to `../bin/usage-monitor.exe`. On macOS/Linux when building from source, remove the `.exe` suffix in `mcp_config.json` and `sidecars/panel/sidecar.json` — GitHub Releases ZIP archives are already pre-configured per platform.)*

---

## Usage

1. Open **Customizations → Installed** in Antigravity and enable `usage-monitor` (if upgrading from an older installation, toggle off and back on once or restart Antigravity).
2. **Antigravity 2.0 (Desktop)**:
   - Mounts a capsule in the top-right titlebar or composer (**hover** for summary, **click** for the 4-tab popover, **right-click** to refresh), alongside the right auxiliary sidebar pane.
3. **Antigravity IDE**:
   - Restart Antigravity IDE once after enabling so `remote-debugging-port` is active; the `serve-mcp` entry automatically hosts the CDP bridge in-process when no Sidecar is running.
4. **Antigravity CLI (`agy`) `statusLine`**:
   - Point `statusLine.command` in `~/.gemini/antigravity-cli/settings.json` to the Go binary:
     - Windows: `C:/Users/<you>/.gemini/config/plugins/usage-monitor/bin/usage-monitor.exe statusline`
     - macOS / Linux: `~/.gemini/config/plugins/usage-monitor/bin/usage-monitor statusline`
   - Supports `--slots`, `--preset compact|balanced|full`, `--style pill|bar|compact`, `--multi`/`--no-multi`, `--anomaly`/`--no-anomaly`, `--lang`, `--no-color`, and `--json`.
5. **Standalone Web Server (Headless / Remote)**:

```bash
# 1. Start on the host (listens on 127.0.0.1:8787 by default)
~/.gemini/config/plugins/usage-monitor/bin/usage-monitor standalone --port 8787

# 2. Forward the port locally and open http://localhost:8787
ssh -L 8787:127.0.0.1:8787 user@your-server
```

<details>
<summary>Standalone CLI flags, background auto-start, and non-loopback token auth</summary>

- **Auto-start with `agy`**: Set `USAGE_MONITOR_STANDALONE_PORT=8787` or `"standalonePort": 8787` in `settings.json` to host the standalone web UI automatically inside `serve-sidecar` / `serve-mcp`.
- **Non-loopback auth**: Binding to `0.0.0.0` or a LAN IP requires `--token <secret>` (or `USAGE_MONITOR_STANDALONE_TOKEN`).
- **Overrides**: Supports `--data-dir`, `--app-data-dir`, `--gemini-dir`, `--ls-addr`, and `--csrf-token`.
- **Offline fallback**: When `agy` is not running, the Go backend reads `conversation_summaries.db`, `conversations/*.db`, `annotations/*.pbtxt`, and `transcript.jsonl` directly and switches to live RPC once `agy` starts.

</details>

---

## Configuration & Calculation Notes

<details>
<summary>UI options, model resolution, cost estimation, and data directory</summary>

- **Mount Mode & Capsule Slots**: Switch between **Dual-mount**, **Composer**, and **Sidebar only**, and pick 1–5 capsule metric slots under **Preferences → Structure**.
- **Model Resolution & Cost Estimation**: Read from each step's raw usage payload or matching generator metadata. USD estimates are computed from public per-million-token pricing in [`pricing-catalog.json`](pricing-catalog.json) for reference only and do not reflect subscription quota deduction.
- **Data Persistence**: Settings and SQLite ledger live in `~/.gemini/antigravity/sidecar_data/usage-monitor/panel/data/` (or `sidecars/panel/.data/` in isolated mode), so upgrades preserve all history.

</details>

---

## Local Development

The runtime backend lives in [`go-backend/`](go-backend/) (pure Go, `CGO_ENABLED=0`, using `modernc.org/sqlite`, `github.com/gorilla/websocket`, and `golang.org/x/sys`). The prebuilt panel frontend (`sidecars/panel/app.js` & `styles.css`) uses a lightweight custom reactive component & incremental DOM patch engine (`defineComponent` + `domPatch`, Shadow DOM isolated for host overlays).

```bash
cd go-backend

# Run Go unit tests
go test -p 4 -count=1 ./...

# Build for current OS/Arch
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../bin/usage-monitor ./cmd/usage-monitor

# Cross-compile for Windows amd64 from Linux/macOS
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o ../bin/usage-monitor.exe ./cmd/usage-monitor
```

Architecture decisions and domain terminology are documented in [`GLOSSARY.md`](GLOSSARY.md) and [`docs/adr/`](docs/adr/).

## Upstream & License

Forked from [yuhuan-dev/antigravity-usage-monitor](https://github.com/yuhuan-dev/antigravity-usage-monitor) and rewritten to a pure-Go backend for minimal memory and CPU footprint.

Licensed under the [GNU General Public License v3.0](LICENSE).
