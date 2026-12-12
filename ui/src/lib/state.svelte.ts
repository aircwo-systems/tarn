import { AccountArchivedError, fetchOverview, fetchUserServices, pruneOldLogs, saveUserServices, setApiAccount } from "#lib/api";
import { resetLogPulse } from "#lib/log-pulse.svelte";
import type { InfraProbe, OverviewResponse, UserService } from "#lib/types";

export { matchesTagFilter } from "#lib/filter-utils";

export type InfraProbeKind = "docker" | "postgresql" | "redis" | "mysql" | "mongodb" | "http";
export type ThemeMode = "system" | "light" | "dark";
export type CollapsedSidebarMode = "icons" | "hidden";
export interface KnownAccount {
  id: string;
  label: string;
}
interface LegacyFrontendTarget {
  name: string;
  host: string;
  port: number;
}

const INFRA_KINDS: InfraProbeKind[] = ["docker", "postgresql", "redis", "mysql", "mongodb", "http"];
const VALID_INFRA_KINDS = new Set<string>(INFRA_KINDS);
const DEFAULT_ACCOUNT: KnownAccount = { id: "000000000000", label: "Default" };
const SETTINGS_COOKIE = "tarn-ui-settings";
const INFRA_KEY = "tarn-infra-settings";
const PROJECT_KEY = "tarn-project-settings";
const ACCOUNTS_KEY = "tarn-accounts";

const dashboard = $state({ data: null as OverviewResponse | null, loading: true, error: "", lastRefresh: "" });
const ui = $state({
  pollingIntervalSeconds: 5,
  themeMode: "system" as ThemeMode,
  collapsedSidebarMode: "icons" as CollapsedSidebarMode,
  formatDatadogLogs: true,
  resolvedTheme: "dark" as "light" | "dark",
  persistenceEnabled: false,
  schemaSourceDir: "",
  logRetentionMinutes: 30,
});
const filters = $state({ tagFilter: "" });
const infra = $state({ enabledKinds: [...INFRA_KINDS] as InfraProbeKind[], userServices: [] as UserService[], userServicesLoaded: false });
const accounts = $state({ activeAccountId: DEFAULT_ACCOUNT.id, knownAccounts: [{ ...DEFAULT_ACCOUNT }] as KnownAccount[] });

let pollHandle: ReturnType<typeof setInterval> | null = null;
let refreshPromise: Promise<void> | null = null;
let refreshQueued = false;
let refreshController: AbortController | null = null;
let servicesLoadController: AbortController | null = null;
let accountGeneration = 0;
let settingsInitialized = false;
let lastPruneTime = 0;
let legacyFrontendTargets: LegacyFrontendTarget[] = [];
let systemThemeMQ: MediaQueryList | null = null;
let systemThemeListener: ((e: MediaQueryListEvent) => void) | null = null;

export const getDashboard = () => dashboard;
export const getUISettings = () => ui;
export const getDashboardFilters = () => filters;
export const getInfraSettings = () => infra;
export const getAccountSettings = () => accounts;

const clampInt = (v: unknown, min: number, max: number, fallback: number): number => {
  const n = typeof v === "number" ? v : Number(v);
  return Number.isFinite(n) ? Math.min(max, Math.max(min, Math.round(n))) : fallback;
};

const readStorage = <T>(key: string): T | null => {
  if (typeof localStorage === "undefined") return null;
  try {
    const raw = localStorage.getItem(key);
    return raw ? (JSON.parse(raw) as T) : null;
  } catch {
    return null;
  }
};

const writeStorage = (key: string, value: unknown) => {
  if (typeof localStorage !== "undefined") localStorage.setItem(key, JSON.stringify(value));
};

export function refresh(): Promise<void> {
  if (refreshPromise) {
    refreshQueued = true;
    return refreshPromise;
  }
  refreshController = new AbortController();
  refreshPromise = refreshDashboard(accountGeneration, refreshController.signal);
  return refreshPromise;
}

async function refreshDashboard(generation: number, signal: AbortSignal) {
  try {
    do {
      refreshQueued = false;
      if (!dashboard.loading) dashboard.error = "";
      try {
        const overview = await fetchOverview(signal);
        if (generation !== accountGeneration) return;
        dashboard.data = overview;
        dashboard.lastRefresh = new Date().toLocaleTimeString();
        dashboard.error = "";
      } catch (err) {
        if (generation !== accountGeneration) return;
        if (err instanceof AccountArchivedError && accounts.activeAccountId !== DEFAULT_ACCOUNT.id) {
          switchAccount(DEFAULT_ACCOUNT.id);
          return;
        }
        dashboard.error = err instanceof Error ? err.message : "Failed to load dashboard data";
      } finally {
        if (generation === accountGeneration) dashboard.loading = false;
      }
    } while (refreshQueued);
  } finally {
    if (generation === accountGeneration) {
      refreshPromise = null;
      refreshController = null;
    }
  }
}

export function startPolling() {
  initUISettings();
  refresh();
  void loadUserServices();
  schedulePolling();
}

export function stopPolling() {
  if (pollHandle) {
    clearInterval(pollHandle);
    pollHandle = null;
  }
}

function schedulePolling() {
  stopPolling();
  pollHandle = setInterval(() => {
    if (document.hidden) return;
    refresh();
    const now = Date.now();
    if (now - lastPruneTime >= 60_000) {
      lastPruneTime = now;
      pruneOldLogs(ui.logRetentionMinutes).catch(() => {});
    }
  }, ui.pollingIntervalSeconds * 1000);
}

export function initUISettings() {
  if (settingsInitialized) return;
  settingsInitialized = true;
  const s = readSettingsFromCookie();
  ui.pollingIntervalSeconds = clampInt(s.pollingIntervalSeconds, 1, 120, 5);
  ui.themeMode = s.themeMode === "light" || s.themeMode === "dark" || s.themeMode === "system" ? s.themeMode : "system";
  ui.collapsedSidebarMode = s.collapsedSidebarMode === "hidden" ? "hidden" : "icons";
  ui.formatDatadogLogs = s.formatDatadogLogs !== false;
  ui.persistenceEnabled = s.persistenceEnabled === true;
  ui.logRetentionMinutes = clampInt(s.logRetentionMinutes, 1, 1440, 30);
  applyTheme(ui.themeMode);

  const savedInfra = readStorage<{ enabledKinds?: unknown[]; frontendTargets?: unknown[] }>(INFRA_KEY);
  if (Array.isArray(savedInfra?.enabledKinds)) infra.enabledKinds = savedInfra.enabledKinds.filter(isValidInfraKind);
  if (Array.isArray(savedInfra?.frontendTargets)) legacyFrontendTargets = savedInfra.frontendTargets.filter(isValidFrontendTarget);

  const savedProject = readStorage<{ schemaSourceDir?: unknown }>(PROJECT_KEY);
  if (savedProject) ui.schemaSourceDir = sanitizeSchemaSourceDir(savedProject.schemaSourceDir);

  const savedAcc = readStorage<{ activeAccountId?: string; knownAccounts?: unknown[] }>(ACCOUNTS_KEY);
  if (Array.isArray(savedAcc?.knownAccounts)) {
    const valid = savedAcc.knownAccounts.filter(isValidKnownAccount);
    if (valid.length) {
      if (!valid.some((a) => a.id === DEFAULT_ACCOUNT.id)) valid.unshift({ ...DEFAULT_ACCOUNT });
      accounts.knownAccounts = valid;
    }
  }
  const urlAcc = typeof window !== "undefined" ? new URLSearchParams(window.location.search).get("account") : null;
  const candidate = urlAcc && /^\d{12}$/.test(urlAcc) ? urlAcc : savedAcc?.activeAccountId;
  if (typeof candidate === "string" && /^\d{12}$/.test(candidate)) {
    accounts.activeAccountId = candidate;
    setApiAccount(candidate);
  }
}

export function switchAccount(id: string) {
  if (id === accounts.activeAccountId) return;
  accounts.activeAccountId = id;
  setApiAccount(id);
  accountGeneration += 1;
  refreshController?.abort();
  refreshController = null;
  refreshPromise = null;
  refreshQueued = false;
  dashboard.data = null;
  dashboard.error = "";
  dashboard.lastRefresh = "";
  dashboard.loading = true;
  infra.userServices = [];
  infra.userServicesLoaded = false;
  resetLogPulse();
  void loadUserServices();
  writeStorage(ACCOUNTS_KEY, { activeAccountId: accounts.activeAccountId, knownAccounts: accounts.knownAccounts });
  refresh();
}

export function addKnownAccount(id: string, label: string): boolean {
  const trimmed = id.trim();
  if (!/^\d{12}$/.test(trimmed) || accounts.knownAccounts.some((a) => a.id === trimmed)) return false;
  accounts.knownAccounts = [...accounts.knownAccounts, { id: trimmed, label: label.trim() || trimmed }];
  writeStorage(ACCOUNTS_KEY, { activeAccountId: accounts.activeAccountId, knownAccounts: accounts.knownAccounts });
  return true;
}

export function setAccountLabel(id: string, label: string) {
  if (!accounts.knownAccounts.some((a) => a.id === id)) {
    addKnownAccount(id, label);
    return;
  }
  const normalized = label.trim() || (id === DEFAULT_ACCOUNT.id ? DEFAULT_ACCOUNT.label : id);
  accounts.knownAccounts = accounts.knownAccounts.map((a) => (a.id === id ? { ...a, label: normalized } : a));
  writeStorage(ACCOUNTS_KEY, { activeAccountId: accounts.activeAccountId, knownAccounts: accounts.knownAccounts });
}

export function removeKnownAccount(id: string) {
  if (id === DEFAULT_ACCOUNT.id) return;
  accounts.knownAccounts = accounts.knownAccounts.filter((a) => a.id !== id);
  if (accounts.activeAccountId === id) switchAccount(DEFAULT_ACCOUNT.id);
  writeStorage(ACCOUNTS_KEY, { activeAccountId: accounts.activeAccountId, knownAccounts: accounts.knownAccounts });
}

export function setInfraEnabledKinds(kinds: InfraProbeKind[]) {
  infra.enabledKinds = kinds;
  writeStorage(INFRA_KEY, { enabledKinds: infra.enabledKinds });
}

export async function setUserServices(services: UserService[]): Promise<void> {
  const accountId = accounts.activeAccountId;
  const generation = accountGeneration;
  const saved = await saveUserServices({ services, accountId });
  if (generation !== accountGeneration) return;
  infra.userServices = saved;
  await refresh();
}

export const getVisibleInfra = (backendInfra: InfraProbe[]): InfraProbe[] =>
  backendInfra.filter((p) => p.source === "user" || (infra.enabledKinds as string[]).includes(p.kind));

export function setPollingIntervalSeconds(next: number) {
  const n = clampInt(next, 1, 120, 5);
  if (n === ui.pollingIntervalSeconds) return;
  ui.pollingIntervalSeconds = n;
  persistSettingsToCookie();
  if (pollHandle) schedulePolling();
}

export function setThemeMode(next: ThemeMode) {
  const n: ThemeMode = next === "light" || next === "dark" || next === "system" ? next : "system";
  if (n === ui.themeMode) return;
  ui.themeMode = n;
  applyTheme(n);
  persistSettingsToCookie();
}

export function setCollapsedSidebarMode(next: CollapsedSidebarMode) {
  const n: CollapsedSidebarMode = next === "hidden" ? "hidden" : "icons";
  if (n === ui.collapsedSidebarMode) return;
  ui.collapsedSidebarMode = n;
  persistSettingsToCookie();
}

export function setFormatDatadogLogs(next: boolean) {
  if (next === ui.formatDatadogLogs) return;
  ui.formatDatadogLogs = next;
  persistSettingsToCookie();
}

export function setPersistenceEnabled(next: boolean) {
  const n = next === true;
  if (n === ui.persistenceEnabled) return;
  ui.persistenceEnabled = n;
  persistSettingsToCookie();
}

export function setSchemaSourceDir(next: string) {
  const n = sanitizeSchemaSourceDir(next);
  if (n === ui.schemaSourceDir) return;
  ui.schemaSourceDir = n;
  writeStorage(PROJECT_KEY, { schemaSourceDir: n });
}

export function setLogRetentionMinutes(next: number) {
  const n = clampInt(next, 1, 1440, 30);
  if (n === ui.logRetentionMinutes) return;
  ui.logRetentionMinutes = n;
  persistSettingsToCookie();
}

export const setDashboardTagFilter = (next: string) => {
  filters.tagFilter = next.trim();
};

function applyTheme(mode: ThemeMode) {
  if (typeof window === "undefined" || typeof document === "undefined") return;
  const resolved: "light" | "dark" =
    mode === "light" || mode === "dark" ? mode : window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  ui.resolvedTheme = resolved;
  document.documentElement.classList.toggle("dark", resolved === "dark");
  document.documentElement.classList.toggle("light", resolved === "light");
  if (mode === "system") {
    systemThemeMQ ??= window.matchMedia("(prefers-color-scheme: dark)");
    if (!systemThemeListener) {
      systemThemeListener = () => {
        if (ui.themeMode === "system") applyTheme("system");
      };
      systemThemeMQ.addEventListener("change", systemThemeListener);
    }
  } else if (systemThemeMQ && systemThemeListener) {
    systemThemeMQ.removeEventListener("change", systemThemeListener);
    systemThemeListener = null;
  }
}

type CookieSettings = Partial<Pick<typeof ui, "pollingIntervalSeconds" | "themeMode" | "collapsedSidebarMode" | "formatDatadogLogs" | "persistenceEnabled" | "logRetentionMinutes">>;

function persistSettingsToCookie() {
  if (typeof document === "undefined") return;
  const { pollingIntervalSeconds, themeMode, collapsedSidebarMode, formatDatadogLogs, persistenceEnabled, logRetentionMinutes } = ui;
  const payload = encodeURIComponent(JSON.stringify({ pollingIntervalSeconds, themeMode, collapsedSidebarMode, formatDatadogLogs, persistenceEnabled, logRetentionMinutes }));
  document.cookie = `${SETTINGS_COOKIE}=${payload}; Path=/; Max-Age=31536000; SameSite=Lax`;
}

function readSettingsFromCookie(): CookieSettings {
  if (typeof document === "undefined") return {};
  const raw = document.cookie.split("; ").find((e) => e.startsWith(`${SETTINGS_COOKIE}=`));
  if (!raw) return {};
  try {
    return (JSON.parse(decodeURIComponent(raw.slice(SETTINGS_COOKIE.length + 1))) as CookieSettings) ?? {};
  } catch {
    return {};
  }
}

export function sanitizeSchemaSourceDir(value: unknown): string {
  if (typeof value !== "string") return "";
  let s = value.replace(/[\u0000-\u001F\u007F]/g, "").trim();
  if (s.length >= 2 && ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'")))) s = s.slice(1, -1).trim();
  return s.slice(0, 1024);
}

async function loadUserServices() {
  if (typeof window === "undefined") return;
  servicesLoadController?.abort();
  const controller = new AbortController();
  servicesLoadController = controller;
  const accountId = accounts.activeAccountId;
  const generation = accountGeneration;
  try {
    if (legacyFrontendTargets.length > 0) {
      const existing = await fetchUserServices({ signal: controller.signal, accountId: DEFAULT_ACCOUNT.id });
      const known = new Set(existing.map((s) => s.url));
      const migrated: UserService[] = legacyFrontendTargets
        .map((t): UserService => ({ name: t.name, url: `http://${t.host}:${t.port}`, scope: "account", accountId: DEFAULT_ACCOUNT.id }))
        .filter((s) => !known.has(s.url));
      if (controller.signal.aborted) return;
      if (migrated.length > 0) await saveUserServices({ services: [...existing, ...migrated], accountId: DEFAULT_ACCOUNT.id });
      legacyFrontendTargets = [];
      writeStorage(INFRA_KEY, { enabledKinds: infra.enabledKinds });
    }
    const loaded = await fetchUserServices({ signal: controller.signal, accountId });
    if (generation === accountGeneration && !controller.signal.aborted) infra.userServices = loaded;
  } catch {
    // Older servers have no services endpoint; keep the list empty.
  } finally {
    if (generation === accountGeneration && servicesLoadController === controller) {
      infra.userServicesLoaded = true;
      servicesLoadController = null;
    }
  }
}

const isValidKnownAccount = (v: unknown): v is KnownAccount =>
  typeof v === "object" && v !== null && typeof (v as KnownAccount).id === "string" && typeof (v as KnownAccount).label === "string";

const isValidInfraKind = (v: unknown): v is InfraProbeKind => typeof v === "string" && VALID_INFRA_KINDS.has(v);

const isValidFrontendTarget = (v: unknown): v is LegacyFrontendTarget =>
  typeof v === "object" &&
  v !== null &&
  typeof (v as LegacyFrontendTarget).name === "string" &&
  typeof (v as LegacyFrontendTarget).host === "string" &&
  typeof (v as LegacyFrontendTarget).port === "number";
