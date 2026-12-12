import type { DynamoAttributeValue, DynamoItem, DynamoKeySchemaItem } from "#lib/types";

export const DYNAMO_VIEWER_CHANNEL = "tarn-dynamodb-viewer";

export function notifyDynamoMutation(tableName: string) {
  try {
    const ch = new BroadcastChannel(DYNAMO_VIEWER_CHANNEL);
    ch.postMessage({ type: "items-mutated", tableName, at: Date.now() });
    ch.close();
  } catch {}
}

function unmarshalAttr(av: DynamoAttributeValue | undefined): unknown {
  if (!av || typeof av !== "object") return undefined;
  if (av.S !== undefined) return av.S;
  if (av.N !== undefined) {
    const num = Number(av.N);
    return Number.isSafeInteger(num) || (!Number.isNaN(num) && String(num) === av.N) ? num : av.N;
  }
  if (av.BOOL !== undefined) return av.BOOL;
  if (av.NULL) return null;
  if (av.B !== undefined) return av.B;
  if (Array.isArray(av.SS)) return av.SS;
  if (Array.isArray(av.NS)) return av.NS.map(Number);
  if (Array.isArray(av.BS)) return av.BS;
  if (Array.isArray(av.L)) return av.L.map(unmarshalAttr);
  if (av.M && typeof av.M === "object") return Object.fromEntries(Object.entries(av.M).map(([k, v]) => [k, unmarshalAttr(v)]));
  return av;
}

export const unmarshalItem = (item: DynamoItem | null | undefined): Record<string, unknown> =>
  item && typeof item === "object" ? Object.fromEntries(Object.entries(item).map(([k, v]) => [k, unmarshalAttr(v)])) : {};

function marshalAttr(val: unknown): DynamoAttributeValue {
  if (val == null) return { NULL: true };
  if (typeof val === "string") return { S: val };
  if (typeof val === "number") return { N: Number.isFinite(val) ? String(val) : "0" };
  if (typeof val === "boolean") return { BOOL: val };
  if (Array.isArray(val)) return { L: val.map(marshalAttr) };
  if (typeof val === "object") {
    return { M: Object.fromEntries(Object.entries(val as Record<string, unknown>).filter(([, v]) => v !== undefined).map(([k, v]) => [k, marshalAttr(v)])) };
  }
  return { S: String(val) };
}

export const marshalItem = (obj: Record<string, unknown>): DynamoItem =>
  Object.fromEntries(Object.entries(obj).filter(([, v]) => v !== undefined).map(([k, v]) => [k, marshalAttr(v)]));

export function marshalScalar(raw: string, attrType: string): DynamoAttributeValue {
  const t = attrType.toUpperCase();
  return t === "N" ? { N: raw.trim() } : t === "B" ? { B: raw.trim() } : { S: raw };
}

const ATTR_TAGS = ["S", "N", "BOOL", "NULL", "B", "M", "L", "SS", "NS", "BS"] as const;
export function attrTypeTag(av: DynamoAttributeValue | undefined): string {
  if (!av || typeof av !== "object") return "?";
  for (const tag of ATTR_TAGS) if (tag === "NULL" ? av.NULL : av[tag] !== undefined) return tag;
  return "?";
}

export function formatAttrPreview(av: DynamoAttributeValue | undefined): string {
  if (!av || typeof av !== "object") return "";
  if (av.S !== undefined) return av.S;
  if (av.N !== undefined) return av.N;
  if (av.BOOL !== undefined) return av.BOOL ? "true" : "false";
  if (av.NULL) return "null";
  if (av.B !== undefined) return `<binary ${av.B.length}b>`;
  if (Array.isArray(av.SS)) return `[${av.SS.join(", ")}]`;
  if (Array.isArray(av.NS)) return `[${av.NS.join(", ")}]`;
  if (Array.isArray(av.BS)) return `<${av.BS.length} binary>`;
  if (Array.isArray(av.L)) return `[${av.L.length} items]`;
  if (av.M) {
    const keys = Object.keys(av.M);
    return keys.length ? `{${keys.slice(0, 3).join(", ")}${keys.length > 3 ? ", ..." : ""}}` : "{}";
  }
  return JSON.stringify(av);
}

export const extractItemKey = (item: DynamoItem, keySchema: DynamoKeySchemaItem[]): DynamoItem =>
  Object.fromEntries(keySchema.filter((ks) => item[ks.attributeName] !== undefined).map((ks) => [ks.attributeName, item[ks.attributeName]]));

export function itemKeySignature(item: DynamoItem, keySchema: DynamoKeySchemaItem[], fallbackIndex = 0): string {
  const complete = keySchema.length > 0 && keySchema.every((ks) => item[ks.attributeName] !== undefined);
  const sig = keySchema.map((ks) => `${ks.attributeName}=${item[ks.attributeName] ? JSON.stringify(item[ks.attributeName]) : "?"}`).join("|");
  return complete ? sig : `${sig}#${fallbackIndex}`;
}

export function collectColumnNames(items: DynamoItem[], keySchema: DynamoKeySchemaItem[]): string[] {
  const cols = [...new Set(keySchema.map((ks) => ks.attributeName))];
  const seen = new Set(cols);
  const extra = [...new Set(items.flatMap((it) => Object.keys(it)).filter((k) => !seen.has(k)))].sort();
  return [...cols, ...extra];
}

export function dynamoStateTone(value?: string): "green" | "amber" | "red" | "neutral" {
  const u = (value ?? "").toUpperCase();
  if (u === "ACTIVE" || u === "ENABLED" || u === "AVAILABLE") return "green";
  if (/CREATING|UPDATING|ENABLING|ARCHIVING/.test(u)) return "amber";
  if (/DELET|FAIL|DISABLED|ERROR/.test(u) || u === "INACTIVE") return "red";
  return "neutral";
}
