import type { FunctionSummary, OverviewResponse, RequestTrace, TraceSpan } from "#lib/types";
import { SUB_SPAN_KINDS, spanKindLabel } from "#lib/trace-utils";

export interface FunctionCaller {
  key: string;
  kind: "gateway" | "queue" | "stream" | "eventbridge" | "topic" | "stepfunctions" | "observed";
  label: string;
  detail: string;
  href?: string;
  state?: "ok" | "warn" | "error" | "off";
  meta?: string;
}

export interface FunctionInvocation {
  id: string; traceId: string; startedAt: string; durationMs: number;
  status: "ok" | "error"; callerKind: string; callerName: string; title: string; downstream: TraceSpan[];
}

export interface FunctionDependency { key: string; kind: string; name: string; detail: string; calls: number; errors: number }

export function refersToFunction(ref: string | undefined, fn: Pick<FunctionSummary, "name" | "arn">): boolean {
  if (!ref) return false;
  if (ref === fn.name || ref === fn.arn) return true;
  return new RegExp(`function:${fn.name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?:[:/"]|$)`).test(ref);
}

const lastSegment = (arn?: string) => (arn ? arn.split(/[:/]/).filter(Boolean).pop() ?? arn : "");
const resultState = (res?: string): FunctionCaller["state"] => {
  if (!res) return undefined;
  const r = res.toLowerCase();
  return r.includes("fail") || r.includes("error") ? "error" : r.includes("throttl") || r.includes("disabled") ? "warn" : "ok";
};
const routeLabel = (r: { method?: string; path?: string; routeKey: string }) => (r.method && r.path ? `${r.method} ${r.path}` : r.routeKey);

export function configuredCallers(fn: FunctionSummary, data: OverviewResponse | null): FunctionCaller[] {
  if (!data) return [];
  const callers: FunctionCaller[] = [];
  for (const gw of data.gateways ?? []) {
    for (const r of gw.routeDetails ?? []) {
      if (refersToFunction(r.integrationTarget, fn)) {
        callers.push({ key: `gw:${gw.apiId}:${r.routeKey}`, kind: "gateway", label: routeLabel(r), detail: gw.name, href: "gateways", meta: r.integrationType });
      }
    }
  }
  for (const m of data.eventSourceMappings ?? []) {
    if (!refersToFunction(m.functionName, fn)) continue;
    const isStream = (m.sourceType ?? "").toLowerCase().includes("dynamo") || (m.eventSourceArn ?? "").includes(":stream/");
    callers.push({
      key: `esm:${m.uuid}`, kind: isStream ? "stream" : "queue",
      label: m.sourceName || m.queueName || lastSegment(m.eventSourceArn),
      detail: `${isStream ? "Stream" : "SQS"} · batch ${m.batchSize}${m.filterCriteria?.Filters?.length ? " · filtered" : ""}`,
      href: isStream ? "dynamodb" : "queues",
      state: m.state.toLowerCase() !== "enabled" ? "off" : resultState(m.lastResult),
      meta: m.lastResult,
    });
  }
  for (const rule of data.eventBridgeRules ?? []) {
    for (const t of rule.targets ?? []) {
      if (!refersToFunction(t.arn, fn)) continue;
      callers.push({
        key: `eb:${rule.name}:${t.id}`, kind: "eventbridge", label: rule.name,
        detail: rule.scheduleExpression || "Event pattern",
        href: `eventbridge?rule=${encodeURIComponent(rule.name)}`,
        state: rule.state !== "ENABLED" ? "off" : resultState(t.lastResult ?? rule.lastResult),
        meta: rule.nextRunAt ? `next ${rule.nextRunAt}` : undefined,
      });
    }
  }
  for (const sub of data.subscriptions ?? []) {
    if (sub.protocol === "lambda" && refersToFunction(sub.endpoint, fn)) {
      callers.push({
        key: `sns:${sub.subscriptionArn}`, kind: "topic", label: sub.topicName,
        detail: `SNS${sub.filterPolicy ? " · filtered" : ""}${sub.rawMessageDelivery ? " · raw" : ""}`, href: "sns",
      });
    }
  }
  for (const sm of data.stateMachines ?? []) {
    if (refersToFunction(sm.definition, fn) || (sm.definition ?? "").includes(`"${fn.name}"`)) {
      callers.push({ key: `sfn:${sm.arn}`, kind: "stepfunctions", label: sm.name, detail: `Step Functions · ${sm.type.toLowerCase()}`, href: "stepfunctions" });
    }
  }
  return callers;
}

export function invocationsFromTraces(fn: FunctionSummary, traces: RequestTrace[] | undefined): FunctionInvocation[] {
  const out: FunctionInvocation[] = [];
  for (const trace of traces ?? []) {
    trace.spans.forEach((span, idx) => {
      if (span.kind.toLowerCase() !== "lambda" || !refersToFunction(span.name, fn)) return;
      let caller: TraceSpan | undefined;
      for (let i = idx - 1; i >= 0; i--) {
        if (!SUB_SPAN_KINDS.has(trace.spans[i].kind.toLowerCase())) { caller = trace.spans[i]; break; }
      }
      const downstream: TraceSpan[] = [];
      for (let i = idx + 1; i < trace.spans.length && SUB_SPAN_KINDS.has(trace.spans[i].kind.toLowerCase()); i++) {
        downstream.push(trace.spans[i]);
      }
      const req = trace.method && trace.path ? `${trace.method} ${trace.path}` : "";
      out.push({
        id: `${trace.id}:${idx}`, traceId: trace.id, startedAt: trace.startedAt, durationMs: span.durationMs,
        status: span.status === "error" || downstream.some((s) => s.status === "error") ? "error" : "ok",
        callerKind: caller?.kind ?? "direct",
        callerName: caller?.name ?? (req || "Direct invoke"),
        title: req || (caller ? `${spanKindLabel(caller.kind)} → ${caller.name}` : "Direct invoke"),
        downstream,
      });
    });
  }
  return out.sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt));
}

export function observedCallers(invocations: FunctionInvocation[]): FunctionCaller[] {
  const counts = new Map<string, { kind: string; name: string; n: number }>();
  for (const inv of invocations) {
    const key = `${inv.callerKind}:${inv.callerName}`;
    const entry = counts.get(key) ?? { kind: inv.callerKind, name: inv.callerName, n: 0 };
    entry.n++;
    counts.set(key, entry);
  }
  return [...counts.values()]
    .sort((a, b) => b.n - a.n)
    .map((c) => ({ key: `obs:${c.kind}:${c.name}`, kind: "observed", label: c.name, detail: `${c.kind === "direct" ? "Direct" : spanKindLabel(c.kind)} · seen ${c.n}×` }));
}

export function dependencies(fn: FunctionSummary, data: OverviewResponse | null, invocations: FunctionInvocation[]): FunctionDependency[] {
  const deps = new Map<string, FunctionDependency>();
  for (const c of data?.connections ?? []) {
    if (c.sourceFunction !== fn.name || c.targetKind === "apigw-lambda") continue;
    const key = `${c.targetKind}:${c.targetName}`;
    deps.set(key, { key, kind: c.targetKind, name: c.targetName, detail: c.targetHost ? `${c.targetHost}:${c.targetPort}` : c.evidence, calls: 0, errors: 0 });
  }
  for (const inv of invocations) {
    for (const s of inv.downstream) {
      const kind = s.kind.toLowerCase();
      const key = [...deps.keys()].find((k) => k.endsWith(`:${s.name}`)) ?? `${kind}:${s.name}`;
      const dep = deps.get(key) ?? { key, kind, name: s.name, detail: "seen in traces", calls: 0, errors: 0 };
      dep.calls++;
      if (s.status === "error") dep.errors++;
      deps.set(key, dep);
    }
  }
  return [...deps.values()].sort((a, b) => b.calls - a.calls || a.name.localeCompare(b.name));
}

export function inputExamples(fn: FunctionSummary, data: OverviewResponse | null): { label: string; body: string }[] {
  const out: { label: string; body: string }[] = [];
  for (const gw of data?.gateways ?? []) {
    for (const r of gw.routeDetails ?? []) {
      if (r.bodyExample == null || !refersToFunction(r.integrationTarget, fn)) continue;
      out.push({ label: routeLabel(r), body: typeof r.bodyExample === "string" ? r.bodyExample : JSON.stringify(r.bodyExample, null, 2) });
    }
  }
  return out;
}

export function percentile(values: number[], p: number): number {
  if (!values.length) return 0;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.min(sorted.length - 1, Math.floor((p / 100) * sorted.length))];
}
