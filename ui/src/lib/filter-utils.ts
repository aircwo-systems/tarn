export type DirectPrototypeFilter = {
  kind: "gateway" | "eventbridge" | "topic" | "queue" | "dynamodb" | "function" | "secret" | "kmskey" | "userpool" | "bucket" | "extension" | "infra";
  infraKind?: string;
} | null;

export type ResourceFilterKind = NonNullable<DirectPrototypeFilter>["kind"] | "ecs" | "trigger" | "stepfunctions";

const DIRECT_ALIASES: [string[], NonNullable<DirectPrototypeFilter>][] = [
  [["gateway", "gateways", "api", "apigateway", "api-gateway"], { kind: "gateway" }],
  [["eventbridge", "event-bridge", "schedule", "schedules", "rule", "rules"], { kind: "eventbridge" }],
  [["topic", "topics", "sns"], { kind: "topic" }],
  [["queue", "queues", "sqs"], { kind: "queue" }],
  [["dynamodb", "dynamo", "ddb", "table", "tables", "stream", "streams"], { kind: "dynamodb" }],
  [["lambda", "lambdas", "function", "functions"], { kind: "function" }],
  [["secret", "secrets"], { kind: "secret" }],
  [["kms", "kmskey", "kmskeys"], { kind: "kmskey" }],
  [["cognito", "userpool", "userpools", "user-pool"], { kind: "userpool" }],
  [["bucket", "buckets", "s3", "storage"], { kind: "bucket" }],
  [["extension", "extensions", "cache"], { kind: "extension" }],
  [["external", "externals", "infra", "infrastructure"], { kind: "infra" }],
  [["postgres", "postgresql"], { kind: "infra", infraKind: "postgresql" }],
  [["mysql"], { kind: "infra", infraKind: "mysql" }],
  [["redis"], { kind: "infra", infraKind: "redis" }],
  [["mongo", "mongodb"], { kind: "infra", infraKind: "mongodb" }],
  [["docker"], { kind: "infra", infraKind: "docker" }],
  [["http", "https"], { kind: "infra", infraKind: "http" }],
];

const DIRECT_MAP = new Map<string, NonNullable<DirectPrototypeFilter>>(
  DIRECT_ALIASES.flatMap(([aliases, target]) => aliases.map((a) => [a, target] as const)),
);

export const parseFilterTokens = (value: string) => value.trim().split(/\s+/).filter(Boolean);
export const mergeFilterTokens = (current: string[], draft: string) => [...new Set([...current, ...parseFilterTokens(draft)])];

export function resolveDirectPrototypeFilter(query: string): DirectPrototypeFilter {
  for (const token of parseFilterTokens(query)) {
    const hit = DIRECT_MAP.get(token.toLowerCase());
    if (hit) return { ...hit };
  }
  return null;
}

export const extractTagOnlyFilterQuery = (query: string) =>
  parseFilterTokens(query).filter((t) => !resolveDirectPrototypeFilter(t)).join(" ");

export const matchesResourceType = (kind: ResourceFilterKind, query: string) => {
  const direct = resolveDirectPrototypeFilter(query);
  return !direct || direct.kind === kind;
};

export const matchesResourceFilter = (kind: ResourceFilterKind, query: string, tags?: Record<string, string>) =>
  matchesResourceType(kind, query) && matchesTagFilter(tags, extractTagOnlyFilterQuery(query));

export const matchesInfrastructureFilter = (normalizedKind: string, query: string) => {
  const direct = resolveDirectPrototypeFilter(query);
  return !direct || (direct.kind === "infra" && (!direct.infraKind || normalizedKind === direct.infraKind));
};

export function matchesTagFilter(tags: Record<string, string> | undefined, query: string): boolean {
  const tokens = parseFilterTokens(query.toLowerCase());
  if (!tokens.length) return true;
  if (!tags || !Object.keys(tags).length) return false;
  const entries = Object.entries(tags).map(([k, v]) => [k.toLowerCase(), v.toLowerCase()] as const);
  return tokens.every((tok) => {
    const sep = tok.includes(":") ? ":" : tok.includes("=") ? "=" : "";
    if (sep) {
      const [rawKey, ...rest] = tok.split(sep);
      const kq = rawKey.trim(), vq = rest.join(sep).trim();
      return entries.some(([k, v]) => (!kq || k.includes(kq)) && (!vq || v.includes(vq)));
    }
    return entries.some(([k, v]) => k.includes(tok) || v.includes(tok) || `${k}:${v}`.includes(tok));
  });
}
