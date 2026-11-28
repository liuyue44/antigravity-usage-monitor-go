---
status: accepted
---

# Replace Always-On Node.js Backend with Single Pure-Go Binary and On-Demand Node Fallback

Private-memory profiling after ADR-0001 showed that even with `bridge-daemon.mjs` eliminated, the Monitor Sidecar Host (`Antigravity.exe` + double V8 worker) still consumes ~171 MB private RAM (~152 MB attributable to V8 object inflation and 50+ loaded ESM modules, versus only ~19 MB for the empty Electron-as-Node shell), plus ~38 MB for `mcp-entry.mjs`. We will replace all always-on processes (`sidecar.json` and `mcp_config.json`) and hot CLI entry points (`statusline` and `standalone`) with a single `CGO_ENABLED=0` Go binary (`bin/usage-monitor.exe` on Windows, and cross-compilable to Linux/macOS from Chromebox) that adapts across Antigravity Desktop, Antigravity IDE, and Antigravity CLI (`agy`). It directly serves the existing frontend (`app.js` / `styles.css`), reuses the exact existing SQLite/JSON data files across `antigravity`, `antigravity-ide`, and `antigravity-cli`, and invokes a short-lived one-shot Node helper only when the user explicitly clicks low-frequency management actions (account switching, session cleanup/migration, host i18n, plugin update, host relaunch).

## Considered Options

- **Keep Node.js backend only**: Preserves zero-effort upstream merges, but leaves ~190 MB private RAM resident due to V8 heap inflation on large local history.
- **Full Rust rewrite (`migrate-to-rust`)**: Could reach ~6–12 MB RSS, but requires cross-compiling C SQLite (`rusqlite`) + Win32 bindings from Chromebox and takes 2–3x longer to port 50 I/O-heavy modules.
- **Pure-Go single binary + on-demand one-shot Node fallback (chosen)**: Cuts resident memory to ~15–35 MB with zero always-on Node processes, compiles cleanly with `CGO_ENABLED=0 GOOS=windows GOARCH=amd64` on Chromebox using `modernc.org/sqlite`, preserves 100% of upstream features and on-disk compatibility, and aligns with the user's existing Go `agent-bridge.exe` stack.

## Consequences

- Upstream frontend assets (`app.js`, `styles.css`) remain reusable without rewriting UI code.
- Existing `settings.json`, `trajectory_store.sqlite`, `account_quota_history.json`, `quota_reservation_state.json`, `cli-status-snapshot.json`, and `window-bridge-lease.json` schemas are preserved for lossless migration and instant rollback to the Node backend.
- Low-frequency management endpoints still rely on local `node` being installed when invoked, while incurring 0 MB memory when idle.
