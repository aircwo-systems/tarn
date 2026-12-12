import type { GatewaySummary, RouteDetail, ChaosRound, ChaosRoundExample } from "./types";

const POSTMAN_SCHEMA = "https://schema.getpostman.com/json/collection/v2.1.0/collection.json";

export const slugify = (v: string) => v.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "") || "gateway";
export const postmanPath = (path: string) => (!path || path === "/" ? "" : path.replace(/\{([a-zA-Z0-9_]+)\+?\}/g, "{{$1}}"));
export const routeVariableNames = (path: string) => [...new Set([...path.matchAll(/\{([a-zA-Z0-9_]+)\+?\}/g)].map((m) => m[1]).filter(Boolean))];
export const normalizeTemplate = (t: string) => t.split("\n").map((l) => l.trim()).filter(Boolean).join("\n");

function normalizeUrl(raw: string, originOnly: boolean): string {
  try {
    const parsed = new URL(raw);
    if (["0.0.0.0", "::", "[::]"].includes(parsed.hostname)) parsed.hostname = "127.0.0.1";
    return originOnly ? parsed.origin : parsed.href.replace(/\/$/, "");
  } catch {
    return raw;
  }
}

export const normalizeBaseUrl = (raw: string) => normalizeUrl(raw, true);
export const normalizeInvokeUrl = (raw: string) => normalizeUrl(raw, false);

export function parseTarget(target: string): { kind: string; name: string } {
  if (target.startsWith("sqs:")) return { kind: "SQS", name: target.slice(4) };
  if (target.startsWith("lambda:")) return { kind: "λ", name: target.slice(7) };
  return { kind: "", name: target };
}

function routeKeyParts(routeKey: string): { method: string; path: string } {
  if (routeKey === "$default") return { method: "$default", path: "/" };
  const i = routeKey.indexOf(" ");
  return i === -1 ? { method: "ANY", path: routeKey } : { method: routeKey.slice(0, i), path: routeKey.slice(i + 1) || "/" };
}

function buildItemBody(detail: RouteDetail): { mode: string; raw: string; options: unknown } | undefined {
  if (!["POST", "PUT", "PATCH"].includes((detail.method ?? "").toUpperCase())) return undefined;
  let raw = "{}";
  if (detail.bodyExample != null) raw = JSON.stringify(detail.bodyExample, null, 2);
  else if (detail.requestTemplates?.["application/json"]?.trim()) raw = normalizeTemplate(detail.requestTemplates["application/json"]);
  return { mode: "raw", raw, options: { raw: { language: "json" } } };
}

function buildItemHeaders(detail: RouteDetail): Array<{ key: string; value: string; type: string; description?: string }> {
  const headers: Array<{ key: string; value: string; type: string; description?: string }> = [];
  const add = (key: string, value: string, description?: string) => {
    if (!headers.some((h) => h.key.toLowerCase() === key.toLowerCase())) {
      headers.push(description ? { key, value, type: "text", description } : { key, value, type: "text" });
    }
  };
  if (["POST", "PUT", "PATCH"].includes((detail.method ?? "").toUpperCase())) add("Content-Type", "application/json");
  for (const [k, req] of Object.entries(detail.methodRequestParams ?? {})) {
    const m = k.match(/^method\.request\.header\.(.+)$/i);
    if (m?.[1]) add(m[1], "", req ? "Required" : "Optional");
  }
  for (const [k, v] of Object.entries(detail.requestParameters ?? {})) {
    const m = k.match(/(?:overwrite|append)\.header\.(.+)/i);
    if (m?.[1]) add(m[1], v);
  }
  return headers;
}

export function collectionVariables(gw: GatewaySummary): Array<{ key: string; value: string; type?: string }> {
  const vars = new Map<string, { key: string; value: string; type?: string }>([
    ["baseUrl", { key: "baseUrl", value: normalizeBaseUrl(gw.invokeUrl), type: "string" }],
    ["apiId", { key: "apiId", value: gw.apiId, type: "string" }],
    ["stage", { key: "stage", value: gw.defaultStage, type: "string" }],
    ["invokeBase", { key: "invokeBase", value: normalizeInvokeUrl(gw.invokeUrl), type: "string" }],
  ]);
  const routes = gw.routeDetails?.length
    ? gw.routeDetails.map((d) => ({ method: d.method ?? "", path: d.path ?? "" }))
    : (gw.routeKeys ?? []).map(routeKeyParts);
  for (const { method, path } of routes) {
    for (const v of routeVariableNames(path)) if (!vars.has(v)) vars.set(v, { key: v, value: "", type: "string" });
    if (method === "$default" && !vars.has("defaultPath")) vars.set("defaultPath", { key: "defaultPath", value: "", type: "string" });
  }
  return [...vars.values()];
}

const statusText = (code: number) =>
  code >= 500 ? "Internal Server Error" : code >= 400 ? "Bad Request" : code >= 300 ? "Redirect" : code >= 200 ? "OK" : "Unknown";

function buildChaosExamples(round: ChaosRound, request: Record<string, unknown>): unknown[] {
  const sources: ChaosRoundExample[] = round.examples?.length
    ? round.examples
    : round.statusCode
      ? [{ statusCode: round.statusCode, body: round.body, headers: round.headers, durationMs: round.durationMs }]
      : [];
  return sources.map((ex, i) => {
    const st = statusText(ex.statusCode);
    const label = sources.length === 1 ? "chaos probe" : `round ${i + 1} of ${sources.length}`;
    const isJson = ex.headers?.["Content-Type"]?.includes("json") ?? ex.body?.trimStart().startsWith("{") ?? false;
    return {
      name: `${ex.statusCode} ${st} — ${label}`,
      originalRequest: request,
      status: st,
      code: ex.statusCode,
      header: Object.entries(ex.headers ?? {}).map(([key, value]) => ({ key, value })),
      body: ex.body ?? "",
      _postman_previewlanguage: isJson ? "json" : "text",
    };
  });
}

function buildGatewayItems(gw: GatewaySummary, base: string, inlineDefault: boolean, chaosResults?: Map<string, ChaosRound>): unknown[] {
  if (gw.routeDetails?.length) {
    return gw.routeDetails.map((detail) => {
      const method = detail.method ?? "GET";
      const exportedMethod = method === "ANY" || method === "$default" ? "GET" : method.toUpperCase();
      const url = method === "$default" ? (inlineDefault ? `${base}/` : `${base}/{{defaultPath}}`) : `${base}${postmanPath(detail.path ?? "/")}`;
      let description =
        method === "ANY"
          ? `Generated from ${detail.routeKey}. Exported as GET placeholder${inlineDefault ? "." : " — change method as needed."}`
          : method === "$default" && !inlineDefault
            ? "Generated from $default route. Set {{defaultPath}} before sending."
            : `Generated from ${detail.routeKey}.`;
      if (detail.integrationTarget) {
        const { kind, name } = parseTarget(detail.integrationTarget);
        description += kind ? ` → ${kind} ${name}` : ` → ${name}`;
      }
      const request: Record<string, unknown> = { method: exportedMethod, header: buildItemHeaders(detail), url, description };
      const body = buildItemBody(detail);
      if (body) request.body = body;
      const round = chaosResults?.get(detail.routeKey);
      return { name: detail.routeKey, request, response: round ? buildChaosExamples(round, request) : [] };
    });
  }
  return (gw.routeKeys ?? []).map((routeKey) => {
    const { method, path } = routeKeyParts(routeKey);
    const exportedMethod = method === "ANY" || method === "$default" ? "GET" : method;
    const url = method === "$default" && !inlineDefault ? `${base}/{{defaultPath}}` : `${base}${postmanPath(path)}`;
    const description =
      !inlineDefault && method === "ANY"
        ? `Generated from ${routeKey}. Exported as GET placeholder.`
        : !inlineDefault && method === "$default"
          ? "Generated from $default route. Set {{defaultPath}} before sending."
          : `Generated from ${routeKey}.`;
    const request = {
      method: exportedMethod,
      header: exportedMethod === "GET" || exportedMethod === "HEAD" ? [] : [{ key: "Content-Type", value: "application/json", type: "text" }],
      url,
      description,
    };
    const round = chaosResults?.get(routeKey);
    return { name: routeKey, request, response: round ? buildChaosExamples(round, request) : [] };
  });
}

export const collectionItems = (gw: GatewaySummary, chaosResults?: Map<string, ChaosRound>) =>
  buildGatewayItems(gw, "{{invokeBase}}", false, chaosResults);

export const buildPostmanCollection = (gw: GatewaySummary, chaosResults?: Map<string, ChaosRound>) => ({
  info: { name: `${gw.name} (Tarn API Gateway)`, description: `Generated from Tarn API Gateway ${gw.apiId}.`, schema: POSTMAN_SCHEMA },
  variable: collectionVariables(gw),
  item: collectionItems(gw, chaosResults),
});

export const buildPostmanEnvironment = (gw: GatewaySummary) => ({
  name: `${gw.name} (Tarn Local)`,
  values: collectionVariables(gw).map((v) => ({ key: v.key, value: v.value, enabled: true, type: v.type ?? "text" })),
  _postman_variable_scope: "environment",
  _postman_exported_at: new Date().toISOString(),
  _postman_exported_using: "Tarn dashboard",
});

export const buildCombinedCollection = (gateways: GatewaySummary[]) => ({
  info: {
    name: "Tarn — All API Gateways",
    description: `Combined collection for all ${gateways.length} API Gateway(s). Generated by Tarn dashboard.`,
    schema: POSTMAN_SCHEMA,
  },
  item: gateways.map((gw) => {
    const invokeBase = normalizeInvokeUrl(gw.invokeUrl);
    return {
      name: gw.name,
      description: `${gw.name} — ${gw.protocolType} (${gw.version})\n${invokeBase}`,
      item: buildGatewayItems(gw, invokeBase, true),
    };
  }),
});

export function downloadJSON(filename: string, payload: unknown) {
  const href = URL.createObjectURL(new Blob([JSON.stringify(payload, null, 2)], { type: "application/json" }));
  const link = Object.assign(document.createElement("a"), { href, download: filename });
  document.body.appendChild(link);
  link.click();
  link.remove();
  URL.revokeObjectURL(href);
}
