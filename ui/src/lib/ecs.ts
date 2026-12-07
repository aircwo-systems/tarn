import type { Tone } from "#lib/components/rack/rc-tone-pill.svelte";
import type {
  ECSClusterSummary,
  ECSEnvEntry,
  ECSOverview,
  ECSServiceSummary,
  ECSTaskDefinitionSummary,
  ECSTaskSummary,
} from "#lib/types";

export type EcsSelection =
  | { kind: "cluster"; resource: ECSClusterSummary }
  | { kind: "service"; resource: ECSServiceSummary }
  | { kind: "task"; resource: ECSTaskSummary };

export function ecsKey(kind: EcsSelection["kind"], arn: string): string {
  return `${kind}:${arn}`;
}

export function tail(value?: string): string {
  const trimmed = value?.trim();
  if (!trimmed) return "--";
  return trimmed.split("/").pop() || trimmed;
}

export function clusterLabel(c: ECSClusterSummary): string {
  return c.name?.trim() || tail(c.arn);
}

export function serviceLabel(s: ECSServiceSummary): string {
  return s.name?.trim() || tail(s.arn);
}

export function taskLabel(t: ECSTaskSummary): string {
  return tail(t.arn).slice(0, 12);
}

export function statusTone(status?: string): Tone {
  const s = status?.trim().toUpperCase() ?? "";
  if (["ACTIVE", "RUNNING", "SUCCEEDED"].includes(s)) return "green";
  if (["PROVISIONING", "PENDING", "ACTIVATING", "DEACTIVATING", "STOPPING", "DEPROVISIONING", "DRAINING"].includes(s)) {
    return "amber";
  }
  if (["STOPPED", "FAILED", "ERROR"].includes(s)) return "red";
  return "neutral";
}

export function findTaskDefinition(ecs: ECSOverview | undefined, arn?: string): ECSTaskDefinitionSummary | null {
  if (!arn) return null;
  return ecs?.taskDefinitions?.find((d) => d.arn === arn || d.taskDefinitionArn === arn) ?? null;
}

export function taskDefinitionLabel(ecs: ECSOverview | undefined, arn?: string): string {
  const def = findTaskDefinition(ecs, arn);
  return def ? `${def.family}:${def.revision}` : tail(arn);
}

/** Task definition family, from the summary or parsed out of the ARN tail ("family:rev"). */
export function taskFamily(ecs: ECSOverview | undefined, arn?: string): string | null {
  const def = findTaskDefinition(ecs, arn);
  if (def?.family) return def.family;
  const t = tail(arn);
  return t === "--" ? null : t.split(":")[0];
}

// Matches the backend default (resolveLogGroup in internal/ecs/runner.go); a custom
// awslogs-group on the container definition isn't in the overview payload.
export function logGroupFor(ecs: ECSOverview | undefined, taskDefinitionArn?: string): string | null {
  const family = taskFamily(ecs, taskDefinitionArn);
  return family ? `/ecs/${family}` : null;
}

export function tasksForService(tasks: ECSTaskSummary[], service: ECSServiceSummary): ECSTaskSummary[] {
  return tasks.filter((t) => t.clusterArn === service.clusterArn && t.group === `service:${service.name}`);
}

export function isServiceTask(task: ECSTaskSummary): boolean {
  return task.group?.startsWith("service:") ?? false;
}

export function isActiveTask(task: ECSTaskSummary): boolean {
  return task.lastStatus?.trim().toUpperCase() !== "STOPPED";
}

export function countRunningECSTasks(ecs: ECSOverview | undefined): number {
  return ecs?.tasks?.filter((task) => task.lastStatus?.trim().toUpperCase() === "RUNNING").length ?? 0;
}

/**
 * The implicit "default" cluster always exists (the backend creates it on
 * ListClusters, as AWS does), so it's only worth counting once something
 * lives in it.
 */
export function isEmptyDefaultCluster(ecs: ECSOverview, cluster: ECSClusterSummary): boolean {
  if (clusterLabel(cluster) !== "default") return false;
  if ((cluster.activeServices ?? 0) > 0 || (cluster.runningTasks ?? 0) > 0 || (cluster.pendingTasks ?? 0) > 0) {
    return false;
  }
  const hasService = (ecs.services ?? []).some((s) => s.clusterArn === cluster.arn);
  const hasTask = (ecs.tasks ?? []).some((t) => t.clusterArn === cluster.arn && isActiveTask(t));
  return !hasService && !hasTask;
}

export function countECSResources(ecs: ECSOverview | null | undefined): number {
  if (!ecs) return 0;
  return (
    (ecs.clusters ?? []).filter((c) => !isEmptyDefaultCluster(ecs, c)).length +
    (ecs.services?.length ?? 0) +
    (ecs.tasks ?? []).filter(isActiveTask).length
  );
}

/** Secret name to open in the Secrets section, or null when the reference isn't a Secrets Manager secret that exists. */
export function secretLinkName(entry: Pick<ECSEnvEntry, "secretName">): string | null {
  return entry.secretName?.trim() || null;
}

/** Short label for a secret reference: the secret's name (or the raw reference) plus its JSON key. */
export function secretRefLabel(entry: Pick<ECSEnvEntry, "secretName" | "secretId" | "jsonKey" | "valueFrom">): string {
  const id = (entry.secretId || entry.valueFrom || "").trim();
  const fallback = id.includes(":secret:") ? id.split(":secret:").pop() : id.startsWith("arn:") ? tail(id) : id;
  const name = entry.secretName?.trim() || fallback || "--";
  return entry.jsonKey ? `${name} · ${entry.jsonKey}` : name;
}

export interface EnvCounts {
  effective: number;
  secrets: number;
  overrides: number;
  unresolved: number;
}

export function envCounts(entries: ECSEnvEntry[]): EnvCounts {
  const out: EnvCounts = { effective: 0, secrets: 0, overrides: 0, unresolved: 0 };
  for (const e of entries) {
    if (!e.shadowedBy) out.effective++;
    if (e.source === "secret") {
      out.secrets++;
      if (e.resolved === false) out.unresolved++;
    }
    if (e.source === "override") out.overrides++;
  }
  return out;
}

/** Case-insensitive match on variable name, plain value, or secret reference. */
export function filterEnvEntries(entries: ECSEnvEntry[], query: string): ECSEnvEntry[] {
  const q = query.trim().toLowerCase();
  if (!q) return entries;
  return entries.filter((e) =>
    [e.name, e.value, e.valueFrom, e.jsonKey].some((field) => field?.toLowerCase().includes(q)),
  );
}

/** Variables in Node's dotenv format. Hidden secrets appear as reference comments. */
export function envToDotenv(entries: ECSEnvEntry[], revealed?: ReadonlyMap<string, string>): string {
  return entries
    .filter((e) => !e.shadowedBy)
    .map((e) => {
      const value = e.source === "secret" ? revealed?.get(e.name) : e.value ?? "";
      if (value === undefined) {
        return `# ${e.name} ← secret ${e.valueFrom ?? ""}`.replace(/[\r\n]+/g, " ");
      }
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(e.name)) {
        throw new Error(`The variable name ${JSON.stringify(e.name)} is invalid in a Node .env file.`);
      }
      if (!/[\r\0]/.test(value)) {
        if (value.trim() === value && !/^['"`]/.test(value) && !/[#\n]/.test(value)) {
          return `${e.name}=${value}`;
        }
        // Node expands literal backslash-n inside double quotes.
        const quote = ['"', "'", "`"].find((q) => !value.includes(q) && (q !== '"' || !value.includes("\\n")));
        if (quote) return `${e.name}=${quote}${value}${quote}`;
      }
      throw new Error(`${e.name} cannot be represented exactly in a Node .env file. Copy its value from the row.`);
    })
    .join("\n");
}
