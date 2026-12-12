import type { Tone } from "#lib/components/rack/rc-tone-pill.svelte";
import type { ECSClusterSummary, ECSEnvEntry, ECSOverview, ECSServiceSummary, ECSTaskDefinitionSummary, ECSTaskSummary } from "#lib/types";

export type EcsSelection =
  | { kind: "cluster"; resource: ECSClusterSummary }
  | { kind: "service"; resource: ECSServiceSummary }
  | { kind: "task"; resource: ECSTaskSummary };

export interface EnvCounts { effective: number; secrets: number; overrides: number; unresolved: number }

export const ecsKey = (kind: EcsSelection["kind"], arn: string) => `${kind}:${arn}`;
export const tail = (v?: string) => v?.trim().split("/").pop() || v?.trim() || "--";
export const clusterLabel = (c: ECSClusterSummary) => c.name?.trim() || tail(c.arn);
export const serviceLabel = (s: ECSServiceSummary) => s.name?.trim() || tail(s.arn);
export const taskLabel = (t: ECSTaskSummary) => tail(t.arn).slice(0, 12);

const GREEN = new Set(["ACTIVE", "RUNNING", "SUCCEEDED"]);
const AMBER = new Set(["PROVISIONING", "PENDING", "ACTIVATING", "DEACTIVATING", "STOPPING", "DEPROVISIONING", "DRAINING"]);
const RED = new Set(["STOPPED", "FAILED", "ERROR"]);

export function statusTone(status?: string): Tone {
  const s = status?.trim().toUpperCase() ?? "";
  return GREEN.has(s) ? "green" : AMBER.has(s) ? "amber" : RED.has(s) ? "red" : "neutral";
}

export const findTaskDefinition = (ecs: ECSOverview | undefined, arn?: string): ECSTaskDefinitionSummary | null =>
  arn ? (ecs?.taskDefinitions?.find((d) => d.arn === arn || d.taskDefinitionArn === arn) ?? null) : null;

export function taskDefinitionLabel(ecs: ECSOverview | undefined, arn?: string): string {
  const def = findTaskDefinition(ecs, arn);
  return def ? `${def.family}:${def.revision}` : tail(arn);
}

export function taskFamily(ecs: ECSOverview | undefined, arn?: string): string | null {
  const def = findTaskDefinition(ecs, arn);
  if (def?.family) return def.family;
  const t = tail(arn);
  return t === "--" ? null : t.split(":")[0];
}

export const logGroupFor = (ecs: ECSOverview | undefined, arn?: string) => {
  const family = taskFamily(ecs, arn);
  return family ? `/ecs/${family}` : null;
};

export const tasksForService = (tasks: ECSTaskSummary[], svc: ECSServiceSummary) =>
  tasks.filter((t) => t.clusterArn === svc.clusterArn && t.group === `service:${svc.name}`);
export const isServiceTask = (task: ECSTaskSummary) => task.group?.startsWith("service:") ?? false;
export const isActiveTask = (task: ECSTaskSummary) => task.lastStatus?.trim().toUpperCase() !== "STOPPED";
export const countRunningECSTasks = (ecs: ECSOverview | undefined) =>
  ecs?.tasks?.filter((t) => t.lastStatus?.trim().toUpperCase() === "RUNNING").length ?? 0;

export function isEmptyDefaultCluster(ecs: ECSOverview, cluster: ECSClusterSummary): boolean {
  if (clusterLabel(cluster) !== "default") return false;
  if ((cluster.activeServices ?? 0) > 0 || (cluster.runningTasks ?? 0) > 0 || (cluster.pendingTasks ?? 0) > 0) return false;
  return !(ecs.services ?? []).some((s) => s.clusterArn === cluster.arn) && !(ecs.tasks ?? []).some((t) => t.clusterArn === cluster.arn && isActiveTask(t));
}

export const countECSResources = (ecs: ECSOverview | null | undefined): number =>
  ecs
    ? (ecs.clusters ?? []).filter((c) => !isEmptyDefaultCluster(ecs, c)).length + (ecs.services?.length ?? 0) + (ecs.tasks ?? []).filter(isActiveTask).length
    : 0;

export const secretLinkName = (entry: Pick<ECSEnvEntry, "secretName">) => entry.secretName?.trim() || null;

export function secretRefLabel(entry: Pick<ECSEnvEntry, "secretName" | "secretId" | "jsonKey" | "valueFrom">): string {
  const id = (entry.secretId || entry.valueFrom || "").trim();
  const fallback = id.includes(":secret:") ? id.split(":secret:").pop() : id.startsWith("arn:") ? tail(id) : id;
  const name = entry.secretName?.trim() || fallback || "--";
  return entry.jsonKey ? `${name} · ${entry.jsonKey}` : name;
}

export function envCounts(entries: ECSEnvEntry[]): EnvCounts {
  const out: EnvCounts = { effective: 0, secrets: 0, overrides: 0, unresolved: 0 };
  for (const e of entries) {
    if (!e.shadowedBy) out.effective++;
    if (e.source === "secret") { out.secrets++; if (e.resolved === false) out.unresolved++; }
    if (e.source === "override") out.overrides++;
  }
  return out;
}

export function filterEnvEntries(entries: ECSEnvEntry[], query: string): ECSEnvEntry[] {
  const q = query.trim().toLowerCase();
  return q ? entries.filter((e) => [e.name, e.value, e.valueFrom, e.jsonKey].some((f) => f?.toLowerCase().includes(q))) : entries;
}

export function envToDotenv(entries: ECSEnvEntry[], revealed?: ReadonlyMap<string, string>): string {
  return entries
    .filter((e) => !e.shadowedBy)
    .map((e) => {
      const value = e.source === "secret" ? revealed?.get(e.name) : e.value ?? "";
      if (value === undefined) return `# ${e.name} ← secret ${e.valueFrom ?? ""}`.replace(/[\r\n]+/g, " ");
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(e.name)) throw new Error(`The variable name ${JSON.stringify(e.name)} is invalid in a Node .env file.`);
      if (!/[\r\0]/.test(value)) {
        if (value.trim() === value && !/^['"`]/.test(value) && !/[#\n]/.test(value)) return `${e.name}=${value}`;
        const quote = ['"', "'", "`"].find((q) => !value.includes(q) && (q !== '"' || !value.includes("\\n")));
        if (quote) return `${e.name}=${quote}${value}${quote}`;
      }
      throw new Error(`${e.name} cannot be represented exactly in a Node .env file. Copy its value from the row.`);
    })
    .join("\n");
}
