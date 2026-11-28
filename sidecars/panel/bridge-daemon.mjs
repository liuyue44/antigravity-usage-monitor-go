/**
 * @fileoverview Antigravity IDE / 2.0 / CLI 独立后台守护进程 (`bridge-daemon.mjs`)。
 *
 * 由 `mcp-entry.mjs` 托管拉起（亦支持命令行 `--standalone` 直接启动），负责：
 * 1. 动态探测本机运行中的 `agy` (`daemon/hub_*.json` / `--hub` / `remote-control`) 或 `language_server` 端点；
 * 2. 在桌面端 / IDE 环境启动本地回环桥接服务并通过 CDP 挂载监控胶囊；
 * 3. 当配置了 `USAGE_MONITOR_STANDALONE_PORT` 或 `settings.json` 中的 `standalonePort`（`1024..65535`）时，
 *    自动在后台托管独立 Web 监控端口，无需手工另开进程；
 * 4. 收到父进程 `SHUTDOWN_DISPOSE` 指令或终止信号时，主动清理窗口浮层与独立端口并平滑退出。
 */

import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

export async function startBridgeDaemon() {
  const [
    { bootWindowBridgeRuntime, startConfiguredStandalone },
    { stopLocalBackgroundCacheRebuild },
    { flushAccountQuotaHistoryNow },
    { flushQuotaReservationNow },
    { flushAllEndpointCachesNow },
  ] = await Promise.all([
    import('./backend/api-actions.mjs'),
    import('./backend/local-scanner.mjs'),
    import('./backend/account-quota-history.mjs'),
    import('./backend/quota-reservation.mjs'),
    import('./backend/endpoint-registry.mjs'),
  ]);

  let shuttingDown = false;
  let sawShutdownDispose = false;
  let stdinBuf = '';
  const triggerRestart = () => {
    void shutdown({ disposeWindows: false, exitCode: 0 });
  };
  const controller = bootWindowBridgeRuntime({
    allowDynamicLs: true,
    onRestart: triggerRestart,
    hostRole: 'daemon',
  });
  const stopStandalone = startConfiguredStandalone(triggerRestart);

  async function shutdown({ disposeWindows = false, exitCode = 0 } = {}) {
    if (shuttingDown) return;
    shuttingDown = true;
    const forceTimer = setTimeout(() => {
      process.exit(exitCode);
    }, 1500);
    forceTimer.unref?.();
    try {
      await stopLocalBackgroundCacheRebuild().catch(() => {});
      flushAccountQuotaHistoryNow();
      flushQuotaReservationNow();
      flushAllEndpointCachesNow();
      await Promise.allSettled([
        controller?.stop?.({ disposeWindows }),
        stopStandalone(),
      ]);
    } catch {
      // 忽略退出清理异常
    } finally {
      clearTimeout(forceTimer);
      process.exit(exitCode);
    }
  }

  process.stdin.setEncoding('utf8');
  process.stdin.on('data', (chunk) => {
    stdinBuf += String(chunk || '');
    if (stdinBuf.includes('SHUTDOWN_DISPOSE')) {
      sawShutdownDispose = true;
      void shutdown({ disposeWindows: true, exitCode: 0 });
    } else if (stdinBuf.length > 4096) {
      stdinBuf = stdinBuf.slice(-1024);
    }
  });

  process.stdin.on('end', () => {
    void shutdown({ disposeWindows: sawShutdownDispose, exitCode: 0 });
  });
  process.stdin.on('close', () => {
    void shutdown({ disposeWindows: sawShutdownDispose, exitCode: 0 });
  });
  process.on('SIGTERM', () => {
    void shutdown({ disposeWindows: true, exitCode: 0 });
  });
  process.on('SIGINT', () => {
    void shutdown({ disposeWindows: true, exitCode: 0 });
  });

  process.stdin.resume();
  return controller;
}

const invokedPath = process.argv[1] ? resolve(process.argv[1]) : '';
if (invokedPath && invokedPath === fileURLToPath(import.meta.url)) {
  const cliArgs = process.argv.slice(2);
  if (cliArgs.includes('--standalone') || cliArgs.includes('--help') || cliArgs.includes('-h')) {
    void import('./standalone.mjs').then(({ runStandaloneCli }) => runStandaloneCli(cliArgs));
  } else {
    void startBridgeDaemon();
  }
}
