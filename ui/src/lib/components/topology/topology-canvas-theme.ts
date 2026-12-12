export interface TopologyCanvasPalette {
  isDark: boolean;
  background: string; foreground: string; mutedForeground: string;
  border: string; popover: string; muted: string;
  primary: string; destructive: string; warning: string;
  chart1: string; chart2: string; chart4: string; chart5: string; blue: string;
  gateway: string; dynamodb: string;
  externalPostgresql: string; externalMysql: string; externalRedis: string;
  externalHttp: string; externalMongodb: string; externalDocker: string; externalDefault: string;
}

type ColorKey = Exclude<keyof TopologyCanvasPalette, "isDark">;

const FALLBACK: TopologyCanvasPalette = {
  isDark: true,
  background: "#0a0f14", foreground: "#edf3f8", mutedForeground: "#8a9bb0",
  border: "rgba(186, 210, 230, 0.2)", popover: "#111820", muted: "#161d26",
  primary: "#00e5a0", destructive: "#fb7185", warning: "#f59e0b",
  chart1: "#4ade80", chart2: "#22d3ee", chart4: "#f59e0b", chart5: "#60a5fa", blue: "#60a5fa",
  gateway: "#facc15", dynamodb: "#ec4899",
  externalPostgresql: "#38bdf8", externalMysql: "#2dd4bf", externalRedis: "#f97316",
  externalHttp: "#a78bfa", externalMongodb: "#34d399", externalDocker: "#60a5fa", externalDefault: "#94a3b8",
};

const CSS_VARS: Record<ColorKey, string> = {
  background: "--color-background", foreground: "--color-foreground", mutedForeground: "--color-muted-foreground",
  border: "--color-border", popover: "--color-popover", muted: "--color-muted",
  primary: "--color-primary", destructive: "--color-destructive", warning: "--color-amber",
  chart1: "--color-chart-1", chart2: "--color-chart-2", chart4: "--color-chart-4", chart5: "--color-chart-5", blue: "--color-blue",
  gateway: "--topology-gateway", dynamodb: "--topology-dynamodb",
  externalPostgresql: "--topology-external-postgresql", externalMysql: "--topology-external-mysql", externalRedis: "--topology-external-redis",
  externalHttp: "--topology-external-http", externalMongodb: "--topology-external-mongodb", externalDocker: "--topology-external-docker", externalDefault: "--topology-external-default",
};

export function readTopologyCanvasPalette(): TopologyCanvasPalette {
  if (typeof window === "undefined") return FALLBACK;
  const styles = getComputedStyle(document.documentElement);
  const out: TopologyCanvasPalette = { ...FALLBACK, isDark: document.documentElement.classList.contains("dark") };
  for (const [key, cssVar] of Object.entries(CSS_VARS) as Array<[ColorKey, string]>) {
    const value = styles.getPropertyValue(cssVar).trim();
    if (value) out[key] = value;
  }
  return out;
}

export function kindColor(kind: string, p: TopologyCanvasPalette): string {
  switch (kind) {
    case "gateway": return p.gateway;
    case "dynamodb": return p.dynamodb;
    case "eventbridge": return p.blue;
    case "topic": return "#a855f7";
    case "queue": return p.warning;
    case "function": return p.chart1;
    case "secret": case "extension": return p.chart2;
    case "bucket": return "#94a3b8";
    default: return p.primary;
  }
}

const EXTERNAL_ALIASES: Record<string, string> = {
  postgres: "postgresql", postgresql: "postgresql",
  mysql: "mysql", redis: "redis",
  http: "http", https: "http",
  mongo: "mongodb", mongodb: "mongodb", docker: "docker",
};

const EXTERNAL_KEY: Record<string, ColorKey> = {
  postgresql: "externalPostgresql", mysql: "externalMysql", redis: "externalRedis",
  http: "externalHttp", mongodb: "externalMongodb", docker: "externalDocker", default: "externalDefault",
};

export const normalizeTopologyExternalKind = (kind: string): string =>
  EXTERNAL_ALIASES[kind?.toLowerCase()] ?? "default";

export const externalKindColor = (kind: string, palette: TopologyCanvasPalette): string =>
  palette[EXTERNAL_KEY[normalizeTopologyExternalKind(kind)] ?? "externalDefault"];

export const externalKindCssVar = (kind: string): string =>
  `var(--topology-external-${normalizeTopologyExternalKind(kind)})`;

export const normalizeTopologyInfraKind = normalizeTopologyExternalKind;
export const infraKindColor = externalKindColor;
export const infraKindCssVar = externalKindCssVar;
