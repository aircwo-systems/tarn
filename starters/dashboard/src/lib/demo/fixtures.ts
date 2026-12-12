import type { Activity, Worker, Workspace } from "./models";

export const workers: readonly Worker[] = [
  {
    id: "wrk_01",
    name: "ingest-01",
    pool: "Ingestion",
    status: "running",
    concurrency: 8,
    completed: 12842,
    latencyMs: 142,
    currentTask: "Import customer records",
    history: [14, 18, 16, 25, 22, 31, 28, 36, 32, 42, 39, 46],
  },
  {
    id: "wrk_02",
    name: "transform-01",
    pool: "Processing",
    status: "running",
    concurrency: 4,
    completed: 9641,
    latencyMs: 238,
    currentTask: "Normalize event payloads",
    history: [10, 12, 20, 17, 23, 18, 27, 31, 28, 34, 30, 38],
  },
  {
    id: "wrk_03",
    name: "dispatch-01",
    pool: "Delivery",
    status: "running",
    concurrency: 12,
    completed: 18620,
    latencyMs: 86,
    currentTask: "Deliver outbound webhooks",
    history: [22, 30, 25, 37, 34, 43, 38, 48, 42, 51, 46, 54],
  },
  {
    id: "wrk_04",
    name: "archive-01",
    pool: "Storage",
    status: "idle",
    concurrency: 2,
    completed: 4812,
    latencyMs: 64,
    currentTask: null,
    history: [8, 12, 7, 9, 5, 4, 6, 3, 2, 1, 0, 0],
  },
  {
    id: "wrk_05",
    name: "index-01",
    pool: "Processing",
    status: "paused",
    concurrency: 4,
    completed: 7326,
    latencyMs: 175,
    currentTask: null,
    history: [18, 24, 20, 28, 22, 17, 12, 0, 0, 0, 0, 0],
  },
  {
    id: "wrk_06",
    name: "sync-01",
    pool: "Ingestion",
    status: "error",
    concurrency: 2,
    completed: 3204,
    latencyMs: 1200,
    currentTask: null,
    history: [12, 16, 13, 20, 17, 9, 5, 2, 0, 0, 0, 0],
  },
];

export const activity: readonly Activity[] = [
  {
    id: "evt_01",
    timestamp: "2026-09-29T14:32:18Z",
    level: "success",
    resource: "dispatch-01",
    message: "Batch complete. Delivered 128 webhooks.",
  },
  {
    id: "evt_02",
    timestamp: "2026-09-29T14:32:12Z",
    level: "info",
    resource: "ingest-01",
    message: "Started import for customer records.",
  },
  {
    id: "evt_03",
    timestamp: "2026-09-29T14:31:58Z",
    level: "error",
    resource: "sync-01",
    message: "Upstream connection timed out after 3 attempts.",
  },
  {
    id: "evt_04",
    timestamp: "2026-09-29T14:31:42Z",
    level: "success",
    resource: "transform-01",
    message: "Processed 64 event payloads in 238 ms.",
  },
  {
    id: "evt_05",
    timestamp: "2026-09-29T14:30:26Z",
    level: "warning",
    resource: "index-01",
    message: "Worker paused by operator. Waiting tasks retained.",
  },
  {
    id: "evt_06",
    timestamp: "2026-09-29T14:30:04Z",
    level: "info",
    resource: "archive-01",
    message: "Queue drained. Worker is idle.",
  },
];

export const throughput = [
  84, 92, 88, 108, 102, 118, 112, 132, 124, 142, 136, 148,
];

export const latencyTrend = [
  210, 188, 204, 176, 192, 168, 181, 160, 172, 154, 149, 142,
];

export const errorTrend = [0, 1, 0, 0, 2, 1, 0, 3, 1, 0, 2, 1];

/** Event counts per interval with the worst level seen: 0 ok, 1 warning, 2 error. */
export const eventPulse: readonly { count: number; severity: 0 | 1 | 2 }[] = [
  { count: 3, severity: 0 },
  { count: 5, severity: 0 },
  { count: 2, severity: 1 },
  { count: 6, severity: 0 },
  { count: 4, severity: 0 },
  { count: 0, severity: 0 },
  { count: 7, severity: 2 },
  { count: 5, severity: 0 },
  { count: 3, severity: 1 },
  { count: 8, severity: 0 },
  { count: 6, severity: 0 },
  { count: 4, severity: 0 },
];

export const workspaces: readonly Workspace[] = [
  { id: "default", name: "Default", resources: 24, archivedAt: null },
  { id: "staging", name: "Staging", resources: 11, archivedAt: null },
  { id: "load-test", name: "Load test", resources: 6, archivedAt: null },
  {
    id: "migration-q3",
    name: "Migration Q3",
    resources: 9,
    archivedAt: "2026-09-12T09:00:00Z",
  },
];
