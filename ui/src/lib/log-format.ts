import { H as JSON_H, highlightJSON, renderTokensWithHighlight, type SyntaxToken } from "#lib/json-format";

export interface ParsedSpringBootLog { pid: string; thread: string; logger: string; message: string }
export interface FormattedLog { message: string; extras: string; service?: string; traceId?: string; status?: number; durationMs?: number }

export function parseSpringBootLog(raw: string): ParsedSpringBootLog | null {
  const m = raw.match(/^\w+\s+(\d+)\s+---\s+\[([^\]]+)\]\s+([\w.$]+)\s*:\s([\s\S]+)$/);
  return m ? { pid: m[1], thread: m[2].trim(), logger: m[3], message: m[4] } : null;
}

const REQUEST_LINE = /^([A-Z]+ \S+) (\d{3})(?: (\d+(?:\.\d+)?) ?ms)?$/;
const DATADOG_OMIT = new Set([
  "dd", "dd.trace_id", "dd.span_id", "ddsource", "ddtags", "service", "hostname",
  "host", "env", "version", "level", "status", "timestamp", "message",
]);
const datadogCache = new Map<string, FormattedLog | null>();
const structuredCache = new Map<string, FormattedLog | null>();

function cached<T>(map: Map<string, T>, key: string, compute: () => T): T {
  const hit = map.get(key);
  if (hit !== undefined) return hit;
  const val = compute();
  if (map.size >= 2000) map.clear();
  map.set(key, val);
  return val;
}

function parseJSONObject(raw: string): Record<string, unknown> | null {
  if (!raw.trimStart().startsWith("{")) return null;
  try {
    const doc = JSON.parse(raw);
    return doc && typeof doc === "object" && !Array.isArray(doc) ? (doc as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

function splitPythonJSONLog(raw: string): { prefix: string; payload: string } | null {
  const m = raw.match(/^((?:DEBUG|INFO|WARNING|WARN|ERROR|CRITICAL|NOTSET)\s+[\w.-]+:)\s+(\{[\s\S]*\})\s*$/);
  return m ? { prefix: m[1], payload: m[2] } : null;
}

export function formatLogMessage(raw: string): FormattedLog | null {
  const content = splitPythonJSONLog(raw)?.payload ?? raw;
  return formatDatadogLog(content) ?? cached(structuredCache, raw, () => {
    const doc = parseJSONObject(content);
    if (!doc) return null;
    const fields = Object.entries(doc);
    const headline = ["message", "msg", "event"]
      .map((k) => fields.find(([name, v]) => name === k && typeof v === "string" && v.trim()))
      .find((f): f is [string, string] => f !== undefined && typeof f[1] === "string");
    if (!headline) return null;
    const extras = fields.filter(([k]) => k !== headline[0]);
    const ordered = [...extras.filter(([k]) => k !== "run_id"), ...extras.filter(([k]) => k === "run_id")];
    return {
      message: headline[1],
      extras: ordered.map(([k, v]) => `${k}=${typeof v === "string" && !/\s/.test(v) ? v : JSON.stringify(v)}`).join(" "),
    };
  });
}

export function formatDatadogLog(raw: string): FormattedLog | null {
  return cached(datadogCache, raw, () => {
    const record = parseJSONObject(raw);
    if (!record) return null;
    const isDatadog = (typeof record.dd === "object" && record.dd !== null) || "ddsource" in record || "ddtags" in record || "dd.trace_id" in record;
    if (!isDatadog || typeof record.message !== "string") return null;
    const extras: string[] = [];
    for (const [k, v] of Object.entries(record)) {
      if (DATADOG_OMIT.has(k) || v === null || v === "" || (typeof v === "object" && !Object.keys(v).length)) continue;
      const text = typeof v === "string" ? v : JSON.stringify(v);
      extras.push(`${k}=${typeof v === "string" && /\s/.test(text) ? JSON.stringify(text) : text}`);
    }
    const result: FormattedLog = { message: record.message, extras: extras.join(" ") };
    const dd = record.dd as Record<string, unknown> | undefined;
    const service = typeof dd?.service === "string" ? dd.service : record.service;
    if (typeof service === "string" && service) result.service = service;
    const traceId = dd?.trace_id ?? record["dd.trace_id"];
    if ((typeof traceId === "string" || typeof traceId === "number") && String(traceId)) result.traceId = String(traceId);
    const req = REQUEST_LINE.exec(record.message);
    if (req) {
      result.message = req[1];
      result.status = Number(req[2]);
      if (req[3] !== undefined) result.durationMs = Number(req[3]);
    } else {
      const code = Number((record.http as Record<string, unknown> | undefined)?.status_code);
      if (Number.isInteger(code) && code >= 100 && code < 600) result.status = code;
    }
    return result;
  });
}

export function shortTraceId(id: string): string {
  const low = /^[0-9a-f]{32}$/i.test(id) ? BigInt(`0x${id.slice(16)}`) : /^\d{1,20}$/.test(id) ? BigInt(id) & 0xffff_ffff_ffff_ffffn : 0n;
  return low === 0n ? "" : low.toString(16).padStart(16, "0").slice(-8);
}

export const hasJavaToString = (str: string) => /[A-Z][a-zA-Z0-9]*\([a-z]/.test(str);
export const looksLikeJSON = (str: string) => {
  const t = str.trim();
  return t.startsWith("{") || t.startsWith("[") || t.startsWith("\\{") || t.startsWith('\\"');
};
export const isComplexMessage = (msg: string) =>
  msg.length > 300 || hasJavaToString(msg) || looksLikeJSON(msg) || splitPythonJSONLog(msg) !== null;

export function formatJavaToString(str: string): string {
  let indent = 0;
  let out = "";
  for (let i = 0; i < str.length; i++) {
    const ch = str[i];
    const next = str[i + 1] ?? "";
    if ((ch === "(" && next === ")") || (ch === "{" && next === "}")) { out += ch + next; i++; }
    else if (ch === "(" || ch === "{") out += `${ch}\n${"  ".repeat(++indent)}`;
    else if (ch === ")" || ch === "}") out += `\n${"  ".repeat((indent = Math.max(0, indent - 1)))}${ch}`;
    else if (ch === "," && next === " ") { out += `,\n${"  ".repeat(indent)}`; i++; }
    else out += ch === "=" ? ": " : ch;
  }
  return out.trim();
}

export function deepUnescapeJSON(val: unknown): unknown {
  if (typeof val === "string") {
    const t = val.trim();
    if (t.startsWith("{") || t.startsWith("[")) {
      try { return deepUnescapeJSON(JSON.parse(t)); } catch {}
    }
    const embedded = t.match(/^([\s\S]+?)\s+(\{[\s\S]*\}|\[[\s\S]*\])$/);
    if (embedded) {
      try { return { text: embedded[1], payload: deepUnescapeJSON(JSON.parse(embedded[2])) }; } catch { return val; }
    }
    return val;
  }
  if (Array.isArray(val)) return val.map(deepUnescapeJSON);
  if (val && typeof val === "object") {
    return Object.fromEntries(Object.entries(val).map(([k, v]) => [k, deepUnescapeJSON(v)]));
  }
  return val;
}

function tryParsePrettyJSON(raw: string): string | null {
  for (const candidate of raw.includes('\\"') ? [raw, raw.replace(/\\"/g, '"')] : [raw]) {
    try { return JSON.stringify(deepUnescapeJSON(JSON.parse(candidate)), null, 2); } catch {}
  }
  return null;
}

export function computeFormattedMessage(content: string): string | null {
  const py = splitPythonJSONLog(content);
  if (py) {
    try { return `${py.prefix}\n${JSON.stringify(deepUnescapeJSON(JSON.parse(py.payload)), null, 2)}`; } catch { return null; }
  }
  const invoke = content.match(/^Invoke Error[ \t]+([\s\S]+)$/);
  if (invoke) {
    try {
      const parsed = JSON.parse(invoke[1]);
      if (parsed && typeof parsed === "object") return `Invoke Error\n${JSON.stringify(deepUnescapeJSON(parsed), null, 2)}`;
    } catch {}
  }
  return tryParsePrettyJSON(content) ?? (hasJavaToString(content) ? formatJavaToString(content) : null);
}

export function tryFormatInlineJSON(msg: string): { isJSON: boolean; formatted: string } {
  const t = msg.trim();
  if (t.startsWith("{") || t.startsWith("[") || t.includes('\\"')) {
    const formatted = tryParsePrettyJSON(t);
    if (formatted !== null) return { isJSON: true, formatted };
  }
  return { isJSON: false, formatted: msg };
}

const H = { ...JSON_H, cls: "color:var(--lh-cls)", str: "color:var(--lh-str)" };

function tokenizeJtsValue(rawVal: string, tokens: SyntaxToken[]) {
  const hasComma = rawVal.endsWith(",");
  const v = hasComma ? rawVal.slice(0, -1) : rawVal;
  const cm = v.match(/^([A-Z][a-zA-Z0-9$_]*)([({].*)$/);
  if (v === "null") tokens.push({ text: v, style: H.null_ });
  else if (v === "true" || v === "false") tokens.push({ text: v, style: H.bool });
  else if (/^-?\d+(\.\d+)?([Ee][+-]?\d+)?[fFdDlL]?$/.test(v)) tokens.push({ text: v, style: H.num });
  else if (cm) tokens.push({ text: cm[1], style: H.cls }, { text: cm[2], style: H.punct });
  else tokens.push({ text: v, style: v === "{" || v === "[" ? H.punct : H.str });
  if (hasComma) tokens.push({ text: ",", style: H.punct });
}

function tokenizeJavaToStringLine(line: string): SyntaxToken[] {
  const [, indent = "", content = ""] = line.match(/^(\s*)([\s\S]*)$/) ?? [];
  const tokens: SyntaxToken[] = indent ? [{ text: indent }] : [];
  if (!content) return tokens;
  if (/^[)\]}]+,?$/.test(content) || content === "{" || content === "[") return [...tokens, { text: content, style: H.punct }];
  const kv = content.match(/^([a-z_$][a-zA-Z0-9_$]*)(: )([\s\S]*)$/);
  if (kv) {
    tokens.push({ text: kv[1], style: H.key }, { text: kv[2], style: H.punct });
    tokenizeJtsValue(kv[3], tokens);
    return tokens;
  }
  const cls = content.match(/^([A-Z][a-zA-Z0-9$_]*)([({,]?.*)$/);
  if (cls) {
    tokens.push({ text: cls[1], style: H.cls });
    if (cls[2]) tokens.push({ text: cls[2], style: H.punct });
    return tokens;
  }
  return [...tokens, { text: content }];
}

export const highlightJavaToString = (text: string, searchPattern?: string) =>
  text.split("\n").map((line) => renderTokensWithHighlight(tokenizeJavaToStringLine(line), searchPattern)).join("\n");

export const highlightFormatted = (text: string, searchPattern?: string) =>
  looksLikeJSON(text) || text.startsWith("Invoke Error\n") || splitPythonJSONLog(text) !== null
    ? highlightJSON(text, searchPattern)
    : highlightJavaToString(text, searchPattern);
