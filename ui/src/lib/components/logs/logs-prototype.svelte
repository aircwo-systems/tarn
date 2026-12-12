<script lang="ts">
  // Throwaway POC: two log metrics layouts on /?logs-poc=1&variant=A#logs.
  // Fixtures and all interactions are in memory. Current-account mode is read-only.
  import { onMount, tick } from "svelte";
  import { MagnifyingGlassIcon, ArrowUpRightIcon, CaretDownIcon, XIcon } from "phosphor-svelte";
  import { page } from "$app/state";
  import { fetchLogGroups, fetchAllLogEvents } from "#lib/api";
  import type { LogEvent, LogGroupSummary } from "#lib/types";
  import LogStream, { keyEvents } from "./log-stream.svelte";
  import PrototypeSwitcher from "./prototype-switcher.svelte";

  const variant = $derived(page.url.searchParams.get("variant") === "B" ? "B" : "A");
  const bucketCount = 48;
  const names = ["/aws/lambda/checkout", "/ecs/payments", "/tarn/api", "/tarn/system"];
  const startTime = Date.UTC(2026, 9, 13, 12, 0);
  const fixture: LogEvent[] = Array.from({ length: 480 }, (_, index) => {
    const minute = Math.floor(index / 32);
    const incident = minute >= 8 && minute <= 9;
    const group = names[index % names.length];
    const level = incident && index % 4 < 2 ? "ERROR" : index % 13 === 0 ? "WARN" : index % 11 === 0 ? "DEBUG" : "INFO";
    const message = level === "ERROR" ? "Payment upstream timed out. Retry budget exhausted" : level === "WARN" ? "Queue backlog above threshold. Retrying delivery" : ["Order accepted", "Payment authorised", "POST /checkout 200 42ms", "Worker heartbeat received"][index % 4];
    return { timestamp: new Date(startTime + Math.round((index / 479 + .11 * Math.sin(index / 479 * Math.PI * 2)) * 898125)).toISOString(), level, source: group === "/tarn/api" ? "api" : group === "/tarn/system" ? "system" : "output", streamName: `${group}/request-worker`, message: `${message} · order=${10420 + Math.floor(index / 4)}` };
  }).reverse();
  let dataset = $state("fixture");
  let compareGroups = $state(false);
  let hoveredIndex = $state<number | null>(null);
  let sourceEvents = $state<LogEvent[]>(fixture);
  let groups = $state<LogGroupSummary[]>([]);
  let selectedGroups = $state<string[]>([]);
  let levels = $state<string[]>([]);
  let query = $state("");
  let order = $state<"asc" | "desc">("desc");
  let selectedKey = $state<string | null>(null);
  let selectedEvent = $state<LogEvent | null>(null);
  let viewport = $state({ first: 0, last: 0 });
  let stream = $state<ReturnType<typeof LogStream> | null>(null);
  let loading = $state(false);
  let error = $state("");
  let total = $state(fixture.length);
  let controller: AbortController | null = null;

  const groupNames = $derived(dataset === "fixture" ? names : groups.map(g => g.name));
  function groupFor(event: LogEvent) {
    return [...groupNames].sort((a,b) => b.length - a.length).find(name => event.streamName.startsWith(`${name}/`)) ?? "Unknown group";
  }
  function matchesControls(event: LogEvent) {
    return (!levels.length || levels.includes(event.level)) &&
      (!query.trim() || event.message.toLowerCase().includes(query.trim().toLowerCase()));
  }
  const candidates = $derived(sourceEvents.filter(matchesControls));
  const events = $derived.by(() => candidates.filter(event =>
    !selectedGroups.length || selectedGroups.includes(groupFor(event))
  ).sort((a,b) => (order === "desc" ? -1 : 1) * (Date.parse(a.timestamp) - Date.parse(b.timestamp))));
  const keys = $derived(keyEvents(events));
  const bounds = $derived.by(() => {
    const timestamps = sourceEvents.map(event => Date.parse(event.timestamp)).filter(Number.isFinite);
    const min = timestamps.length ? Math.min(...timestamps) : startTime;
    return { min, max: timestamps.length ? Math.max(min + 1000, ...timestamps) : min + 900000 };
  });
  function bucketIndex(timestamp: string) { return Math.max(0, Math.min(bucketCount - 1, Math.floor((Date.parse(timestamp) - bounds.min) / (bounds.max - bounds.min) * bucketCount))); }
  const buckets = $derived.by(() => {
    const result = Array.from({ length: bucketCount }, (_, i) => ({ index: i, rows: Array<number>(), ERROR:0, WARN:0, INFO:0, DEBUG:0 }));
    events.forEach((event, i) => {
      const bucket = result[bucketIndex(event.timestamp)];
      bucket.rows.push(i);
      if (event.level === "ERROR") bucket.ERROR++;
      else if (event.level === "WARN") bucket.WARN++;
      else if (event.level === "DEBUG") bucket.DEBUG++;
      else bucket.INFO++;
    });
    return result;
  });
  const peak = $derived(Math.max(1, ...buckets.map(b => b.rows.length)));
  const counts = $derived({ errors: events.filter(e => e.level === "ERROR").length, warnings: events.filter(e => e.level === "WARN").length });
  const groupStats = $derived(groupNames.map(name => {
    const rows = candidates.filter(event => groupFor(event) === name);
    return { name, count: rows.length, errors: rows.filter(event => event.level === "ERROR").length,
      buckets: Array.from({ length: bucketCount }, (_, index) => {
        const matches = rows.filter(event => bucketIndex(event.timestamp) === index);
        return { index, count: matches.length, errors: matches.filter(event => event.level === "ERROR").length };
      }) };
  }));
  const comparisonGroups = $derived([...groupStats].sort((a,b) => b.errors - a.errors || b.count - a.count || a.name.localeCompare(b.name)).slice(0,6));
  const comparisonPeak = $derived(Math.max(1, ...comparisonGroups.flatMap(group => group.buckets.map(bucket => bucket.count))));
  const hoveredBucket = $derived(hoveredIndex === null ? null : buckets[hoveredIndex]);
  const scopeName = $derived(selectedGroups.length === 1 ? shortName(selectedGroups[0]) : selectedGroups.length ? `${selectedGroups.length} groups` : "All logs");
  const visibleBuckets = $derived(new Set(events.slice(Math.max(0,viewport.first), Math.max(0,viewport.last + 1)).map(e => bucketIndex(e.timestamp))));
  const selectedBucket = $derived(selectedEvent ? bucketIndex(selectedEvent.timestamp) : -1);
  const firstVisible = $derived(events[viewport.first]);
  const lastVisible = $derived(events[viewport.last]);
  function time(timestamp: string | number) { return new Date(timestamp).toISOString().slice(11,19); }
  const viewWindow = $derived.by(() => {
    const indices = [...visibleBuckets];
    if (!indices.length) return null;
    const first = Math.min(...indices), last = Math.max(...indices);
    return { left: first / bucketCount * 100, width: (last - first + 1) / bucketCount * 100 };
  });
  function shortName(name: string) {
    if (name === "/tarn/api") return "Tarn API";
    if (name === "/tarn/system") return "Tarn system";
    return name.replace(/^\/(aws\/lambda|ecs|services)\//, "");
  }
  function groupKind(name: string) { return name.startsWith("/aws/lambda/") ? "Lambda" : name.startsWith("/ecs/") ? "ECS" : name.startsWith("/services/") ? "Service" : "Tarn"; }
  function setGroups(names: string[]) { selectedGroups = names; selectedEvent = null; selectedKey = null; }
  function toggleGroup(name: string) { setGroups(selectedGroups.includes(name) ? selectedGroups.filter(g => g !== name) : [...selectedGroups,name]); }
  async function focusBucket(name: string, index: number) {
    setGroups([name]);
    await tick();
    const row = events.findIndex(event => bucketIndex(event.timestamp) === index);
    if (row >= 0) stream?.scrollToIndex(row);
  }
  function toggleLevel(level: string) { levels = levels.includes(level) ? levels.filter(l => l !== level) : [...levels,level]; }
  function jump(rows: number[]) { if (rows.length) stream?.scrollToIndex(rows[0]); }
  function select(event: LogEvent, key: string) { selectedEvent = event; selectedKey = key; }
  async function loadDataset() {
    controller?.abort();
    selectedGroups = []; levels = []; query = ""; selectedEvent = null; selectedKey = null; error = "";
    if (dataset === "fixture") { sourceEvents = fixture; total = fixture.length; loading = false; return; }
    const ctrl = new AbortController(); controller = ctrl; loading = true;
    sourceEvents = []; total = 0;
    try {
      const [loadedGroups, response] = await Promise.all([fetchLogGroups(ctrl.signal), fetchAllLogEvents({ limit:1000, order:"desc" },ctrl.signal)]);
      if (ctrl.signal.aborted) return;
      groups = loadedGroups; sourceEvents = response.events; total = response.total;
    } catch (cause) { if (!ctrl.signal.aborted) error = cause instanceof Error ? cause.message : "Could not load logs"; }
    finally { if (controller === ctrl) loading = false; }
  }
  onMount(() => () => controller?.abort());
</script>

{#snippet activityTimeline()}
  <div class="timeline-heading">
    <div><h2>{variant === "A" ? "Activity" : scopeName}</h2><p>{events.length} matching events <span class="meta-separator">·</span> {time(bounds.min)} to {time(bounds.max)} UTC</p></div>
    <div class="severity-summary"><button class:active={levels.includes("ERROR")} aria-pressed={levels.includes("ERROR")} onclick={() => toggleLevel("ERROR")}><span class="error-dot"></span>{counts.errors} errors</button><button class:active={levels.includes("WARN")} aria-pressed={levels.includes("WARN")} onclick={() => toggleLevel("WARN")}><span class="warning-dot"></span>{counts.warnings} warnings</button></div>
  </div>
  <div class="pulse-chart" role="group" aria-label="Activity timeline, height represents event volume">
    {#if viewWindow}<div class="viewport-window" style:left={`${viewWindow.left}%`} style:width={`${viewWindow.width}%`} aria-hidden="true"></div>{/if}
    {#if selectedEvent}<div class="event-marker" style:left={`${(Date.parse(selectedEvent.timestamp) - bounds.min) / (bounds.max - bounds.min) * 100}%`} aria-hidden="true"></div>{/if}
    {#each buckets as bucket}
      <button class="pulse-slot" class:in-view={visibleBuckets.has(bucket.index)} class:selected-time={selectedBucket === bucket.index} class:inspecting={hoveredIndex === bucket.index} disabled={!bucket.rows.length}
        aria-label={`${time(bounds.min + bucket.index / bucketCount * (bounds.max - bounds.min))} UTC, ${bucket.rows.length} events, ${bucket.ERROR} errors, ${bucket.WARN} warnings. Jump to logs`}
        onpointerenter={() => hoveredIndex = bucket.index} onpointerleave={() => hoveredIndex = null} onfocus={() => hoveredIndex = bucket.index} onblur={() => hoveredIndex = null} onclick={() => jump(bucket.rows)}>
        <span class="pulse-stem" style:height={`${bucket.rows.length ? Math.max(3,bucket.rows.length / peak * 60) : 2}px`}></span>
        <span class="issue-mark" class:error-mark={bucket.ERROR > 0} class:warning-mark={bucket.ERROR === 0 && bucket.WARN > 0}></span>
      </button>
    {/each}
  </div>
  <div class="axis"><span>{time(bounds.min)}</span><span>{time((bounds.min + bounds.max)/2)}</span><span>{time(bounds.max)}</span></div>
  <div class="timeline-caption">
    <span class="timeline-readout">{#if hoveredBucket}{time(bounds.min + hoveredBucket.index / bucketCount * (bounds.max - bounds.min))} · {hoveredBucket.rows.length} events · {hoveredBucket.ERROR} errors · {hoveredBucket.WARN} warnings{:else}<span class="viewport-key"></span>In view {firstVisible && lastVisible ? `${time(firstVisible.timestamp)} to ${time(lastVisible.timestamp)}` : "none"}{/if}</span>
    <span class="timeline-hint">{selectedEvent ? "Line marks the selected event" : "Click a time to jump"}</span>
  </div>
{/snippet}

<div class="poc" class:focus-layout={variant === "B"}>
  <header class="page-heading">
    <div><div class="eyebrow">Observability</div><h1>Logs</h1><p>{sourceEvents.length} loaded events across {groupNames.length} groups{dataset === "account" ? ` · ${total} retained` : " · demo snapshot"}</p></div>
    <label class="dataset-label">Data <select bind:value={dataset} onchange={loadDataset}><option value="fixture">Demo incident</option><option value="account">Current account</option></select></label>
  </header>
  <div class="overview">
    {#if variant === "A"}
      <div class="scope-toolbar">
        <div class="group-chips" aria-label="Log group filters"><button class:chosen={!selectedGroups.length} onclick={() => setGroups([])}>All groups</button>{#each groupNames.slice(0,6) as name}<button class:chosen={selectedGroups.includes(name)} aria-pressed={selectedGroups.includes(name)} title={name} onclick={() => toggleGroup(name)}>{shortName(name)}</button>{/each}
          {#if groupNames.length > 6}<label>More <select aria-label="Additional log groups" onchange={event => { if (event.currentTarget.value) toggleGroup(event.currentTarget.value); }}><option value="">Choose group</option>{#each groupNames.slice(6) as name}<option value={name}>{name}</option>{/each}</select></label>{/if}
        </div>
        <span class="snapshot-label">Loaded-row metrics</span>
      </div>
      <section class="metrics" aria-label="Activity pulse">{@render activityTimeline()}</section>
    {:else}
      <div class="focus-heading"><div><h2>Find a group</h2><p>Choose a group to focus its logs.</p></div><button class="compare-toggle" aria-expanded={compareGroups} aria-controls="group-comparison" onclick={() => compareGroups = !compareGroups}>{compareGroups ? "Hide comparison" : "Compare groups"}<CaretDownIcon size={12} class={compareGroups ? "rotated" : ""} /></button></div>
      <div class="focus-overview">
        <div class="group-picker" aria-label="Choose a log group"><button class="group-row" class:chosen={!selectedGroups.length} aria-pressed={!selectedGroups.length} onclick={() => setGroups([])}><span><strong>All logs</strong><small>{groupNames.length} groups</small></span><span class="group-count">{candidates.length}</span></button>
          {#each groupStats as group}<button class="group-row" class:chosen={selectedGroups.includes(group.name)} aria-pressed={selectedGroups.includes(group.name)} title={group.name} onclick={() => setGroups([group.name])}><span><strong>{shortName(group.name)}</strong><small>{groupKind(group.name)}{#if group.errors}<span class="group-error"> · {group.errors} errors</span>{/if}</small></span><span class="group-count">{group.count}<ArrowUpRightIcon size={11} /></span></button>{/each}
        </div>
        <section class="metrics focus-metrics" aria-label="Selected group activity">{#if compareGroups}
        <section id="group-comparison" class="comparison" aria-label="Compare group activity"><div class="comparison-heading"><h2>Activity across groups</h2><span>{groupStats.length > 6 ? `Showing ${comparisonGroups.length} of ${groupStats.length} groups, errors first` : "Same time range · click to open that group"}</span></div>
          {#each comparisonGroups as group}<div class="lane"><button class="lane-name" title={group.name} onclick={() => setGroups([group.name])}>{shortName(group.name)}</button><div class="lane-track">{#each group.buckets as bucket}<button class="lane-slot" class:in-view={visibleBuckets.has(bucket.index)} class:has-errors={bucket.errors > 0} class:selected-time={selectedBucket === bucket.index} disabled={!bucket.count} aria-label={`${shortName(group.name)}, ${time(bounds.min + bucket.index / bucketCount * (bounds.max - bounds.min))} UTC, ${bucket.count} events, ${bucket.errors} errors. Open group at this time`} onclick={() => focusBucket(group.name,bucket.index)}><span class="lane-stem" style:height={`${bucket.count ? Math.max(2,bucket.count / comparisonPeak * 18) : 1}px`}></span>{#if bucket.errors}<span class="lane-error" aria-hidden="true"></span>{/if}</button>{/each}</div><span class="lane-count">{group.count}</span></div>{/each}
          <div class="comparison-axis"><span>{time(bounds.min)}</span><span>{time(bounds.max)} UTC</span></div>
        </section>

{:else}{@render activityTimeline()}{/if}</section>
      </div>

    {/if}
  </div>
  <div class="toolbar">
    <label class="search"><MagnifyingGlassIcon size={14} /><input aria-label="Search log messages" bind:value={query} placeholder="Search this snapshot…" /></label>
    <div class="level-filters" aria-label="Log severity filters">{#each ["ERROR","WARN","INFO","DEBUG"] as level}<button class:chosen={levels.includes(level)} aria-pressed={levels.includes(level)} onclick={() => toggleLevel(level)}>{level === "ERROR" ? "Errors" : level === "WARN" ? "Warnings" : level === "INFO" ? "Info" : "Debug"}</button>{/each}</div>
    <label class="order-label"><select aria-label="Log order" bind:value={order}><option value="desc">Newest first</option><option value="asc">Oldest first</option></select></label><button class="latest" onclick={() => stream?.jumpToEdge()}>Latest<ArrowUpRightIcon size={12} /></button>
  </div>
  <div class="stream-meta"><span>{scopeName}<span class="meta-separator">·</span>{events.length} matching events{#if levels.length || query || selectedGroups.length}<button class="reset" onclick={() => { levels = []; query = ""; setGroups([]); }}>Clear filters<XIcon size={10} /></button>{/if}</span><span>UTC · snapshot</span></div>
  {#if loading}<p class="notice" role="status">Loading the latest 1,000 events…</p>{/if}
  {#if error}<p class="notice" role="alert">{error}</p>{/if}
  <div class="reader">
    <div class="stream-host">{#if !events.length && !loading}<p class="notice">No matching logs. Adjust the scope or clear filters.</p>{/if}<LogStream bind:this={stream} {events} {keys} {selectedKey} {order} timeZone="UTC" showGroup={selectedGroups.length !== 1} showStream={false} highlightPattern={query} onSelect={select} onViewportChange={(range) => viewport = range} /></div>
    <aside class="inspector" class:open={!!selectedEvent} aria-label="Selected log detail">
      {#if selectedEvent}<div class="detail-head"><strong data-level={selectedEvent.level}>{selectedEvent.level}</strong><button aria-label="Close log detail" onclick={() => { selectedEvent = null; selectedKey = null; }}><XIcon size={14} /></button></div><p class="detail-time">{selectedEvent.timestamp}</p><dl><dt>Group</dt><dd>{groupFor(selectedEvent)}</dd><dt>Stream</dt><dd>{selectedEvent.streamName}</dd><dt>Source</dt><dd>{selectedEvent.source ?? "Unknown"}</dd><dt>Message</dt><dd class="message">{selectedEvent.message}</dd></dl>{/if}
    </aside>
  </div>
  <footer><span>Rows {events.length ? viewport.first + 1 : 0}–{events.length ? Math.min(events.length,viewport.last + 1) : 0} of {events.length}</span><span>Height = volume<span class="meta-separator">·</span>red ticks = errors<span class="meta-separator">·</span>amber dots = warnings</span></footer>
</div>
<PrototypeSwitcher {variant} />

<style>
  .poc { display:flex; flex-direction:column; min-height:0; height:100%; color:var(--text-primary); font-size:12px; padding-bottom:52px; }
  .page-heading { display:flex; justify-content:space-between; align-items:center; gap:14px; padding:2px 6px 24px; flex-shrink:0; }
  h1 { font-size:22px; font-weight:600; letter-spacing:-.02em; margin:2px 0 3px; }
  h2 { font-size:13px; font-weight:600; letter-spacing:-.01em; margin:0; }
  p { font-size:11.5px; color:var(--text-secondary); margin:3px 0 0; line-height:1.5; }
  .eyebrow { font-size:11px; color:var(--text-tertiary); }
  label { display:flex; align-items:center; gap:8px; color:var(--text-secondary); }
  button,select,input { font:inherit; color:inherit; }
  button { cursor:pointer; border:0; background:transparent; }
  select { background:var(--bg-stage); border:1px solid var(--border-subtle); border-radius:8px; padding:6px 9px; max-width:100%; }
  button:focus-visible,input:focus-visible,select:focus-visible { outline:2px solid var(--border-focus); outline-offset:2px; }
  .dataset-label { font-size:11px; }
  .overview { flex-shrink:0; padding:0 6px 14px; }
  .scope-toolbar { display:flex; justify-content:space-between; gap:12px; align-items:center; margin-bottom:22px; }
  .group-chips { display:flex; align-items:center; flex-wrap:wrap; gap:5px; }
  .group-chips button { padding:5px 10px; border-radius:8px; color:var(--text-secondary); border:1px solid var(--border-subtle); min-height:28px; }
  .group-chips button.chosen { background:var(--bg-element); color:var(--text-primary); border-color:transparent; }
  .group-chips button:hover { background:var(--bg-element-hover); }
  .snapshot-label { color:var(--text-secondary); font-size:11px; white-space:nowrap; }
  .timeline-heading { display:flex; justify-content:space-between; gap:12px; align-items:start; margin-bottom:10px; }
  .severity-summary { display:flex; gap:12px; flex-wrap:wrap; }
  .severity-summary button { display:flex; align-items:center; gap:5px; color:var(--text-secondary); font-size:11px; padding:3px 0; border-bottom:1px solid transparent; }
  .severity-summary button.active { border-color:currentColor; color:var(--text-primary); }
  .error-dot { width:3px; height:6px; border-radius:2px; background:var(--accent-red); }
  .warning-dot { width:4px; height:4px; border-radius:50%; background:var(--accent-amber); }
  .meta-separator { margin:0 7px; opacity:.5; }
  .pulse-chart { position:relative; display:flex; width:100%; height:80px; align-items:end; isolation:isolate; }
  .pulse-slot { flex:1; position:relative; display:flex; justify-content:center; align-items:end; height:100%; padding:0 0 12px; min-width:0; border-radius:5px; }
  .pulse-slot:disabled { cursor:default; }
  .pulse-stem { width:4px; border-radius:3px; background:color-mix(in srgb,var(--accent-green) 30%,var(--bg-stage)); pointer-events:none; transition:background 120ms ease; }
  .pulse-slot.in-view .pulse-stem { background:color-mix(in srgb,var(--accent-green) 65%,var(--bg-stage)); }
  .pulse-slot.inspecting { background:var(--bg-element-hover); }
  .pulse-slot.inspecting .pulse-stem { background:var(--accent-green); }
  .issue-mark { position:absolute; bottom:3px; height:4px; width:3px; border-radius:2px; pointer-events:none; }
  .issue-mark.error-mark { height:6px; background:var(--accent-red); }
  .issue-mark.warning-mark { width:4px; border-radius:50%; background:var(--accent-amber); }
  .viewport-window { position:absolute; top:0; bottom:0; border-radius:5px; background:color-mix(in srgb,var(--bg-element) 45%,transparent); z-index:-1; pointer-events:none; }
  .event-marker { position:absolute; top:3px; bottom:1px; width:1px; background:var(--text-primary); z-index:2; pointer-events:none; }
  .axis { display:flex; justify-content:space-between; margin:5px 0 10px; font-family:var(--font-mono); font-size:10px; color:var(--text-secondary); }
  .timeline-caption { display:flex; justify-content:space-between; align-items:center; gap:10px; min-height:18px; font-size:10.5px; color:var(--text-secondary); }
  .timeline-readout { font-family:var(--font-mono); font-variant-numeric:tabular-nums; }
  .viewport-key { display:inline-block; width:10px; height:7px; margin-right:6px; border-radius:2px; background:var(--bg-element); }
  .focus-heading { display:flex; justify-content:space-between; align-items:start; margin-bottom:16px; gap:12px; }
  .compare-toggle { display:flex; align-items:center; gap:5px; font-size:11px; color:var(--text-secondary); padding:3px 0; }
  .compare-toggle:hover { color:var(--text-primary); }
  .compare-toggle :global(.rotated) { transform:rotate(180deg); }
  .focus-overview { display:grid; grid-template-columns:minmax(170px,240px) minmax(0,1fr); gap:36px; align-items:start; }
  .group-picker { max-height:210px; overflow:auto; padding:0 2px; }
  .group-row { display:flex; width:100%; align-items:center; justify-content:space-between; gap:10px; padding:4px 8px; border-radius:6px; min-height:39px; text-align:left; color:var(--text-secondary); }
  .group-row + .group-row { margin-top:2px; }
  .group-row.chosen { background:var(--bg-element-hover); color:var(--text-primary); box-shadow:inset 2px 0 var(--text-primary); }
  .group-row:hover { background:var(--bg-element-hover); }
  .group-row>span:first-child { min-width:0; }
  .group-row strong { display:block; font-size:12px; font-weight:500; line-height:16px; overflow:hidden; white-space:nowrap; text-overflow:ellipsis; }
  .group-row small { display:flex; gap:4px; font-size:10.5px; line-height:13px; margin-top:1px; color:var(--text-secondary); }
  .group-error { color:var(--accent-red); }
  .group-count { display:flex; align-items:center; gap:7px; font-size:11px; font-family:var(--font-mono); flex-shrink:0; }
  .group-count :global(svg) { opacity:0; }.group-row:hover .group-count :global(svg),.group-row:focus-visible .group-count :global(svg) { opacity:1; }
  .focus-metrics { padding-top:6px; }
  .comparison { padding-top:0; }
  .comparison-heading { display:flex; justify-content:space-between; align-items:center; gap:12px; margin-bottom:8px; }.comparison-heading span { font-size:11px; color:var(--text-secondary); }
  .lane { display:flex; align-items:center; gap:12px; min-height:26px; }
  .lane-name { width:125px; flex-shrink:0; padding:2px 0; font-size:11px; color:var(--text-secondary); text-align:left; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }.lane-name:hover { color:var(--text-primary); }
  .lane-track { display:flex; flex:1; min-width:0; height:24px; }.lane-slot { position:relative; flex:1; min-width:0; height:24px; display:flex; align-items:end; justify-content:center; padding:0 0 3px; border-radius:3px; }.lane-slot.in-view { background:var(--bg-element-hover); }.lane-stem { width:3px; border-radius:2px; background:color-mix(in srgb,var(--text-secondary) 35%,var(--bg-stage)); }.lane-slot.has-errors .lane-stem { background:color-mix(in srgb,var(--accent-red) 65%,var(--bg-stage)); }.lane-error { position:absolute; bottom:0; width:3px; height:2px; background:var(--accent-red); }.lane-slot.selected-time::after { content:""; position:absolute; left:50%; top:0; bottom:0; width:1px; background:var(--text-primary); pointer-events:none; }.lane-slot:hover { background:var(--bg-element-hover); }.lane-slot:disabled { cursor:default; }.lane-count { width:30px; text-align:right; font-size:10px; color:var(--text-secondary); font-family:var(--font-mono); }.comparison-axis { display:flex; justify-content:space-between; margin:6px 42px 0 137px; font-family:var(--font-mono); font-size:10px; color:var(--text-secondary); }
  .toolbar { display:flex; gap:12px; align-items:center; padding:12px 6px; border-top:1px solid var(--border-subtle); flex-wrap:wrap; }
  .search { flex:1; min-width:180px; height:34px; padding:0 10px; background:var(--bg-element); border:1px solid var(--border-subtle); border-radius:8px; color:var(--text-secondary); }.search input { min-width:0; width:100%; border:0; outline:0; background:transparent; font-size:12px; }.search:focus-within { border-color:var(--border-focus); }.search input:focus-visible { outline:0; }
  .level-filters { display:flex; gap:2px; }.level-filters button { min-height:28px; padding:3px 7px; border-radius:6px; font-size:11px; color:var(--text-secondary); }.level-filters button.chosen { color:var(--text-primary); background:var(--bg-element); }.level-filters button:hover { background:var(--bg-element-hover); }.latest { display:flex; align-items:center; gap:4px; color:var(--text-secondary); padding:5px 0; font-size:11px; }.order-label select { border:0; padding:4px 0; color:var(--text-secondary); font-size:11px; }
  .stream-meta { display:flex; justify-content:space-between; gap:12px; padding:8px 10px; color:var(--text-secondary); font-size:11px; }.stream-meta>span:first-child { display:flex; align-items:center; gap:2px; flex-wrap:wrap; }.reset { display:flex; align-items:center; gap:4px; margin-left:8px; padding:0; color:var(--text-secondary); font-size:10.5px; }.reset:hover { color:var(--text-primary); }
  .reader { flex:1; display:flex; min-height:100px; overflow:hidden; border-top:1px solid var(--border-subtle); }.stream-host { flex:1; min-width:0; min-height:0; position:relative; }.inspector { width:0; overflow:auto; flex-shrink:0; }.inspector.open { width:32%; border-left:1px solid var(--border-subtle); padding:14px; }.detail-head { display:flex; align-items:center; justify-content:space-between; }.detail-head>button { padding:4px; border-radius:6px; }.detail-head>button:hover { background:var(--bg-element-hover); }.detail-head [data-level="ERROR"] { color:var(--accent-red); }.detail-head [data-level="WARN"] { color:var(--accent-amber); }.detail-time { font-family:var(--font-mono); font-size:10px; margin:12px 0; overflow-wrap:anywhere; } dl { margin:0; } dt { color:var(--text-secondary); font-size:11px; margin:18px 0 4px; } dd { margin:0; overflow-wrap:anywhere; }.message { font-family:var(--font-mono); line-height:1.7; } footer { display:flex; justify-content:space-between; gap:12px; padding:9px 10px; border-top:1px solid var(--border-subtle); font-size:10px; color:var(--text-secondary); }.notice { padding:14px; }
  @media(max-width:1000px) { .snapshot-label { display:none; }.focus-overview { gap:20px; grid-template-columns:170px minmax(0,1fr); }.timeline-heading { flex-wrap:wrap; gap:6px; }.severity-summary { gap:10px; }.timeline-hint { display:none; } }
  @media(max-width:700px) { .page-heading { padding-bottom:16px; }.scope-toolbar { margin-bottom:14px; }.focus-overview { grid-template-columns:1fr; gap:16px; }.group-picker { max-height:115px; display:flex; gap:4px; flex-wrap:wrap; }.group-row { width:auto; flex:1; min-width:110px; }.focus-heading p { display:none; }.pulse-chart { height:72px; }.timeline-caption { font-size:10px; }.overview { padding-bottom:10px; }.level-filters { gap:0; }.level-filters button { padding:3px 5px; }.inspector.open { width:45%; padding:8px; }footer>span:last-child { display:none; }.lane-name { width:80px; }.comparison-axis { margin-left:92px; } }
  @media(prefers-reduced-motion:reduce) { .pulse-stem { transition:none; } }
</style>
