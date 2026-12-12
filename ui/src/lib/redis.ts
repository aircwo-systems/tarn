import type { InfraProbe, RedisAuthOptions, RedisKeySummary } from "#lib/types";

export const REDIS_VIEWER_CHANNEL = "tarn-redis-viewer";
export const REDIS_VIEWER_TAB_ID =
  typeof crypto !== "undefined" && typeof crypto.randomUUID === "function" ? crypto.randomUUID() : `tab-${Math.random().toString(36).slice(2)}`;

export function notifyRedisMutation(targetId: string, db = 0) {
  try {
    const ch = new BroadcastChannel(REDIS_VIEWER_CHANNEL);
    ch.postMessage({ type: "keys-mutated", sender: REDIS_VIEWER_TAB_ID, targetId, db, at: Date.now() });
    ch.close();
  } catch {}
}

export const redisProbeId = (p: Pick<InfraProbe, "kind" | "host" | "port">) => `${p.kind}-${p.host}-${p.port}`;
export const isRedisProbeKind = (kind?: string) => {
  const k = (kind ?? "").toLowerCase();
  return k === "redis" || k === "rediss";
};
export const redisStatusTone = (status?: string): "green" | "amber" | "red" | "neutral" => {
  const s = (status ?? "").toLowerCase();
  return s === "connected" ? "green" : s === "refused" ? "amber" : s === "unreachable" || s === "error" ? "red" : "neutral";
};
export const redisTypeTone = (type?: string): "green" | "amber" | "red" | "neutral" => {
  const t = (type ?? "").toLowerCase();
  return t === "string" ? "green" : t === "hash" || t === "zset" || t === "stream" ? "amber" : "neutral";
};

export function formatRedisTTL(ttlMs: number): string {
  if (ttlMs === -1) return "No expiry";
  if (ttlMs <= -2) return "Expired";
  const sec = Math.ceil(ttlMs / 1000);
  if (sec < 60) return `${sec}s`;
  const mins = Math.floor(sec / 60), remS = sec % 60;
  if (mins < 60) return remS ? `${mins}m ${remS}s` : `${mins}m`;
  const hrs = Math.floor(mins / 60), remM = mins % 60;
  if (hrs < 24) return remM ? `${hrs}h ${remM}m` : `${hrs}h`;
  const days = Math.floor(hrs / 24), remH = hrs % 24;
  return remH ? `${days}d ${remH}h` : `${days}d`;
}

export function formatUptime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return "--";
  if (seconds < 60) return `${seconds}s`;
  const mins = Math.floor(seconds / 60);
  if (mins < 60) return `${mins}m`;
  const hrs = Math.floor(mins / 60);
  return hrs < 24 ? `${hrs}h ${mins % 60}m` : `${Math.floor(hrs / 24)}d ${hrs % 24}h`;
}

export function tryPrettyJson(raw: string): { formatted: string; isJson: boolean } {
  const t = raw.trim();
  if (t.startsWith("{") || t.startsWith("[")) {
    try { return { formatted: JSON.stringify(JSON.parse(t), null, 2), isJson: true }; } catch {}
  }
  return { formatted: raw, isJson: false };
}

export interface RedisKeyGroup { prefix: string; keys: RedisKeySummary[] }

export function groupRedisKeysByPrefix(keys: RedisKeySummary[], delimiter = ":"): RedisKeyGroup[] {
  const map = new Map<string, RedisKeySummary[]>();
  for (const k of keys) {
    const idx = k.key.indexOf(delimiter);
    const prefix = idx > 0 ? k.key.slice(0, idx) : "(root)";
    (map.get(prefix) ?? map.set(prefix, []).get(prefix)!).push(k);
  }
  return [...map.entries()]
    .sort(([a], [b]) => (a === "(root)" ? 1 : b === "(root)" ? -1 : a.localeCompare(b)))
    .map(([prefix, list]) => ({ prefix, keys: list }));
}

const AUTH_PREFIX = "tarn-redis-auth:";
export function loadRedisSessionAuth(targetId: string): Omit<RedisAuthOptions, "db"> {
  if (typeof sessionStorage === "undefined") return {};
  try {
    const raw = sessionStorage.getItem(AUTH_PREFIX + targetId);
    if (!raw) return {};
    const p = JSON.parse(raw) as Partial<RedisAuthOptions>;
    return { username: typeof p.username === "string" ? p.username : "", password: typeof p.password === "string" ? p.password : "", tls: p.tls === true };
  } catch { return {}; }
}

export function saveRedisSessionAuth(targetId: string, auth: Omit<RedisAuthOptions, "db">) {
  if (typeof sessionStorage === "undefined") return;
  try {
    if (!auth.username && !auth.password && !auth.tls) sessionStorage.removeItem(AUTH_PREFIX + targetId);
    else sessionStorage.setItem(AUTH_PREFIX + targetId, JSON.stringify(auth));
  } catch {}
}
