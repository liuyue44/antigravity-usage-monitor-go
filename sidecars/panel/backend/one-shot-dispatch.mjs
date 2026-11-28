import { readFileSync } from 'node:fs';

// The dispatcher owns stdout; legacy diagnostics must not corrupt its reply.
console.log = console.info = (...args) => console.error(...args);

async function dispatch() {
  const { pathname, method, data } = JSON.parse(readFileSync(0, 'utf8'));
  if (typeof pathname !== 'string' || typeof method !== 'string') {
    throw new TypeError('Expected pathname and method');
  }
  const { dispatchBridgeApiRequest } = await import('./api-actions.mjs');
  const result = await dispatchBridgeApiRequest(pathname, method, data, {
    onRestart() {},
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
