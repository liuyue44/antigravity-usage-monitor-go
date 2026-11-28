# Antigravity Usage Monitor

Real-time observability plugin for Antigravity that tracks token usage, context windows, model quotas, generation speed (TPS), TTFT, and subagent activity across local and remote instances.

## Language

**Monitor Sidecar Host**:
The primary plugin server process started by Antigravity from `sidecar.json` that serves the panel UI and local telemetry API.
_Avoid_: Main process, background service, sidecar backend

**Monitor Window-Bridge Daemon**:
The fallback supervisor process spawned by this plugin's `mcp-entry.mjs` to maintain window injection and standalone hosting only when no Monitor Sidecar Host is active.
_Avoid_: Bridge, MCP server, sidecar, agent-bridge

**Monitor Window Overlay**:
The toolbar/composer capsule and floating popover injected into an Antigravity desktop or IDE window via CDP.
_Avoid_: Sidebar, embedded page, widget shell

**Monitor Bridge Lease**:
The shared cross-process lease and live-peer record that arbitrates which single host owns CDP window injection at any given time.
_Avoid_: Lock file, heartbeat file

**Telemetry Snapshot**:
A single read-only payload assembled for the UI containing active session metrics, context composition, quota pools, and historical consumption.
_Avoid_: State JSON, API blob, status payload

**Trajectory Ledger**:
The persistent local SQLite record of historical sessions and per-step token, speed, and cost measurements.
_Avoid_: History cache, chat log

**Endpoint**:
One monitored Antigravity runtime context, classified as either the local machine (`local`) or a remote SSH host (`remote:<ssh>`).
_Avoid_: Window, connection, target
