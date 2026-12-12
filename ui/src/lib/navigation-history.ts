export const DASHBOARD_TABS = [
  "home", "gateways", "chaos", "functions", "ecs", "queues", "dynamodb", "redis", "sns",
  "secrets", "kms", "cognito", "triggers", "eventbridge", "stepfunctions", "storage",
  "services", "logs", "xray", "stack", "settings",
] as const;

export type DashboardTab = (typeof DASHBOARD_TABS)[number];
export type LogSortOrder = "desc" | "asc";
export interface LogNavigationFilters { levels: string[]; pattern: string; stream: string; order: LogSortOrder }
export interface LogNavigationState extends LogNavigationFilters { group: string; timestamp: string }

export function tabFromHash(hash: string): DashboardTab | null {
  const tab = hash.replace(/^#/, "").split("?", 1)[0];
  return tab === "overview" ? "home" : (DASHBOARD_TABS.find((c) => c === tab) ?? null);
}

export function logStateFromLocation(hash: string): LogNavigationState {
  if (tabFromHash(hash) !== "logs") return { group: "", timestamp: "", levels: [], pattern: "", stream: "", order: "desc" };
  const p = new URLSearchParams(hash.split("?").slice(1).join("?"));
  return {
    group: p.get("groups") ?? p.get("group") ?? "",
    timestamp: p.get("ts") ?? "",
    levels: (p.get("level") ?? "").split(",").filter(Boolean),
    pattern: p.get("pattern") ?? "",
    stream: p.get("stream") ?? "",
    order: p.get("order") === "asc" ? "asc" : "desc",
  };
}

export function logLocationWithFilters(hash: string, f: LogNavigationFilters): string {
  const p = new URLSearchParams(hash.split("?").slice(1).join("?"));
  const set = (k: string, v: string) => (v ? p.set(k, v) : p.delete(k));
  set("level", f.levels.join(","));
  set("pattern", f.pattern);
  set("stream", f.stream);
  set("order", f.order === "asc" ? "asc" : "");
  const q = p.toString();
  return q ? `#logs?${q}` : "#logs";
}

export class TabNavigationHistory {
  private readonly locations = new Map<DashboardTab, string>();
  remember(hash: string): void {
    const tab = tabFromHash(hash);
    if (!tab) return;
    const norm = hash.startsWith("#") ? hash : `#${hash}`;
    this.locations.set(tab, norm.split("?", 1)[0] === "#overview" ? "#home?section=topology" : norm);
  }
  destination = (tab: DashboardTab) => this.locations.get(tab) ?? `#${tab}`;
}
