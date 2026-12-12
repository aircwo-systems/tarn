import { fetchAllLogEvents } from "#lib/api";
import type { LogEvent } from "#lib/types";

export const PULSE_WINDOW_MS = 60_000;
export const PULSE_BUCKETS = 16;
const ERROR_WINDOW_MS = 5 * 60_000;

export interface LogPulse {
  status: "loading" | "ready" | "unavailable";
  sampledAt: number; now: number; bars: number[]; severity: number[];
  recentErrors: number; recentWarnings: number; lastEventAt: number; lastLevel: string;
}

let sample = $state<LogEvent[]>([]);
let now = $state(Date.now());
let status = $state<LogPulse["status"]>("loading");
let sampledAt = $state(0);
let handle: ReturnType<typeof setInterval> | null = null;
let controller: AbortController | null = null;
let consumers = 0;
let generation = 0;

const isHidden = () => {
  try { return typeof document !== "undefined" && !!(document as unknown as { hidden?: boolean }).hidden; }
  catch { return false; }
};

function beginPolling() {
  if (handle) return;
  void poll();
  handle = setInterval(poll, 4_000);
}

function haltPolling() {
  if (handle) { clearInterval(handle); handle = null; }
  controller?.abort();
}

function handleVisibilityChange() {
  if (!consumers) return;
  if (isHidden()) haltPolling(); else beginPolling();
}

async function poll() {
  controller?.abort();
  const ctrl = (controller = new AbortController());
  const gen = generation;
  try {
    const res = await fetchAllLogEvents({ limit: 200, order: "desc" }, ctrl.signal);
    if (gen !== generation) return;
    sample = res.events ?? [];
    sampledAt = Date.now();
    status = "ready";
  } catch {
    if (!ctrl.signal.aborted && gen === generation) status = "unavailable";
  } finally {
    if (controller === ctrl) controller = null;
    now = Date.now();
  }
}

export function resetLogPulse() {
  generation++;
  controller?.abort();
  controller = null;
  sample = [];
  sampledAt = 0;
  status = "loading";
  now = Date.now();
  if (handle) void poll();
}

export function startLogPulse(): () => void {
  consumers++;
  if (consumers === 1) try { document?.addEventListener?.("visibilitychange", handleVisibilityChange); } catch {}
  if (!isHidden()) beginPolling();
  let stopped = false;
  return () => {
    if (stopped) return;
    stopped = true;
    consumers = Math.max(0, consumers - 1);
    if (consumers === 0) {
      haltPolling();
      try { document?.removeEventListener?.("visibilitychange", handleVisibilityChange); } catch {}
    }
  };
}

const pulse = $derived.by<LogPulse>(() => {
  const bars = new Array<number>(PULSE_BUCKETS).fill(0);
  const severity = new Array<number>(PULSE_BUCKETS).fill(0);
  const bucketMs = PULSE_WINDOW_MS / PULSE_BUCKETS;
  let recentErrors = 0, recentWarnings = 0, lastEventAt = 0, lastLevel = "";
  for (const ev of sample) {
    const ts = Date.parse(ev.timestamp);
    if (Number.isNaN(ts)) continue;
    if (ts > lastEventAt) { lastEventAt = ts; lastLevel = ev.level; }
    const age = now - ts;
    if (age <= ERROR_WINDOW_MS) {
      if (ev.level === "ERROR") recentErrors++;
      else if (ev.level === "WARN") recentWarnings++;
    }
    if (age < 0 || age >= PULSE_WINDOW_MS) continue;
    const idx = PULSE_BUCKETS - 1 - Math.floor(age / bucketMs);
    bars[idx]++;
    severity[idx] = Math.max(severity[idx], ev.level === "ERROR" ? 2 : ev.level === "WARN" ? 1 : 0);
  }
  return { bars, severity, recentErrors, recentWarnings, lastEventAt, lastLevel, status, sampledAt, now };
});

export const getLogPulse = (): LogPulse => pulse;
