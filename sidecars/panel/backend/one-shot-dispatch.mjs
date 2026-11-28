import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { createInterface } from 'node:readline';

// The dispatcher owns stdout; legacy diagnostics must not corrupt its reply.
console.log = console.info = (...args) => console.error(...args);

async function dispatch() {
  const { pathname, method, data, internal } = JSON.parse(readFileSync(0, 'utf8'));
  if (internal) {
    return { status: 200, contentType: 'application/json', body: JSON.stringify(await runInternal(internal, data)) };
  }
  if (typeof pathname !== 'string' || typeof method !== 'string') {
    throw new TypeError('Expected pathname and method');
  }
  const { dispatchBridgeApiRequest } = await import('./api-actions.mjs');
  let bridgeStatus;
  if (pathname === '/api/host-i18n' || (pathname === '/api/settings' && data?.__hostI18nAction)) {
    const { DATA_DIR, loadJson, loadSettings } = await import('./config.mjs');
    const lease = loadJson(join(DATA_DIR, 'window-bridge-lease.json'), {});
    bridgeStatus = {
      state: lease?.syncState || 'pending',
      enabled: loadSettings().enableWindowOverlay !== false,
      aliveCount: Number(lease?.aliveCount || 0),
      targets: Number(lease?.targets || 0),
      hostI18nAppliedCount: Number(lease?.hostI18nAppliedCount || 0),
      updatedAtMs: Number(lease?.updatedAtMs || 0),
    };
  }
  const result = await dispatchBridgeApiRequest(pathname, method, data, {
    onRestart() {},
    bridgeStatus,
    async collectHostI18nUntranslated() {
      const { createWindowBridgeController } = await import('./window-bridge.mjs');
      const controller = createWindowBridgeController({});
      return controller.collectHostI18nUntranslatedFromTargets();
    },
  });
  return {
    status: result.status,
    contentType: result.contentType,
    headers: result.headers,
    body: typeof result.body === 'string'
      ? result.body
      : Buffer.from(result.body ?? '').toString('utf8'),
  };
}

async function runInternal(action, data) {
  switch (action) {
    case 'host-i18n-runtime': {
      const i18n = await import('./host-i18n/index.mjs');
      const descriptor = i18n.getHostI18nBridgeDescriptor();
      return {
        apply: descriptor.active
          ? i18n.createHostI18nApplyExpression(descriptor.getPayload(), data.bootId)
          : '',
        heartbeat: i18n.createHostI18nHeartbeatExpression(data.bootId, descriptor.revision),
        dispose: i18n.createHostI18nDisposeExpression(),
      };
    }
    case 'vscode-provision': {
      const { ensureVsCodeRemoteDebuggingArgv } = await import('./window-bridge.mjs');
      return ensureVsCodeRemoteDebuggingArgv({ enableRemoteSsh: data.enableRemoteSsh });
    }
    case 'quota-observation': {
      const { refreshSafetyMonitorTelemetry } = await import('./safety-monitor-scanner.mjs');
      const snapshot = refreshSafetyMonitorTelemetry({ nowMs: data.nowMs });
      if (data.reservation) {
        const { updatePoolQuotaReservationEstimates } = await import('./quota-reservation.mjs');
        const pools = new Map(data.pools.map((pool) => [pool.poolKey, pool]));
        updatePoolQuotaReservationEstimates({
          ...data.reservation,
          quotaPoolsMap: pools,
          poolCycleStats: new Map(data.pools.map((pool) => [pool.poolKey, pool])),
          runningPoolKeys: new Set(data.reservation.runningPoolKeys),
          safetyMonitor: snapshot.hasActiveSources ? snapshot : null,
          nowMs: data.nowMs,
        });
      }
      if (!snapshot.hasActiveSources) return {};
      const { scannedAtMs, sourceCount, window5h, window24h, lastHeavyEventAtMs, lastFallbackAtMs, alerts } = snapshot;
      return { safetyMonitor: { scannedAtMs, sourceCount, window5h, window24h, lastHeavyEventAtMs, lastFallbackAtMs, alerts } };
    }
    default:
      throw new Error('Unknown internal management action');
  }
}

async function serveSshTunnel() {
  const { createIdeRemoteSshCoordinator } = await import('./ide-remote-ssh.mjs');
  const { parseIdeRemoteAuthority } = await import('../shared/workspace-uri.mjs');
  const coordinator = createIdeRemoteSshCoordinator();
  const dispose = () => coordinator.disposeAll();
  process.on('SIGTERM', () => { dispose(); process.exit(0); });
  try {
    for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
      try {
        const { authority, origins, requireCapabilities } = JSON.parse(line);
        const parsedAuthority = parseIdeRemoteAuthority(authority);
        const result = await coordinator.resolveEndpointConnection({
          parsedAuthority, forwardedOrigins: origins, requireCapabilities,
        });
        process.stdout.write(JSON.stringify({ ...result, label: parsedAuthority.displayLabel }) + '\n');
      } catch {
        process.stdout.write('{}\n');
      }
    }
  } finally {
    dispose();
  }
}

if (process.argv[2] === '--ssh-tunnel') {
  await serveSshTunnel();
  process.exit(0);
}

let response;
try {
  response = await dispatch();
} catch (error) {
  response = {
    status: 500,
    contentType: 'application/json',
    headers: { 'Cache-Control': 'no-store' },
    body: JSON.stringify({ ok: false, error: String(error?.message || error) }),
  };
}
await new Promise((resolve) => process.stdout.write(JSON.stringify(response), resolve));
// Imports may schedule legacy maintenance timers. This process handles one call.
process.exit(0);
