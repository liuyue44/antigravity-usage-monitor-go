/**
 * @fileoverview 零业务状态依赖的静态资源读取与本机回环请求来源校验工具。
 *
 * 独立于 `./config.mjs` 与 `./api-actions.mjs`，使宿主入口 `main.mjs` 在生产环境下无需加载完整后端图谱与轨迹缓存。
 */

import { existsSync, readFileSync, promises as fsPromises } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { BRIDGE_LEASE_TTL_MS } from './bridge-lease.mjs';
import { DATA_DIR } from './runtime-paths.mjs';
import { normalizeHostThemeSnapshot } from '../shared/host-theme.mjs';

function resolveHttpHelperPanelDir() {
  const modDir = dirname(fileURLToPath(import.meta.url));
  return /[\\/]backend$/i.test(modDir) ? dirname(modDir) : modDir;
}

/**
 * 轻量同步读取最近一次采集到的宿主主题快照（优先新鲜的桥接租约，其次持久化缓存），
 * 供 `main.mjs` 在 `GET /` 阶段零延迟注入首帧兜底样式，不引入重型后端依赖。
 *
 * @param {{ dataDir?: string, nowMs?: number }} [options]
 */
export function readCachedHostThemeSnapshotSync({
  dataDir = '',
  nowMs = Date.now(),
} = {}) {
  const baseDir = String(dataDir || '').trim() || DATA_DIR;
  if (!baseDir) return null;

  try {
    const leasePath = join(baseDir, 'window-bridge-lease.json');
    if (existsSync(leasePath)) {
      const lease = JSON.parse(readFileSync(leasePath, 'utf8'));
      const updatedAtMs = Number(lease?.updatedAtMs || 0);
      if (updatedAtMs > 0 && nowMs - updatedAtMs >= -5000 && nowMs - updatedAtMs <= BRIDGE_LEASE_TTL_MS) {
        const leaseTheme = normalizeHostThemeSnapshot(lease?.hostTheme);
        if (leaseTheme) return leaseTheme;
      }
    }
  } catch {
    // 忽略租约读取或瞬态解析错误
  }

  try {
    const cachePath = join(baseDir, 'host-theme-cache.json');
    if (existsSync(cachePath)) {
      return normalizeHostThemeSnapshot(JSON.parse(readFileSync(cachePath, 'utf8')));
    }
  } catch {
    // 忽略缓存文件损坏或不存在
  }

  return null;
}

/**
 * 判断输入值是否为非数组普通对象（Plain Object）。
 *
 * @param {unknown} v
 * @returns {boolean}
 */
export function isPlainObject(v) {
  return Boolean(v) && typeof v === 'object' && !Array.isArray(v);
}

/**
 * 异步读取 `sidecars/panel` 目录下的静态资源文件（兼容单元测试同步沙箱）。
 *
 * @param {string} relPath 相对路径
 * @returns {Promise<string>}
 */
export const readLocalAsync = async (relPath) => {
  const fullPath = join(resolveHttpHelperPanelDir(), relPath);
  if (typeof fsPromises !== 'undefined' && fsPromises?.readFile) {
    return fsPromises.readFile(fullPath, 'utf8');
  }
  return readFileSync(fullPath, 'utf8');
};

// Keep the HTTP copy in the serving isolate; CDP injection uses the uncached reader.
const cachedPanelAssets = new Map();

export async function readCachedPanelAsset(relPath) {
  if (typeof fsPromises === 'undefined') return readLocalAsync(relPath);
  const fullPath = join(resolveHttpHelperPanelDir(), relPath);
  const { mtimeMs, size } = await fsPromises.stat(fullPath);
  const cached = cachedPanelAssets.get(fullPath);
  if (cached?.mtimeMs === mtimeMs && cached.size === size) return cached.content;
  const content = fsPromises.readFile(fullPath, 'utf8');
  cachedPanelAssets.set(fullPath, { mtimeMs, size, content });
  try {
    return await content;
  } catch (err) {
    if (cachedPanelAssets.get(fullPath)?.content === content) cachedPanelAssets.delete(fullPath);
    throw err;
  }
}

/**
 * 校验请求是否来自本机回环同端口地址 (`127.0.0.1` / `localhost` / `[::1]`) 或受信 Webview Origin，
 * 阻止跨端口本地服务（如本地其他端口的开发服务器）或跨站 DNS Rebinding 访问 API。
 *
 * @param {object} req
 * @returns {boolean}
 */
export function isLocalHostRequest(req) {
  if (!req?.headers) return true;
  const host = String(req.headers.host || '').trim().toLowerCase();
  const hostMatch = host.match(/^(127\.0\.0\.1|localhost|\[::1\])(?::(\d+))?$/);
  if (host && !hostMatch) {
    return false;
  }
  const origin = String(req.headers.origin || '').trim().toLowerCase();
  if (origin && /^vscode-webview:\/\/[a-z0-9._-]+$/.test(origin)) {
    return true;
  }
  const secFetchSite = String(req.headers['sec-fetch-site'] || '').toLowerCase();
  if (secFetchSite === 'cross-site') {
    return false;
  }
  if (origin) {
    const originMatch = origin.match(
      /^(https?):\/\/(127\.0\.0\.1|localhost|\[::1\])(?::(\d+))?$/
    );
    if (!originMatch) {
      return false;
    }
    if (hostMatch) {
      const defaultPort = originMatch[1] === 'https' ? '443' : '80';
      const originPort = originMatch[3] || defaultPort;
      const hostPort = hostMatch[2] || defaultPort;
      if (originPort !== hostPort) {
        return false;
      }
    }
  }
  return true;
}
