import type { RequestTrace, TraceSpan } from "#lib/types";

export const SUB_SPAN_KINDS = new Set(["postgres", "postgresql", "mysql", "redis", "cache_extension", "cache-extension", "secret", "secrets"]);

const SPAN_META: Record<string, [color: string, label: string]> = {
  external: ["var(--color-text-muted)", "External"],
  gateway: ["var(--color-red)", "API GW"],
  service: ["var(--color-primary)", "Service"],
  http: ["var(--color-primary)", "HTTP"],
  sql: ["var(--color-blue)", "SQL"],
  lambda: ["var(--chart-6)", "Lambda"],
  eventbridge: ["var(--color-blue)", "EventBridge"],
  pipe: ["var(--color-blue)", "Pipe"],
  dynamodb: ["var(--topology-dynamodb)", "DynamoDB"],
  queue: ["var(--color-amber)", "SQS"],
  sqs: ["var(--color-amber)", "SQS"],
  topic: ["var(--color-primary)", "SNS"],
  dlq: ["var(--color-red)", "DLQ"],
  s3: ["var(--color-amber)", "S3"],
  cognito: ["var(--color-blue)", "Cognito"],
  secret: ["var(--chart-2)", "Secrets"],
  secrets: ["var(--chart-2)", "Secrets"],
  postgres: ["var(--color-blue)", "PostgreSQL"],
  postgresql: ["var(--color-blue)", "PostgreSQL"],
  mysql: ["var(--color-blue)", "MySQL"],
  redis: ["var(--color-amber)", "Redis"],
};

export const spanColor = (kind: string) => SPAN_META[kind.toLowerCase()]?.[0] ?? "var(--color-text-muted)";
export const spanKindLabel = (kind: string) => SPAN_META[kind.toLowerCase()]?.[1] ?? (kind.length > 9 ? `${kind.slice(0, 8)}…` : kind);
export const formatMs = (ms: number) => (ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(2)}s`);
export const formatSpanDuration = (span: TraceSpan) =>
  span.durationNs !== undefined && span.durationNs < 1_000_000 ? `${Math.round(span.durationNs / 1000)}µs` : formatMs(span.durationMs);

export interface WaterfallRow { span: TraceSpan; offsetPct: number; widthPct: number; depth: number }
export interface FlowNode { span: TraceSpan; calls: number }
export interface FlowGraph { nodes: FlowNode[]; edges: [number, number][] }

const statusRank = (s: string) => (s === "error" ? 3 : s === "client_error" ? 2 : s === "ok" ? 1 : 0);
export const worstSpanStatus = (a: TraceSpan["status"], b: TraceSpan["status"]) => (statusRank(a) >= statusRank(b) ? a : b);

const isDistributed = (spans: TraceSpan[]) => spans.some((s) => s.id);
const startTimes = (spans: TraceSpan[]) => new Map(spans.map((s) => [s, s.startedAt ? Date.parse(s.startedAt) : 0]));
const spansById = (spans: TraceSpan[]) => new Map(spans.flatMap((s) => (s.id ? [[s.id, s] as const] : [])));

export function orderSpans(spans: TraceSpan[]): TraceSpan[] {
  if (!isDistributed(spans)) return spans;
  const start = startTimes(spans);
  const byStart = (a: TraceSpan, b: TraceSpan) => start.get(a)! - start.get(b)!;
  const byId = spansById(spans);
  const children = new Map<string, TraceSpan[]>();
  const roots: TraceSpan[] = [];
  for (const s of spans) {
    if (s.parentId && s.parentId !== s.id && byId.has(s.parentId)) {
      (children.get(s.parentId) ?? children.set(s.parentId, []).get(s.parentId)!).push(s);
    } else roots.push(s);
  }
  const ordered: TraceSpan[] = [];
  const visited = new Set<TraceSpan>();
  const visit = (s: TraceSpan) => {
    if (visited.has(s)) return;
    visited.add(s);
    ordered.push(s);
    for (const c of (children.get(s.id ?? "") ?? []).sort(byStart)) visit(c);
  };
  for (const r of roots.sort(byStart)) visit(r);
  for (const s of spans) visit(s);
  return ordered;
}

function spanDepths(spans: TraceSpan[]): Map<TraceSpan, number> {
  const byId = spansById(spans);
  const depths = new Map<TraceSpan, number>();
  const depthOf = (s: TraceSpan, seen: Set<TraceSpan>): number => {
    const known = depths.get(s);
    if (known !== undefined) return known;
    const parent = s.parentId ? byId.get(s.parentId) : undefined;
    seen.add(s);
    const d = parent && !seen.has(parent) ? depthOf(parent, seen) + 1 : 0;
    depths.set(s, d);
    return d;
  };
  for (const s of spans) depthOf(s, new Set());
  return depths;
}

export function buildWaterfall(spans: TraceSpan[], total: number, startedAt?: string): WaterfallRow[] {
  if (total <= 0) return spans.map((span) => ({ span, offsetPct: 0, widthPct: 2, depth: 0 }));
  const depths = spanDepths(spans);
  const traceStart = startedAt ? Date.parse(startedAt) : 0;
  let cum = 0, containerStart = 0, containerDur = total;
  return spans.map((span) => {
    if (span.startedAt && startedAt) {
      const dur = span.durationNs === undefined ? span.durationMs : span.durationNs / 1_000_000;
      const offset = Math.max(0, Date.parse(span.startedAt) - traceStart);
      return { span, offsetPct: Math.min(100, (offset / total) * 100), widthPct: Math.max(0.5, Math.min(100 - (offset / total) * 100, (dur / total) * 100)), depth: depths.get(span)! };
    }
    const kind = span.kind.toLowerCase();
    const nested = SUB_SPAN_KINDS.has(kind);
    let offsetMs: number;
    if (nested) offsetMs = Math.max(containerStart, containerStart + containerDur - span.durationMs);
    else {
      offsetMs = cum;
      if (kind === "lambda" || kind === "ecs") { containerStart = cum; containerDur = span.durationMs; }
      cum += span.durationMs;
    }
    return { span, offsetPct: (offsetMs / total) * 100, widthPct: Math.max(0.5, (span.durationMs / total) * 100), depth: nested ? 1 : 0 };
  });
}

export function buildServiceFlow(spans: TraceSpan[]): FlowGraph {
  if (!isDistributed(spans)) {
    return { nodes: spans.map((span) => ({ span, calls: 1 })), edges: spans.slice(1).map((_, i) => [i, i + 1]) };
  }
  const start = startTimes(spans);
  const keyOf = (s: TraceSpan) => `${s.kind}\n${s.service ?? s.name}`;
  const groups = new Map<string, TraceSpan[]>();
  for (const s of [...spans].sort((a, b) => start.get(a)! - start.get(b)!)) {
    (groups.get(keyOf(s)) ?? groups.set(keyOf(s), []).get(keyOf(s))!).push(s);
  }
  const index = new Map([...groups.keys()].map((k, i) => [k, i]));
  const nodes = [...groups.values()].map((group) => {
    let first = Infinity, last = -Infinity;
    let status: TraceSpan["status"] = "ok";
    for (const s of group) {
      first = Math.min(first, start.get(s)!);
      last = Math.max(last, start.get(s)! + s.durationMs);
      status = worstSpanStatus(status, s.status);
    }
    return { span: { ...group[0], name: group[0].service ?? group[0].name, durationMs: last - first, status }, calls: group.length };
  });
  const byId = spansById(spans);
  const seen = new Set<string>();
  const edges: [number, number][] = [];
  for (const s of spans) {
    const parent = s.parentId ? byId.get(s.parentId) : undefined;
    if (!parent) continue;
    const from = index.get(keyOf(parent))!, to = index.get(keyOf(s))!;
    if (from !== to && !seen.has(`${from}>${to}`)) { seen.add(`${from}>${to}`); edges.push([from, to]); }
  }
  return { nodes, edges };
}

export function traceTitle(trace: RequestTrace): string {
  if (trace.method && trace.path) return `${trace.method} ${trace.path}`;
  if (trace.path) return trace.path;
  const find = (...kinds: string[]) => trace.spans.find((s) => kinds.includes(s.kind));
  const eb = find("eventbridge"); if (eb) return `EventBridge → ${eb.name}`;
  const s3 = find("s3"); if (s3) return `S3 → ${s3.name}`;
  const cog = find("cognito");
  if (cog) {
    const fn = find("lambda");
    const src = cog.meta?.triggerSource ?? cog.meta?.trigger ?? cog.name;
    return fn ? `Cognito ${src} → ${fn.name}` : `Cognito ${src}`;
  }
  const topic = find("topic"); if (topic) return `SNS → ${topic.name}`;
  const q = find("queue", "dlq"); if (q) return `ESM → ${q.name}`;
  const ext = find("external"); if (ext) return `Direct invoke from ${ext.name}`;
  const fn = find("lambda"); if (fn) return `Invoke: ${fn.name}`;
  const task = find("ecs"); if (task) return `RunTask: ${task.name}`;
  return (trace.spans.find((s) => !s.parentId) ?? trace.spans[0])?.name || `trace:${trace.id.slice(0, 8)}`;
}
