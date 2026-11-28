import { join } from 'node:path';
import { DATA_DIR } from './runtime-paths.mjs';

export const BRIDGE_LEASE_FILE = join(DATA_DIR, 'window-bridge-lease.json');
export const BRIDGE_LEASE_TTL_MS = 45_000;
export const BRIDGE_LEASE_PEER_TTL_MS = 30_000;

export function isBridgeLeasePidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  if (pid === process.pid) return true;
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    return err?.code === 'EPERM';
  }
}

export function hasFreshSidecarLease(lease, now = Date.now()) {
  if (!lease) return false;
  const age = now - Number(lease.updatedAtMs || 0);
  const role = lease.role || lease.peers?.[lease.pid]?.role;
  if (role === 'sidecar' && age >= 0 && age < BRIDGE_LEASE_TTL_MS &&
      isBridgeLeasePidAlive(Number(lease.pid))) {
    return true;
  }
  // A sidecar joining behind the daemon advertises itself before the daemon releases the lease.
  return Object.entries(lease.peers || {}).some(([pid, peer]) => {
    const peerAge = now - Number(peer?.updatedAtMs || 0);
    return peer?.role === 'sidecar' && peerAge >= 0 && peerAge < BRIDGE_LEASE_PEER_TTL_MS &&
      isBridgeLeasePidAlive(Number(pid));
  });
}
