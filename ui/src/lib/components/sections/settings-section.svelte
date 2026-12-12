<script lang="ts">
  import { PlusIcon, TrashIcon, CheckIcon, MonitorIcon, SunIcon, MoonIcon, ArchiveIcon, ArrowCounterClockwiseIcon, CaretRightIcon, PencilSimpleIcon } from "phosphor-svelte";
  import { onMount, tick, untrack, type Snippet } from "svelte";
  import { fly } from "svelte/transition";
  import type { UserService } from "#lib/types";
  import { fetchAccounts, changeAccount, fetchConnections, saveRedisViewerSettings, type ServerAccount, type TarnConnections, type MCPSession } from "#lib/api";
  import { timeAgo } from "#lib/utils";
  import SectionHeader from "#lib/components/sections/section-header.svelte";
  import AccountDeleteConfirmation from "#lib/components/sections/account-delete-confirmation.svelte";
  import AWSConnectionsSettings from "#lib/components/sections/aws-connections-settings.svelte";
  import DitherBand from "#lib/components/home/dither-band.svelte";
  import { TARN_ART, TARN_MUTE } from "#lib/components/home/tarn-art";
  import { BANNER_SCENES, BANNER_STYLES, getBannerPrefs, setBannerScene, setBannerStyle, type BannerScene, type BannerStyle } from "#lib/components/home/banner-prefs.svelte";
  import {
    getDashboard, getUISettings, getInfraSettings, getAccountSettings, refresh,
    setInfraEnabledKinds, setUserServices, setLogRetentionMinutes, setPollingIntervalSeconds,
    setSchemaSourceDir, setThemeMode, setCollapsedSidebarMode, setFormatDatadogLogs,
    switchAccount, addKnownAccount, removeKnownAccount, setAccountLabel, sanitizeSchemaSourceDir,
    type ThemeMode, type CollapsedSidebarMode, type InfraProbeKind,
  } from "#lib/state.svelte";

  let { instanceInfo = null, sidebarCollapsed = false, onToggleSidebar = () => {}, onNavigate = (_tab: string) => {} }: {
    instanceInfo?: { region?: string; accountId?: string; endpoint?: string; version?: string } | null;
    sidebarCollapsed?: boolean; onToggleSidebar?: () => void; onNavigate?: (tab: string) => void;
  } = $props();

  const dashboard = getDashboard(), uiSettings = getUISettings(), infraSettings = getInfraSettings(), accountSettings = getAccountSettings(), banner = getBannerPrefs();
  const serverRedisViewerEnabled = $derived(dashboard.data?.config?.redisViewerEnabled ?? false);

  const INFRA_KINDS: Array<{ id: InfraProbeKind; label: string; detail: string }> = [
    { id: "docker", label: "Docker", detail: "daemon" }, { id: "postgresql", label: "PostgreSQL", detail: ":5432" },
    { id: "redis", label: "Redis", detail: ":6379" }, { id: "mysql", label: "MySQL", detail: ":3306" }, { id: "mongodb", label: "MongoDB", detail: ":27017" },
  ];
  const THEMES: Array<{ id: ThemeMode; label: string; icon: typeof MonitorIcon }> = [
    { id: "system", label: "System", icon: MonitorIcon }, { id: "light", label: "Light", icon: SunIcon }, { id: "dark", label: "Dark", icon: MoonIcon },
  ];
  const POLL_PRESETS = [{ v: 2, label: "2s" }, { v: 5, label: "5s" }, { v: 10, label: "10s" }, { v: 30, label: "30s" }];
  const RETENTION_PRESETS = [{ v: 30, label: "30m" }, { v: 60, label: "1h" }, { v: 360, label: "6h" }, { v: 1440, label: "24h" }];
  const SECTIONS = [
    ["accounts", "Accounts"], ["refresh", "Refresh & retention"], ["appearance", "Appearance"],
    ["banner", "Home banner"], ["workspace", "Workspace"], ["infra", "Infrastructure"],
    ["integrations", "Integrations"], ["aws", "AWS connections"], ["instance", "Instance"],
  ] as const;
  const DEFAULT_ID = "000000000000", STALE_DAYS = 7, DAY_MS = 86_400_000;

  let pollingInterval = $state(uiSettings.pollingIntervalSeconds), themeMode = $state<ThemeMode>(uiSettings.themeMode);
  let collapsedSidebarMode = $state<CollapsedSidebarMode>(uiSettings.collapsedSidebarMode), formatDatadogLogs = $state(uiSettings.formatDatadogLogs);
  let schemaSourceDir = $state(uiSettings.schemaSourceDir), logRetention = $state(uiSettings.logRetentionMinutes);
  let enabledKinds = $state<InfraProbeKind[]>([...infraSettings.enabledKinds]), redisViewer = $state<boolean>(dashboard.data?.config?.redisViewerEnabled ?? false);
  let services = $state<UserService[]>(infraSettings.userServices.map((s) => ({ ...s })));
  let bannerScene = $state<BannerScene>(banner.scene), bannerStyle = $state<BannerStyle>(banner.style);
  const bannerSceneIndex = $derived(Math.max(0, BANNER_SCENES.findIndex((s) => s.id === bannerScene)));
  const bannerLight = $derived(bannerScene === "auto" ? banner.themeLight : bannerScene);
  const bannerDirty = $derived(bannerScene !== banner.scene || bannerStyle !== banner.style);

  let ready = $state(false), savedFlash = $state(false), saving = $state(false), servicesError = $state("");
  let flashTimer: ReturnType<typeof setTimeout> | undefined;

  function reset() {
    pollingInterval = uiSettings.pollingIntervalSeconds; themeMode = uiSettings.themeMode;
    collapsedSidebarMode = uiSettings.collapsedSidebarMode; formatDatadogLogs = uiSettings.formatDatadogLogs;
    schemaSourceDir = uiSettings.schemaSourceDir; logRetention = uiSettings.logRetentionMinutes;
    enabledKinds = [...infraSettings.enabledKinds]; redisViewer = serverRedisViewerEnabled;
    services = infraSettings.userServices.map((s) => ({ ...s }));
    bannerScene = banner.scene; bannerStyle = banner.style; servicesError = "";
  }

  const draftKey = () => JSON.stringify([pollingInterval, themeMode, collapsedSidebarMode, formatDatadogLogs, sanitizeSchemaSourceDir(schemaSourceDir), logRetention, [...enabledKinds].sort(), redisViewer, services, bannerScene, bannerStyle]);
  const storedKey = () => JSON.stringify([uiSettings.pollingIntervalSeconds, uiSettings.themeMode, uiSettings.collapsedSidebarMode, uiSettings.formatDatadogLogs, uiSettings.schemaSourceDir, uiSettings.logRetentionMinutes, [...infraSettings.enabledKinds].sort(), serverRedisViewerEnabled, infraSettings.userServices, banner.scene, banner.style]);
  const dirty = $derived(draftKey() !== storedKey());

  let baseline = untrack(storedKey);
  $effect(() => { const next = storedKey(); untrack(() => { if (draftKey() === baseline) reset(); baseline = next; }); });

  async function save(): Promise<boolean> {
    if (saving) return false;
    saving = true;
    try {
      if (JSON.stringify(services) !== JSON.stringify(infraSettings.userServices)) await setUserServices(services);
      if (redisViewer !== serverRedisViewerEnabled) { await saveRedisViewerSettings(redisViewer); await refresh(); }
    } catch (err) { servicesError = err instanceof Error ? err.message : "Could not save infrastructure settings"; return false; }
    finally { saving = false; }
    setPollingIntervalSeconds(pollingInterval); setThemeMode(themeMode); setCollapsedSidebarMode(collapsedSidebarMode);
    setFormatDatadogLogs(formatDatadogLogs); setSchemaSourceDir(schemaSourceDir); setLogRetentionMinutes(logRetention);
    setInfraEnabledKinds(enabledKinds); setBannerScene(bannerScene); setBannerStyle(bannerStyle);
    reset();
    savedFlash = true; clearTimeout(flashTimer);
    flashTimer = setTimeout(() => (savedFlash = false), 1600);
    return true;
  }

  const saveAndGoHome = async () => { if (await save()) onNavigate("home"); };
  const toggleKind = (id: InfraProbeKind) => { enabledKinds = enabledKinds.includes(id) ? enabledKinds.filter((k) => k !== id) : [...enabledKinds, id]; };

  function onKeydown(e: KeyboardEvent) {
    if (e.key === "Escape" && editingLabel) { e.preventDefault(); void closeLabelEditor(); }
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "s" && dirty) { e.preventDefault(); void save(); }
  }

  // ── Accounts ──
  let newAccountId = $state(""), newAccountLabel = $state(""), newAccountError = $state("");
  let serverAccounts = $state<ServerAccount[]>([]), accountsError = $state(""), accountBusy = $state("");
  let confirmDelete = $state(""), showArchived = $state(false), editingLabel = $state(""), labelDraft = $state("");
  type AccountRow = { id: string; label: string; known: boolean; server?: ServerAccount; stale: string };

  function handleAddAccount() {
    newAccountError = "";
    const id = newAccountId.trim();
    if (!/^\d{12}$/.test(id)) { newAccountError = "Must be exactly 12 digits"; return; }
    if (!addKnownAccount(id, newAccountLabel)) { newAccountError = "Account already exists"; return; }
    newAccountId = ""; newAccountLabel = "";
  }
  async function editLabel(acct: AccountRow) {
    editingLabel = acct.id;
    labelDraft = acct.label === acct.id || (acct.id === DEFAULT_ID && acct.label === "Default") ? "" : acct.label;
    await tick();
    const input = root.querySelector<HTMLInputElement>(`#account-label-${acct.id}`);
    input?.focus(); input?.select();
  }
  async function closeLabelEditor() { const id = editingLabel; editingLabel = ""; await tick(); root.querySelector<HTMLButtonElement>(`#edit-label-${id}`)?.focus(); }
  const saveLabel = () => { setAccountLabel(editingLabel, labelDraft); void closeLabelEditor(); };
  const daysSince = (ts?: string) => { if (!ts) return null; const t = Date.parse(ts); return Number.isNaN(t) ? null : Math.floor((Date.now() - t) / DAY_MS); };
  function staleReason(a?: ServerAccount): string {
    if (!a || a.default || a.archived) return "";
    const d = daysSince(a.lastActivityAt);
    return d !== null && d >= STALE_DAYS ? `No API calls for ${d} days` : a.resourceTotal === 0 && (d === null || d >= 1) ? "No resources" : "";
  }
  function activityLabel(a?: ServerAccount): string {
    if (!a) return "not used yet";
    const d = daysSince(a.lastActivityAt);
    return `${a.resourceTotal} ${a.resourceTotal === 1 ? "resource" : "resources"} · ${d === null ? "no API calls recorded" : d === 0 ? "used today" : `last API call ${d}d ago`}`;
  }

  const accountRows = $derived.by(() => {
    const byId = new Map(serverAccounts.map((a) => [a.id, a]));
    const rows: AccountRow[] = accountSettings.knownAccounts.map((k) => ({ id: k.id, label: k.label, known: true, server: byId.get(k.id), stale: staleReason(byId.get(k.id)) }));
    for (const a of serverAccounts) if (!rows.some((r) => r.id === a.id)) rows.push({ id: a.id, label: a.default ? "Default" : a.id, known: false, server: a, stale: staleReason(a) });
    return rows;
  });
  const activeRows = $derived(accountRows.filter((r) => !r.server?.archived));
  const archivedRows = $derived(accountRows.filter((r) => r.server?.archived));
  const staleCount = $derived(activeRows.filter((r) => r.stale).length);

  async function cancelDelete() { const id = confirmDelete; confirmDelete = ""; await tick(); root.querySelector<HTMLButtonElement>(`#delete-account-${id}`)?.focus(); }
  async function accountAction(id: string, action: "archive" | "restore" | "delete") {
    if (accountBusy) return;
    if (action !== "delete") confirmDelete = "";
    accountBusy = id; accountsError = "";
    try {
      serverAccounts = await changeAccount(id, action);
      if (action !== "restore" && id === accountSettings.activeAccountId) switchAccount(DEFAULT_ID);
      if (action === "delete") removeKnownAccount(id);
    } catch (err) { accountsError = err instanceof Error ? err.message : `Failed to ${action} account`; }
    finally { accountBusy = ""; confirmDelete = ""; }
  }

  // ── Integrations & services ──
  let connections = $state<TarnConnections | null>(null), connectionsError = $state(""), connectionsNow = $state(Date.now());
  async function loadConnections(signal: AbortSignal) {
    try { connections = await fetchConnections(signal); connectionsError = ""; }
    catch (err) { if (signal.aborted) return; connectionsError = err instanceof Error ? err.message : "Could not load connections"; }
    connectionsNow = Date.now();
  }
  const proxy = $derived(connections?.secretsProxy), mcpSessions = $derived(connections?.mcp.sessions ?? []);
  const proxySummary = $derived.by(() => {
    if (!proxy) return "";
    const parts = [`${proxy.requests} ${proxy.requests === 1 ? "request" : "requests"}`];
    if (proxy.denied > 0) parts.push(`${proxy.denied} denied`);
    parts.push(!proxy.requireToken ? "token not required" : proxy.defaultToken ? "default token" : "custom token");
    if (proxy.lastRequestAt) parts.push(`last ${proxy.lastSecretId || "request"}${proxy.lastCaller ? ` from ${proxy.lastCaller}` : ""} ${timeAgo(proxy.lastRequestAt, connectionsNow)}`);
    return parts.join(" · ");
  });
  const sessionSummary = (s: MCPSession) => [...(s.pid ? [`pid ${s.pid}`] : []), `tarn ${s.serverVersion || "--"}`, `connected ${timeAgo(s.connectedAt, connectionsNow)}`].join(" · ");

  let newTargetName = $state(""), newTargetUrl = $state(""), newTargetScope = $state<UserService["scope"]>("account");
  let newServiceNameInput: HTMLInputElement | null = null;
  function addTarget() {
    if (!infraSettings.userServicesLoaded || saving) return;
    let url = newTargetUrl.trim();
    if (!url) return;
    if (/^\d{1,5}$/.test(url)) url = `http://localhost:${url}`;
    services = [...services, newTargetScope === "global" ? { name: newTargetName.trim(), url, scope: "global" } : { name: newTargetName.trim(), url, scope: "account", accountId: accountSettings.activeAccountId }];
    servicesError = ""; newTargetName = ""; newTargetUrl = "";
  }
  function setTargetScope(index: number, scope: string) {
    if (scope !== "account" && scope !== "global") return;
    services = services.map((t, i): UserService => i !== index ? t : scope === "global" ? { name: t.name, url: t.url, scope: "global" } : { name: t.name, url: t.url, scope: "account", accountId: accountSettings.activeAccountId });
  }

  let activeSection = $state("accounts"), scrollRoot: HTMLElement | null = null, root: HTMLElement;
  let jumping: ReturnType<typeof setTimeout> | undefined;
  function jump(id: string) { activeSection = id; clearTimeout(jumping); jumping = setTimeout(() => (jumping = undefined), 700); root.querySelector(`#settings-${id}`)?.scrollIntoView({ behavior: "smooth", block: "start" }); }
  function spy() {
    if (!scrollRoot || jumping) return;
    const { top, height } = scrollRoot.getBoundingClientRect();
    if (scrollRoot.scrollTop + scrollRoot.clientHeight >= scrollRoot.scrollHeight - 4) { activeSection = SECTIONS[SECTIONS.length - 1][0]; return; }
    const line = top + height * 0.3;
    let current: string = SECTIONS[0][0];
    for (const [id] of SECTIONS) { const el = root.querySelector(`#settings-${id}`); if (el && el.getBoundingClientRect().top <= line) current = id; }
    activeSection = current;
  }

  onMount(() => {
    void fetchAccounts().then((a) => { serverAccounts = a; accountsError = ""; }, (e) => { accountsError = e instanceof Error ? e.message : "Failed to load accounts"; });
    const controller = new AbortController();
    void loadConnections(controller.signal);
    const timer = setInterval(() => void loadConnections(controller.signal), Math.max(2, uiSettings.pollingIntervalSeconds) * 1000);
    requestAnimationFrame(() => (ready = true));
    const params = new URLSearchParams(window.location.hash.split("?").slice(1).join("?"));
    const section = params.get("section");
    if (section && SECTIONS.some(([id]) => id === section)) requestAnimationFrame(() => { jump(section); if (params.get("add") === "service") newServiceNameInput?.focus(); });
    scrollRoot = root.closest("main");
    scrollRoot?.addEventListener("scroll", spy, { passive: true });
    return () => { clearInterval(timer); controller.abort(); scrollRoot?.removeEventListener("scroll", spy); clearTimeout(flashTimer); clearTimeout(jumping); };
  });

  const activeIndex = $derived(Math.max(0, SECTIONS.findIndex(([id]) => id === activeSection)));
  const themeIndex = $derived(THEMES.findIndex((t) => t.id === themeMode));
</script>

<svelte:window onkeydown={onKeydown} />

{#snippet acctRowTail(acct: AccountRow)}
  {#if editingLabel === acct.id}
    <form id="label-editor-{acct.id}" class="label-editor" onsubmit={(e) => { e.preventDefault(); saveLabel(); }}>
      <label for="account-label-{acct.id}">Account label</label>
      <input id="account-label-{acct.id}" class="field" bind:value={labelDraft} placeholder="Label (optional)" />
      <button type="submit" class="pill pill-btn primary">Save</button>
      <button type="button" class="pill pill-btn ghost" onclick={closeLabelEditor}>Cancel</button>
      <small>Saved to this browser. Leave blank to use the default label.</small>
    </form>
  {/if}
  {#if confirmDelete === acct.id}
    <div class="row-confirmation">
      <AccountDeleteConfirmation accountId={acct.id} label={acct.label} busy={accountBusy === acct.id} onconfirm={() => accountAction(acct.id, "delete")} oncancel={cancelDelete} />
    </div>
  {/if}
{/snippet}

{#snippet labelBtn(acct: AccountRow)}
  <button type="button" id="edit-label-{acct.id}" class="icon-btn show" disabled={!!accountBusy} onclick={() => editLabel(acct)} aria-label="Edit label for account {acct.id}" title="Edit label" aria-expanded={editingLabel === acct.id} aria-controls="label-editor-{acct.id}"><PencilSimpleIcon size={12} /></button>
{/snippet}

{#snippet deleteBtn(acct: AccountRow)}
  <button type="button" id="delete-account-{acct.id}" class="icon-btn danger" class:show={confirmDelete === acct.id} disabled={!!accountBusy} onclick={() => (confirmDelete = acct.id)} aria-expanded={confirmDelete === acct.id} aria-controls="delete-confirmation-{acct.id}" title="Delete this account and all of its data" aria-label="Delete account {acct.id}"><TrashIcon size={12} /></button>
{/snippet}

{#snippet toggleRow(title: string, desc: string | Snippet, ariaLabel: string, firstOn: boolean, firstLabel: string, secondLabel: string, onFirst: () => void, onSecond: () => void)}
  <div class="setting wrapping-setting">
    <div class="setting-label"><span>{title}</span><small>{#if typeof desc === "string"}{desc}{:else}{@render desc()}{/if}</small></div>
    <div class="segmented two-options" role="group" aria-label={ariaLabel}>
      <span class="segmented-pill" aria-hidden="true" style="transform: translateX({firstOn ? 0 : 100}%)"></span>
      <button type="button" aria-pressed={firstOn} class:on={firstOn} onclick={onFirst}>{firstLabel}</button>
      <button type="button" aria-pressed={!firstOn} class:on={!firstOn} onclick={onSecond}>{secondLabel}</button>
    </div>
  </div>
{/snippet}

<div class="settings" bind:this={root}>
  <SectionHeader title="Settings" description="Browser preferences and local instance connections" {sidebarCollapsed} {onToggleSidebar} />
  <div class="settings-grid">
    <nav class="index" aria-label="Settings sections">
      <span class="index-pill" style="transform: translateY({activeIndex * 30}px)"></span>
      {#each SECTIONS as [id, label] (id)}<button type="button" class="index-item" class:active={id === activeSection} onclick={() => jump(id)}>{label}</button>{/each}
    </nav>

    <div class="panels">
      <section id="settings-accounts" class="panel">
        <header><h2>Accounts</h2><p>The active account scopes every API request. Switching applies immediately.</p></header>
        {#if staleCount > 0}<p class="callout" transition:fly={{ y: -4, duration: 160 }}>{staleCount} {staleCount === 1 ? "account looks" : "accounts look"} unused. Archiving stops an account's background work and removes its containers; its data stays on disk until you delete it.</p>{/if}
        <ul class="rows">
          {#each activeRows as acct (acct.id)}
            {@const isActive = acct.id === accountSettings.activeAccountId}
            {@const isDefault = acct.id === DEFAULT_ID}
            <li class="row" class:is-active={isActive} class:is-stale={!!acct.stale}>
              <span class="row-main"><span class="row-title">{acct.label}</span><span class="row-sub mono">{acct.id} · {activityLabel(acct.server)}</span></span>
              {#if acct.stale}<span class="pill pill-stale" title={acct.stale}>{acct.stale}</span>{/if}
              {@render labelBtn(acct)}
              {#if isActive}<span class="pill pill-accent"><CheckIcon size={10} weight="bold" />Active</span>{:else}<button type="button" class="pill pill-btn" onclick={() => switchAccount(acct.id)}>Switch</button>{/if}
              {#if !isDefault && acct.server}<button type="button" class="icon-btn" class:show={!!acct.stale} disabled={!!accountBusy} onclick={() => accountAction(acct.id, "archive")} title="Archive: stop its services and containers, keep its data" aria-label="Archive account {acct.id}"><ArchiveIcon size={12} /></button>{/if}
              {#if isDefault}<span class="icon-spacer"></span>{:else if acct.server}{@render deleteBtn(acct)}{:else}<button type="button" class="icon-btn danger" onclick={() => removeKnownAccount(acct.id)} title="Forget this account on this dashboard" aria-label="Forget account {acct.id}"><TrashIcon size={12} /></button>{/if}
              {@render acctRowTail(acct)}
            </li>
          {/each}
        </ul>
        {#if archivedRows.length > 0}
          <button type="button" class="archived-toggle" aria-expanded={showArchived} onclick={() => (showArchived = !showArchived)}><CaretRightIcon size={10} class={showArchived ? "rotated" : ""} /> Archived ({archivedRows.length})</button>
          {#if showArchived}
            <ul class="rows archived" transition:fly={{ y: -4, duration: 160 }}>
              {#each archivedRows as acct (acct.id)}
                <li class="row">
                  <span class="row-main"><span class="row-title">{acct.label}</span><span class="row-sub mono">{acct.id} · {acct.server?.resourceTotal ?? 0} resources · archived {daysSince(acct.server?.archivedAt) ?? 0}d ago</span></span>
                  {@render labelBtn(acct)}
                  <button type="button" class="pill pill-btn" disabled={!!accountBusy} onclick={() => accountAction(acct.id, "restore")}><ArrowCounterClockwiseIcon size={10} />Restore</button>
                  {@render deleteBtn(acct)}
                  {@render acctRowTail(acct)}
                </li>
              {/each}
            </ul>
          {/if}
        {/if}
        {#if accountsError}<p class="error" role="alert">{accountsError}</p>{/if}
        <div class="add-row accounts">
          <input class="field mono" maxlength="12" inputmode="numeric" placeholder="012345678901" aria-label="New AWS account ID" bind:value={newAccountId} onkeydown={(e) => e.key === "Enter" && handleAddAccount()} />
          <input class="field" placeholder="Label (optional)" aria-label="Account label (optional)" bind:value={newAccountLabel} onkeydown={(e) => e.key === "Enter" && handleAddAccount()} />
          <button type="button" class="add-btn" onclick={handleAddAccount} aria-label="Add account"><PlusIcon size={12} weight="bold" /></button>
        </div>
        {#if newAccountError}<p class="error" transition:fly={{ y: -4, duration: 140 }}>{newAccountError}</p>{/if}
      </section>

      <section id="settings-refresh" class="panel">
        <header><h2>Refresh &amp; retention</h2><p>How often the dashboard polls, and how long logs and traces are kept.</p></header>
        <div class="setting">
          <div class="setting-label"><span>Polling interval</span><small>Live backend state refresh</small></div>
          <div class="setting-control">
            <div class="chips">{#each POLL_PRESETS as p}<button type="button" class="chip" class:on={pollingInterval === p.v} onclick={() => (pollingInterval = p.v)}>{p.label}</button>{/each}</div>
            <label class="unit-field"><input type="number" min="1" max="120" step="1" bind:value={pollingInterval} aria-label="Polling interval seconds" /><span>sec</span></label>
          </div>
        </div>
        <div class="setting">
          <div class="setting-label"><span>Log &amp; trace retention</span><small>Logs are kept in memory only. Older events are removed. Max 24h.</small></div>
          <div class="setting-control">
            <div class="chips">{#each RETENTION_PRESETS as p}<button type="button" class="chip" class:on={logRetention === p.v} onclick={() => (logRetention = p.v)}>{p.label}</button>{/each}</div>
            <label class="unit-field"><input type="number" min="1" max="1440" step="1" bind:value={logRetention} aria-label="Retention minutes" /><span>min</span></label>
          </div>
        </div>
      </section>

      <section id="settings-appearance" class="panel">
        <header><h2>Appearance</h2><p>Choose a theme, how the sidebar collapses and how logs read.</p></header>
        <div class="setting">
          <div class="setting-label"><span>Theme</span></div>
          <div class="segmented" role="radiogroup" aria-label="Theme">
            <span class="segmented-pill" style="transform: translateX({themeIndex * 100}%)"></span>
            {#each THEMES as t (t.id)}{@const Icon = t.icon}<button type="button" role="radio" aria-checked={themeMode === t.id} class:on={themeMode === t.id} onclick={() => (themeMode = t.id)}><Icon size={12} weight={themeMode === t.id ? "fill" : "regular"} />{t.label}</button>{/each}
          </div>
        </div>
        {@render toggleRow("Collapsed sidebar", "Keep navigation icons visible or hide the sidebar completely.", "Collapsed sidebar", collapsedSidebarMode === "icons", "Icons", "Hidden", () => (collapsedSidebarMode = "icons"), () => (collapsedSidebarMode = "hidden"))}
        {@render toggleRow("JSON logs", "Show the message or event and its fields. Datadog logs also show service and trace details.", "JSON logs", formatDatadogLogs, "Formatted", "Raw", () => (formatDatadogLogs = true), () => (formatDatadogLogs = false))}
      </section>

      <section id="settings-banner" class="panel">
        <header><h2>Home banner</h2><p>The mountain lake across the top of Home.</p></header>
        <div class="setting wrapping-setting">
          <div class="setting-label"><span>Scene</span><small>Follow the theme, or keep it day or night.</small></div>
          <div class="segmented" role="radiogroup" aria-label="Banner scene">
            <span class="segmented-pill" aria-hidden="true" style="transform: translateX({bannerSceneIndex * 100}%)"></span>
            {#each BANNER_SCENES as sc (sc.id)}<button type="button" role="radio" aria-checked={bannerScene === sc.id} class:on={bannerScene === sc.id} onclick={() => (bannerScene = sc.id)}>{sc.label}</button>{/each}
          </div>
        </div>
        <div class="setting stacked">
          <div class="setting-label"><span>Style</span><small>How the painting is drawn.</small></div>
          <div class="banner-styles" role="radiogroup" aria-label="Banner style">
            {#each BANNER_STYLES as st (st.id)}
              <button type="button" role="radio" class="banner-style" class:on={bannerStyle === st.id} aria-checked={bannerStyle === st.id} onclick={() => (bannerStyle = st.id)}>
                <span class="banner-preview">{#if st.render}<DitherBand src={TARN_ART[bannerLight]} position={0.5} fade={0.2} mute={st.render.mode === "smooth" ? 0 : TARN_MUTE[bannerLight]} mode={st.render.mode} cell={st.render.cell} levels={st.render.levels} class="banner-preview-band" />{/if}</span>
                <span class="banner-style-label">{st.label}</span><small>{st.detail}</small>
              </button>
            {/each}
          </div>
        </div>
      </section>

      <section id="settings-workspace" class="panel">
        <header><h2>Workspace</h2><p>Local sources used by Chaos Probe.</p></header>
        <div class="setting stacked">
          <div class="setting-label"><span>Schema source</span><small>Directory scanned for <code>schemas.ts</code> and event samples</small></div>
          <input class="field mono" placeholder="/path/to/lambda-repos" aria-label="Schema source directory" bind:value={schemaSourceDir} onblur={() => (schemaSourceDir = sanitizeSchemaSourceDir(schemaSourceDir))} />
        </div>
      </section>

      <section id="settings-infra" class="panel">
        <header><h2>Infrastructure</h2><p>Local services probed by the backend and shown in topology and health.</p></header>
        <div class="chips wrap">
          {#each INFRA_KINDS as kind (kind.id)}{@const on = enabledKinds.includes(kind.id)}<button type="button" class="probe" class:on aria-pressed={on} onclick={() => toggleKind(kind.id)}>{kind.label}<span class="mono dim">{kind.detail}</span></button>{/each}
        </div>
        {#snippet redisDesc()}Show the Redis viewer section for probed instances (also available via <code>--redis-viewer</code> / <code>--rv</code>). External and shared across account IDs.{/snippet}
        {@render toggleRow("Redis viewer", redisDesc, "Redis viewer", redisViewer, "Enabled", "Disabled", () => (redisViewer = true), () => (redisViewer = false))}
        <div class="subhead">Additional services</div>
        <p class="hint">APIs and apps your functions call: a port, host:port, LAN IP or full URL (http, https, tcp, redis, rediss). Probed by the Tarn server. Services belong to this account unless set to Global. Global services are shared across all accounts.</p>
        {#if services.length > 0}
          <ul class="rows">
            {#each services as target, i (i)}
              <li class="row" transition:fly={{ y: -4, duration: 160 }}>
                <span class="row-main"><span class="row-title">{target.name || "Unnamed"}</span></span>
                <span class="pill mono" title={target.url}>{target.url}</span>
                <select class="field service-scope" aria-label="Visibility for {target.name || target.url}" value={target.scope} onchange={(e) => setTargetScope(i, e.currentTarget.value)} disabled={saving}><option value="account">This account</option><option value="global">Global</option></select>
                <button type="button" class="icon-btn danger" onclick={() => (services = services.filter((_, j) => j !== i))} aria-label="Remove {target.name || target.url}"><TrashIcon size={12} /></button>
              </li>
            {/each}
          </ul>
        {/if}
        <div class="add-row services">
          <input class="field" bind:this={newServiceNameInput} placeholder="Service name" aria-label="New service name" bind:value={newTargetName} onkeydown={(e) => e.key === "Enter" && addTarget()} />
          <input class="field mono" placeholder="8080, 192.168.1.20:3000 or https://api.lan/health" aria-label="New target URL or port" bind:value={newTargetUrl} onkeydown={(e) => e.key === "Enter" && addTarget()} />
          <button type="button" class="add-btn" onclick={addTarget} disabled={!infraSettings.userServicesLoaded || saving} aria-label="Add service"><PlusIcon size={12} weight="bold" /></button>
          <label class="new-service-scope">Visibility<select class="field service-scope" bind:value={newTargetScope} aria-label="New service visibility"><option value="account">This account</option><option value="global">Global</option></select></label>
        </div>
        {#if servicesError}<p class="error">{servicesError}</p>{/if}
      </section>

      <section id="settings-integrations" class="panel">
        <header><h2>Integrations</h2><p>Editor and Lambda tooling plugged into this Tarn.</p></header>
        {#if connectionsError && !connections}<p class="error" role="alert">{connectionsError}</p>{/if}
        <div class="subhead first">MCP</div>
        {#if mcpSessions.length > 0}
          <ul class="rows">
            {#each mcpSessions as session (session.id)}
              <li class="row" transition:fly={{ y: -4, duration: 160 }}>
                <span class="row-main"><span class="row-title">{session.clientName || "MCP client"} <span class="mono dim">{session.clientVersion ?? ""}</span></span><span class="row-sub mono">{sessionSummary(session)}</span></span>
                <span class="pill pill-accent">Connected</span>
              </li>
            {/each}
          </ul>
        {:else if connections}
          <p class="hint">No MCP sessions reporting. Point your editor at <code>tarn mcp</code>, e.g. <code>{`{"servers":{"tarn":{"command":"tarn","args":["mcp"]}}}`}</code> in <code>.mcp.json</code>.</p>
        {/if}
        <div class="subhead">Secrets proxy</div>
        {#if proxy?.enabled}
          <ul class="rows"><li class="row"><span class="row-main"><span class="row-title mono">http://{proxy.address}</span><span class="row-sub mono">{proxySummary}</span></span><span class="pill pill-accent">Listening</span></li></ul>
        {:else if proxy}
          <p class="hint">Off. Start Tarn with <code>--expose-secrets-proxy</code> to serve the Lambda secrets extension API on <code>{proxy.address}</code>.</p>
        {/if}
      </section>

      <section id="settings-aws" class="panel">
        <header><h2>AWS connections</h2><p>Real AWS identities saved on this machine.</p></header>
        <AWSConnectionsSettings />
      </section>

      <section id="settings-instance" class="panel">
        <header><h2>Instance</h2><p>Read-only details of the connected Tarn.</p></header>
        <dl class="kv">
          {#each [["Version", instanceInfo?.version], ["Region", instanceInfo?.region], ["Account", instanceInfo?.accountId], ["API URL", instanceInfo?.endpoint]] as [k, v] (k)}<dt>{k}</dt><dd class="mono">{v ?? "--"}</dd>{/each}
        </dl>
      </section>
    </div>
  </div>

  {#if ready && (dirty || savedFlash)}
    <div class="savebar" transition:fly={{ y: 16, duration: 220 }}>
      {#if dirty}
        <span class="savebar-dot"></span><span class="savebar-text">Unsaved changes</span>
        <button type="button" class="pill pill-btn ghost" onclick={reset}>Discard</button>
        {#if bannerDirty}<button type="button" class="pill pill-btn secondary" disabled={saving} onclick={saveAndGoHome}>Save and go home</button>{/if}
        <button type="button" class="pill pill-btn primary" disabled={saving} onclick={save}>{saving ? "Saving…" : "Save"} <kbd>⌘S</kbd></button>
      {:else}
        <CheckIcon size={12} weight="bold" class="text-[var(--accent-green)]" /><span class="savebar-text">Saved</span>
      {/if}
    </div>
  {/if}
</div>

<style>
  .settings { position: relative; display: flex; flex-direction: column; min-height: 100%; }
  .mono { font-family: var(--font-mono, ui-monospace, monospace); }
  .dim { color: var(--text-tertiary); }
  .settings-grid { display: grid; grid-template-columns: 180px minmax(0, 1fr); max-width: 1320px; gap: 32px; padding: 20px 0 96px; }
  @media (max-width: 900px) { .settings-grid { grid-template-columns: minmax(0, 1fr); } .index { display: none !important; } }
  .index { position: sticky; top: 0; align-self: start; display: flex; flex-direction: column; }
  .index-pill { position: absolute; left: 0; right: 0; top: 0; height: 28px; border-radius: 5px; background: var(--bg-element); border: 1px solid var(--border-default); transition: transform 260ms var(--ease-snappy); }
  .index-pill::before { content: ""; position: absolute; left: 6px; top: 8px; bottom: 8px; width: 2.5px; border-radius: 2px; background: var(--text-primary); opacity: 0.9; }
  .index-item { position: relative; height: 28px; margin-bottom: 2px; padding: 0 10px; text-align: left; font-size: 12px; color: var(--text-tertiary); border-radius: 7px; transition: color 120ms ease, padding-left 220ms var(--ease-snappy); }
  .index-item:hover, .segmented button:hover { color: var(--text-secondary); }
  .index-item.active { color: var(--text-primary); padding-left: 18px; }
  .panels { display: flex; flex-direction: column; gap: 14px; }
  .panel { scroll-margin-top: 12px; padding: 6px 2px 22px; animation: panelIn 320ms var(--ease-snappy) both; }
  .panel:nth-child(2) { animation-delay: 30ms; } .panel:nth-child(3) { animation-delay: 60ms; } .panel:nth-child(4) { animation-delay: 90ms; } .panel:nth-child(5) { animation-delay: 120ms; } .panel:nth-child(6) { animation-delay: 150ms; }
  @keyframes panelIn { from { opacity: 0; transform: translateY(6px); } }
  .panel header { margin-bottom: 12px; }
  .panel h2 { font-size: 13px; font-weight: 600; color: var(--text-primary); letter-spacing: -0.01em; }
  .panel header p { margin-top: 2px; font-size: 11.5px; color: var(--text-secondary); }
  .subhead { margin: 16px 0 8px; font-size: 10.5px; text-transform: uppercase; letter-spacing: 0.08em; color: var(--text-tertiary); }
  .subhead.first { margin-top: 0; }
  .hint code { font-family: var(--font-mono, ui-monospace, monospace); font-size: 10.5px; padding: 1px 5px; border-radius: 4px; color: var(--text-secondary); background: var(--code-bg); word-break: break-all; }
  .setting { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 10px 0; border-top: 1px solid var(--border-subtle); }
  .panel header + .setting { border-top: 0; padding-top: 0; }
  .setting.stacked { flex-direction: column; align-items: stretch; gap: 8px; }
  .wrapping-setting { flex-wrap: wrap; }
  .setting-label { display: flex; flex-direction: column; gap: 1px; min-width: 0; }
  .setting-label span { font-size: 12.5px; color: var(--text-primary); }
  .setting-label small { font-size: 11px; color: var(--text-tertiary); }
  .setting-control { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; justify-content: flex-end; }
  .field { height: 30px; width: 100%; min-width: 0; padding: 0 10px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-app); color: var(--text-primary); font-size: 12px; outline: none; transition: border-color 120ms ease, background 120ms ease; }
  .field::placeholder { color: var(--text-tertiary); }
  .field:hover { border-color: var(--border-default); }
  .field:focus, .unit-field:focus-within { border-color: var(--border-focus); }
  .unit-field { display: inline-flex; align-items: center; height: 28px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-app); padding: 0 10px 0 4px; transition: border-color 120ms ease; }
  .unit-field input { width: 48px; background: transparent; border: 0; outline: none; text-align: right; font-size: 12px; color: var(--text-primary); font-variant-numeric: tabular-nums; }
  .unit-field input::-webkit-inner-spin-button { display: none; }
  .unit-field span { margin-left: 6px; font-size: 11px; color: var(--text-tertiary); }
  .chips { display: inline-flex; gap: 4px; }
  .chips.wrap { flex-wrap: wrap; gap: 6px; }
  .chip, .probe { display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 10px; border-radius: 8px; border: 1px solid var(--border-subtle); font-size: 11.5px; color: var(--text-secondary); background: transparent; transition: color 120ms ease, background 120ms ease, border-color 120ms ease, transform 120ms ease; }
  .chip:hover, .probe:hover, .pill-btn:hover { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element-hover); }
  .chip:active, .probe:active, .pill-btn:active, .add-btn:active, .banner-style:active { transform: scale(0.96); }
  .chip.on, .probe.on { color: var(--text-primary); border-color: color-mix(in srgb, var(--accent-green) 45%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  .probe .mono { font-size: 10.5px; }
  .pill { display: inline-flex; align-items: center; gap: 4px; height: 22px; padding: 0 9px; border-radius: 8px; font-size: 11px; color: var(--text-secondary); border: 1px solid var(--border-subtle); white-space: nowrap; }
  .pill-accent { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 35%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  .pill-btn { cursor: pointer; transition: color 120ms ease, background 120ms ease, border-color 120ms ease, transform 120ms ease; }
  .pill-btn.primary { height: 26px; padding: 0 12px; color: var(--bg-stage); background: var(--text-primary); border-color: var(--text-primary); }
  .pill-btn.primary:hover { opacity: 0.88; background: var(--text-primary); color: var(--bg-stage); }
  .pill-btn.ghost, .pill-btn.secondary { height: 26px; padding: 0 12px; }
  .pill-btn.secondary { color: var(--text-primary); border-color: var(--border-default); }
  kbd { font: inherit; font-size: 10px; opacity: 0.55; margin-left: 2px; }
  .rows { display: flex; flex-direction: column; gap: 2px; }
  .row { position: relative; display: flex; flex-wrap: wrap; align-items: center; gap: 10px; padding: 7px 8px 7px 10px; border-radius: 8px; border: 1px solid transparent; transition: background 120ms ease, border-color 120ms ease, padding-left 220ms var(--ease-snappy); }
  .row:hover, .banner-style:hover { background: var(--bg-element-hover); }
  .row.is-active { padding-left: 18px; border-color: var(--border-default); background: var(--bg-element); }
  .row.is-active::before { content: ""; position: absolute; left: 6px; top: 10px; bottom: 10px; width: 2.5px; border-radius: 2px; background: var(--text-primary); opacity: 0.9; }
  .row-main { display: flex; flex-direction: column; flex: 1; min-width: 0; }
  .row-confirmation { flex-basis: 100%; min-width: 0; }
  .label-editor { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; flex-basis: 100%; min-width: 0; padding: 8px 0; }
  .label-editor label { flex-basis: 100%; font-size: 12px; color: var(--text-secondary); }
  .label-editor .field { flex: 1; min-width: 100px; }
  .label-editor small { flex-basis: 100%; font-size: 11px; color: var(--text-tertiary); }
  .row-title { font-size: 12.5px; color: var(--text-primary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .row-sub { font-size: 10.5px; color: var(--text-tertiary); }
  .icon-btn, .icon-spacer { width: 24px; height: 24px; flex-shrink: 0; }
  .icon-btn { display: inline-flex; align-items: center; justify-content: center; border-radius: 8px; color: var(--text-tertiary); opacity: 0; transition: opacity 120ms ease, color 120ms ease, background 120ms ease; }
  .row:hover .icon-btn, .icon-btn:focus-visible, .icon-btn.show { opacity: 1; }
  .icon-btn.danger:hover { color: var(--accent-red); background: color-mix(in srgb, var(--accent-red) 12%, transparent); }
  .icon-btn:not(.danger):hover, .archived-toggle:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .icon-btn:disabled { opacity: 0.4; cursor: not-allowed; }
  .add-row { display: grid; gap: 6px; margin-top: 8px; }
  .add-row.accounts { grid-template-columns: 9rem minmax(0, 1fr) 30px; }
  .add-row.services { grid-template-columns: 10rem minmax(0, 1fr) 30px; }
  .service-scope { width: auto; flex-shrink: 0; }
  .new-service-scope { grid-column: 1 / -1; display: flex; align-items: center; gap: 8px; font-size: 12px; color: var(--text-secondary); }
  .row .pill { max-width: 55%; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .hint { margin: -2px 0 8px; font-size: 11px; color: var(--text-tertiary); }
  .add-btn { display: inline-flex; align-items: center; justify-content: center; width: 30px; height: 30px; border-radius: 8px; border: 1px solid var(--border-subtle); color: var(--text-secondary); transition: color 120ms ease, background 120ms ease, border-color 120ms ease, transform 120ms ease; }
  .add-btn:hover { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 45%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  .error { margin-top: 6px; font-size: 11px; color: var(--accent-red); }
  .callout, .pill-stale { border: 1px solid color-mix(in srgb, var(--accent-amber) 35%, transparent); background: color-mix(in srgb, var(--accent-amber) 8%, transparent); }
  .callout { margin-bottom: 8px; padding: 8px 10px; border-radius: 8px; font-size: 11.5px; line-height: 1.5; color: var(--text-secondary); }
  .pill-stale { color: var(--accent-amber); }
  .row.is-stale:not(.is-active)::before { content: ""; position: absolute; left: 3px; top: 10px; bottom: 10px; width: 2.5px; border-radius: 2px; background: var(--accent-amber); opacity: 0.8; }
  .archived-toggle { display: inline-flex; align-items: center; gap: 6px; margin-top: 8px; padding: 4px 6px; border-radius: 8px; font-size: 11px; color: var(--text-tertiary); transition: color 120ms ease, background 120ms ease; }
  .archived-toggle :global(.rotated) { transform: rotate(90deg); }
  .archived-toggle :global(svg) { transition: transform 200ms var(--ease-snappy); }
  .rows.archived .row-title { color: var(--text-secondary); }
  .segmented { position: relative; display: inline-grid; grid-template-columns: repeat(3, 84px); padding: 2px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-app); }
  .segmented-pill { position: absolute; top: 2px; bottom: 2px; left: 2px; width: 84px; border-radius: 6px; background: var(--bg-stage); border: 1px solid var(--border-default); transition: transform 280ms var(--ease-snappy); }
  .segmented.two-options { grid-template-columns: repeat(2, 84px); flex-shrink: 0; }
  .segmented button { position: relative; display: inline-flex; align-items: center; justify-content: center; gap: 5px; height: 24px; font-size: 11.5px; color: var(--text-tertiary); transition: color 140ms ease; }
  .segmented button.on { color: var(--text-primary); }
  .banner-styles { display: grid; grid-template-columns: repeat(auto-fill, minmax(132px, 1fr)); gap: 6px; }
  .banner-style { display: flex; flex-direction: column; align-items: flex-start; gap: 2px; padding: 6px 6px 8px; border-radius: 8px; border: 1px solid transparent; text-align: left; transition: background 120ms ease, border-color 120ms ease, transform 200ms var(--ease-snappy); }
  .banner-style.on { background: var(--bg-element); border-color: var(--border-default); }
  .banner-preview { position: relative; display: block; width: 100%; height: 64px; margin-bottom: 4px; overflow: hidden; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-stage); }
  .banner-preview :global(.banner-preview-band) { position: absolute; inset: 0; }
  .banner-style-label { font-size: 12px; color: var(--text-primary); }
  .banner-style small { font-size: 10.5px; color: var(--text-tertiary); }
  .kv { display: grid; grid-template-columns: 7rem 1fr; row-gap: 6px; font-size: 12px; }
  .kv dt { color: var(--text-tertiary); }
  .kv dd { color: var(--text-primary); word-break: break-all; }
  .savebar { position: sticky; bottom: 12px; align-self: center; z-index: 5; margin-top: -60px; display: inline-flex; align-items: center; gap: 8px; height: 40px; padding: 0 6px 0 14px; border-radius: 8px; border: 1px solid var(--border-default); background: var(--bg-element); }
  .savebar-text { font-size: 12px; color: var(--text-secondary); margin-right: 6px; }
  .savebar-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--accent-amber); animation: breathe 1.6s ease-in-out infinite; }
  @keyframes breathe { 50% { opacity: 0.35; } }
  button:focus-visible { outline: 1px solid var(--border-focus); outline-offset: 2px; }
  @media (prefers-reduced-motion: reduce) { .panel, .savebar-dot { animation: none; } .index-pill, .segmented-pill { transition: none; } }
</style>
