<script lang="ts">
  import {
    ScrollIcon, MagnifyingGlassIcon, FunnelIcon, ArrowLeftIcon, ArrowsClockwiseIcon,
    XIcon, TrashIcon, SortAscendingIcon, SortDescendingIcon, ClipboardTextIcon,
    ArrowUpRightIcon, CaretRightIcon, CheckIcon, PlusIcon, PushPinIcon, RowsIcon,
  } from "phosphor-svelte";
  import { fly } from "svelte/transition";
  import { tick, untrack, type Component } from "svelte";
  import { Skeleton } from "#lib/components/ui/skeleton";
  import EmptyState from "#lib/components/common/empty-state.svelte";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import SectionHeader from "./section-header.svelte";
  import LogStream, { keyEvents } from "#lib/components/logs/log-stream.svelte";
  import LogActivity from "#lib/components/logs/log-activity.svelte";
  import LogSelectionPrompt from "#lib/components/logs/log-selection-prompt.svelte";
  import LogSummary from "#lib/components/logs/log-summary.svelte";
  import {
    fetchLogGroups, fetchLogEvents, fetchAllLogEvents, scanLogs, clearLogGroup,
    fetchTraceForLog, type FetchLogEventsParams, type LogScanResult,
  } from "#lib/api";
  import { highlightJSON, highlightSearchText, formatFilterTerm, splitFilterTerms } from "#lib/json-format";
  import {
    parseSpringBootLog, looksLikeJSON, isComplexMessage, computeFormattedMessage,
    tryFormatInlineJSON, highlightFormatted, formatLogMessage,
  } from "#lib/log-format";
  import { spanColor, spanKindLabel, formatMs, buildWaterfall, formatSpanDuration, orderSpans, traceTitle } from "#lib/trace-utils";
  import type { LogGroupSummary, LogEvent, RequestTrace } from "#lib/types";
  import {
    nextPinnedIndex, pinContextRows, pinEventKey, pinEventSnapshot, pinnedLogId,
    pinnedLogRow, pinsForView, readPinnedLogs, savePinnedLogs, type PinnedLog,
  } from "#lib/pinned-logs";
  import { getAccountSettings, getUISettings } from "#lib/state.svelte";
  import { logLocationWithFilters, type LogSortOrder } from "#lib/navigation-history";

  let {
    initialGroup = "", initialTimestamp = "", initialLevels = [], initialPattern = "",
    initialStream = "", initialOrder = "desc", sidebarCollapsed = false, onToggleSidebar = () => {},
  }: {
    initialGroup?: string; initialTimestamp?: string; initialLevels?: string[];
    initialPattern?: string; initialStream?: string; initialOrder?: LogSortOrder;
    sidebarCollapsed?: boolean; onToggleSidebar?: () => void;
  } = $props();

  const LIVE_POLL_MS = 2000;
  const LIVE_BUFFER = 5000;
  const EVENTS_LIMIT = 200;
  const ALL_GROUP = "__all__";
  const LEVELS = ["ERROR", "WARN", "INFO", "DEBUG"] as const;
  const SERVICE_ORDER = ["services", "lambda", "api", "system", "apigatewayv2", "sns", "sqs", "secretsmanager", "other"] as const;
  const SERVICE_LABELS: Record<string, string> = {
    all: "All", services: "Services", lambda: "Lambda", api: "API", system: "System",
    apigatewayv2: "API Gateway", sns: "SNS", sqs: "SQS", secretsmanager: "Secrets",
  };
  const accountId = getAccountSettings().activeAccountId;
  const uiSettings = getUISettings();

  // State
  let groups = $state<LogGroupSummary[]>([]);
  let groupsLoading = $state(true);
  let groupsError = $state("");
  let selectedGroup = $state("");
  let checkedGroups = $state<string[]>([]);
  let events = $state<LogEvent[]>([]);
  let eventsTotal = $state(0);
  let eventsLoading = $state(false);
  let eventsError = $state("");
  let pinnedLogs = $state<PinnedLog[]>([]);
  let pinError = $state("");
  let pinsOnly = $state(false);
  let contextSelection = $state<{ index: number; key: string; pinId: string } | null>(null);
  let pendingPin: PinnedLog | null = null;

  let filterLevels = $state<string[]>([]);
  let filterPattern = $state("");
  let filterStream = $state("");
  let eventsCursor = $state<string | null>(null);
  let nextCursor = $state<string | null>(null);
  let prevCursors = $state<string[]>([]);
  let showFilters = $state(false);
  let autoRefresh = $state(false);
  let groupSearch = $state("");
  let serviceFilter = $state("all");
  let sortOrder = $state<LogSortOrder>("desc");

  let summaryMode = $state(false);
  let summaryReload = $state(0);
  let summaryLoading = $state(false);
  let appliedPattern = $state("");

  let scanResult = $state<LogScanResult | null>(null);
  let scanning = $state(false);
  let scanAbortController: AbortController | null = null;
  let groupSearchTimer: ReturnType<typeof setTimeout> | null = null;

  let selectedEvent = $state<LogEvent | null>(null);
  let selectedKey = $state<string | null>(null);
  let logTrace = $state<RequestTrace | null>(null);
  let logTraceLoading = $state(false);
  let clearing = $state(false);
  let copyingStream = $state(false);
  let highlightTimestamp = $state("");
  let stream = $state<ReturnType<typeof LogStream> | null>(null);
  let streamViewport = $state({ first: 0, last: 0 });
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let groupListEl = $state<HTMLElement | null>(null);
  let groupHover = $state<{ top: number; height: number } | null>(null);
  let splitEl = $state<HTMLDivElement | null>(null);
  let splitPct = $state(62);
  let draggingSplit = $state(false);

  const clampSplit = (pct: number) => Math.max(35, Math.min(75, pct));
  function onSplitDown(e: PointerEvent) {
    if (e.button !== 0) return;
    draggingSplit = true;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    e.preventDefault();
  }
  function onSplitMove(e: PointerEvent) {
    if (!draggingSplit || !splitEl) return;
    const rect = splitEl.getBoundingClientRect();
    if (rect.width > 0) splitPct = clampSplit(((e.clientX - rect.left) / rect.width) * 100);
  }
  function onSplitUp(e: PointerEvent) {
    if (!draggingSplit) return;
    draggingSplit = false;
    (e.currentTarget as HTMLElement).releasePointerCapture?.(e.pointerId);
  }
  function onSplitKey(e: KeyboardEvent) {
    if (e.key === "ArrowLeft") { e.preventDefault(); splitPct = clampSplit(splitPct - 3); }
    else if (e.key === "ArrowRight") { e.preventDefault(); splitPct = clampSplit(splitPct + 3); }
  }

  const selectedGroupList = $derived(
    selectedGroup.includes(",") ? selectedGroup.split(",").filter(Boolean)
      : selectedGroup && selectedGroup !== ALL_GROUP ? [selectedGroup] : [],
  );
  const isAllGroup = $derived(selectedGroup === ALL_GROUP);
  const isMultiGroup = $derived(selectedGroupList.length > 1);
  const selectedEventCount = $derived.by(() => {
    const set = new Set(checkedGroups);
    return groups.filter((g) => set.has(g.name)).reduce((sum, g) => sum + g.eventCount, 0);
  });
  const scanMatchMap = $derived(new Map((scanResult?.groups ?? []).map((g) => [g.groupName, g.matchCount])));
  const keys = $derived.by(() => {
    const res = keyEvents(events);
    if (contextSelection && contextSelection.index < res.length) res[contextSelection.index] = contextSelection.key;
    return res;
  });
  const isLive = $derived(autoRefresh && !eventsCursor && !pinsOnly);

  function groupForEvent(ev: LogEvent): string {
    if (!isAllGroup && !isMultiGroup) return selectedGroup;
    return [...groups.map((g) => g.name), ...selectedGroupList]
      .filter((n) => ev.streamName.startsWith(`${n}/`))
      .sort((a, b) => b.length - a.length)[0] ?? "";
  }
  function pinIdFor(ev: LogEvent, key: string): string {
    const g = groupForEvent(ev);
    return g ? pinnedLogId(g, pinEventKey(g, ev, key), accountId) : "";
  }

  // Lifecycle & effects
  $effect(() => { void loadGroups(); });
  $effect(() => { pinnedLogs = readPinnedLogs(accountId); });

  $effect(() => {
    const query = groupSearch.trim();
    if (!query) {
      scanAbortController?.abort();
      scanAbortController = null;
      scanResult = null;
      scanning = false;
      return;
    }
    if (groupSearchTimer) clearTimeout(groupSearchTimer);
    groupSearchTimer = setTimeout(async () => {
      scanAbortController?.abort();
      const ac = new AbortController();
      scanAbortController = ac;
      scanning = true;
      try { scanResult = await scanLogs({ pattern: query }, ac.signal); }
      catch { /* aborted or ignored */ }
      finally { if (scanAbortController === ac) scanning = false; }
    }, 200);
  });

  $effect(() => {
    if (initialGroup) {
      selectedGroup = initialGroup;
      checkedGroups = initialGroup.includes(",") ? initialGroup.split(",").filter(Boolean)
        : initialGroup === ALL_GROUP ? [] : [initialGroup];
      eventsCursor = null;
      prevCursors = [];
    } else {
      selectedGroup = "";
      checkedGroups = [];
    }
  });
  $effect(() => { if (initialTimestamp) highlightTimestamp = initialTimestamp; });
  $effect(() => {
    filterLevels = initialLevels;
    filterPattern = initialPattern;
    filterStream = initialStream;
    sortOrder = initialOrder;
    if (initialStream) showFilters = true;
  });
  $effect(() => {
    if (selectedGroup) untrack(() => {
      const pin = pendingPin;
      pendingPin = null;
      if (pin) void loadPinContext(pin); else void loadEvents();
    });
  });
  $effect(() => {
    if (!isLive || !selectedGroup) return;
    const handle = setInterval(() => void loadEvents({ merge: true }), LIVE_POLL_MS);
    return () => clearInterval(handle);
  });

  const highlightKey = $derived.by(() => {
    if (!highlightTimestamp) return null;
    const idx = events.findIndex((e) => e.timestamp === highlightTimestamp);
    return idx >= 0 ? keys[idx] : null;
  });
  const pinnedIds = $derived(new Set(pinnedLogs.map((p) => p.id)));
  const scopedPins = $derived(pinsForView(pinnedLogs, isAllGroup ? null : selectedGroupList, sortOrder));
  const pinRows = $derived(scopedPins.map((p) => pinnedLogRow(p, isAllGroup || isMultiGroup)));
  const displayEvents = $derived(pinsOnly ? pinRows.map((r) => r.event) : events);
  const displayKeys = $derived(pinsOnly ? pinRows.map((r) => r.key) : keys);
  const pinnedKeys = $derived(new Set(displayKeys.filter((k, i) => {
    const id = pinIdFor(displayEvents[i], k);
    return !!id && pinnedIds.has(id);
  })));
  const selectedIsPinned = $derived(!!selectedEvent && !!selectedKey && pinnedIds.has(pinIdFor(selectedEvent, selectedKey)));

  let handledHighlight = "";
  $effect(() => {
    const key = highlightKey;
    const s = stream;
    if (!key || !s || handledHighlight === highlightTimestamp) return;
    const idx = keys.indexOf(key);
    if (idx < 0) return;
    handledHighlight = highlightTimestamp;
    requestAnimationFrame(() => s.scrollToIndex(idx));
    selectedEvent = events[idx];
    selectedKey = key;
  });

  $effect(() => {
    const ev = selectedEvent;
    if (!ev) { logTrace = null; logTraceLoading = false; return; }
    const evGroup = isMultiGroup
      ? (selectedGroupList.find((g) => ev.streamName.startsWith(g + "/") || ev.streamName === g) ?? selectedGroup)
      : selectedGroup;
    const fnName = evGroup?.startsWith("/aws/lambda/") ? evGroup.slice("/aws/lambda/".length) : null;
    if (!ev.traceId && !fnName) { logTrace = null; logTraceLoading = false; return; }
    const ctrl = new AbortController();
    logTraceLoading = true;
    fetchTraceForLog(ev.traceId ? { traceId: ev.traceId, signal: ctrl.signal } : { functionName: fnName!, timestamp: ev.timestamp, signal: ctrl.signal })
      .then((t) => (logTrace = t)).catch(() => (logTrace = null)).finally(() => (logTraceLoading = false));
    return () => ctrl.abort();
  });

  // Data fetching
  async function loadGroups() {
    groupsLoading = true; groupsError = "";
    try { groups = await fetchLogGroups(); }
    catch (err) { groupsError = err instanceof Error ? err.message : "Failed to load log groups"; }
    finally { groupsLoading = false; }
  }

  let eventsController: AbortController | null = null;
  function fetchScopeEvents(group: string, selectedGroups: string[], params: FetchLogEventsParams, signal?: AbortSignal) {
    if (group === ALL_GROUP) return fetchAllLogEvents(params, signal);
    if (selectedGroups.length > 1) return fetchAllLogEvents({ ...params, groups: selectedGroups }, signal);
    return fetchLogEvents(group, params, signal);
  }

  async function loadEvents(opts: { merge?: boolean } = {}) {
    if (!selectedGroup || (opts.merge && eventsController)) return;
    if (!opts.merge) appliedPattern = filterPattern;
    contextSelection = null;
    eventsController?.abort();
    const ctrl = new AbortController();
    eventsController = ctrl;
    if (!opts.merge) eventsLoading = true;
    eventsError = "";
    try {
      const params: FetchLogEventsParams = { limit: EVENTS_LIMIT, order: opts.merge ? "desc" : sortOrder };
      if (eventsCursor && !opts.merge) params.cursor = eventsCursor;
      if (filterLevels.length) params.level = filterLevels.join(",");
      if (filterPattern) params.pattern = filterPattern;
      if (filterStream) params.stream = filterStream;

      const result = await fetchScopeEvents(selectedGroup, selectedGroupList, params, ctrl.signal);
      if (ctrl.signal.aborted) return;
      let fetched = result.events ?? [];
      if (isMultiGroup) fetched = fetched.filter((e) => selectedGroupList.some((g) => e.streamName.startsWith(g + "/") || e.streamName === g));
      eventsTotal = result.total ?? 0;
      if (opts.merge) events = mergeEvents(events, fetched);
      else { events = fetched; nextCursor = result.nextCursor || null; }
    } catch (err) {
      if (!ctrl.signal.aborted) eventsError = err instanceof Error ? err.message : "Failed to load log events";
    } finally {
      if (eventsController === ctrl) { eventsController = null; eventsLoading = false; }
    }
  }

  async function loadPinContext(pin: PinnedLog) {
    const group = selectedGroup;
    if (!group) return;
    const selectedGroups = [...selectedGroupList];
    const showGroup = group === ALL_GROUP || selectedGroups.length > 1;
    eventsController?.abort();
    const ctrl = new AbortController();
    eventsController = ctrl;
    eventsLoading = true; eventsError = ""; pinError = "";
    autoRefresh = false; pinsOnly = false; filterLevels = []; filterPattern = ""; filterStream = "";
    showFilters = false; highlightTimestamp = "";
    resetPaging();
    events = []; eventsTotal = 0;
    const groupParam = selectedGroups.length > 1 ? "groups" : "group";
    history.replaceState(history.state, "", filteredLogLocation(`#logs?${groupParam}=${encodeURIComponent(group)}`));

    const fetchSide = (order: LogSortOrder) =>
      fetchScopeEvents(group, selectedGroups, { limit: Math.max(1, Math.floor(EVENTS_LIMIT / 2)), order, cursor: pin.event.timestamp }, ctrl.signal);
    try {
      const [older, newer] = await Promise.all([fetchSide("desc"), fetchSide("asc")]);
      if (ctrl.signal.aborted || selectedGroup !== group) return;
      const context = pinContextRows(pin, older.events ?? [], newer.events ?? [], showGroup, sortOrder);
      events = context.events;
      eventsTotal = Math.max(older.total ?? 0, newer.total ?? 0, events.length);
      contextSelection = { index: context.selectedIndex, key: context.selectedKey, pinId: pin.id };
      selectedEvent = events[context.selectedIndex];
      selectedKey = context.selectedKey;
      await tick();
      if (!ctrl.signal.aborted) stream?.scrollToIndex(context.selectedIndex);
    } catch (err) {
      if (!ctrl.signal.aborted) eventsError = err instanceof Error ? err.message : "Failed to load logs around pin";
    } finally {
      if (eventsController === ctrl) { eventsController = null; eventsLoading = false; }
    }
  }

  function mergeEvents(current: LogEvent[], fetched: LogEvent[]): LogEvent[] {
    if (fetched.length === 0) return current;
    const known = new Set(keyEvents(current));
    const fetchedKeys = keyEvents(fetched);
    const fresh = fetched.filter((_, i) => !known.has(fetchedKeys[i]));
    if (fresh.length === 0) return current;
    const merged = sortOrder === "desc" ? [...fresh, ...current] : [...current, ...fresh];
    const dir = sortOrder === "desc" ? -1 : 1;
    merged.sort((a, b) => dir * (Date.parse(a.timestamp) - Date.parse(b.timestamp)));
    return merged.length > LIVE_BUFFER ? (sortOrder === "desc" ? merged.slice(0, LIVE_BUFFER) : merged.slice(-LIVE_BUFFER)) : merged;
  }

  // Helpers & actions
  const closeDetail = () => { selectedEvent = null; selectedKey = null; };
  const resetPaging = () => { eventsCursor = null; prevCursors = []; nextCursor = null; contextSelection = null; closeDetail(); };
  const filteredLogLocation = (hash: string) => logLocationWithFilters(hash, { levels: filterLevels, pattern: filterPattern, stream: filterStream, order: sortOrder });
  const syncLogLocation = () => history.replaceState(history.state, "", filteredLogLocation(window.location.hash));
  const toggleGroup = (name: string) => { checkedGroups = checkedGroups.includes(name) ? checkedGroups.filter((n) => n !== name) : [...checkedGroups, name]; };

  function selectGroup(name: string, pat?: string) {
    selectedGroup = name; pinsOnly = false;
    checkedGroups = name && name !== ALL_GROUP ? [name] : [];
    if (pat) filterPattern = pat;
    resetPaging(); highlightTimestamp = "";
    window.location.hash = filteredLogLocation(`#logs?group=${encodeURIComponent(name)}`);
  }

  function handleGroupClick(e: MouseEvent, group: LogGroupSummary) {
    if ((e.target as HTMLElement)?.closest(".rc-checkbox")) { e.preventDefault(); toggleGroup(group.name); return; }
    selectGroup(group.name, groupSearch.trim());
  }

  function viewSelectedGroups() {
    if (checkedGroups.length === 0) return;
    if (checkedGroups.length === 1) { selectGroup(checkedGroups[0], groupSearch.trim()); return; }
    selectedGroup = checkedGroups.join(",");
    if (groupSearch.trim()) filterPattern = groupSearch.trim();
    resetPaging(); highlightTimestamp = "";
    window.location.hash = filteredLogLocation(`#logs?groups=${encodeURIComponent(selectedGroup)}`);
    void loadEvents();
  }

  function removeGroupFromSelection(name: string) {
    const updated = selectedGroupList.filter((g) => g !== name);
    checkedGroups = checkedGroups.filter((g) => g !== name);
    if (updated.length === 0) { selectedGroup = ""; window.location.hash = "logs"; }
    else if (updated.length === 1) selectGroup(updated[0]);
    else {
      selectedGroup = updated.join(",");
      resetPaging(); highlightTimestamp = "";
      window.location.hash = filteredLogLocation(`#logs?groups=${encodeURIComponent(selectedGroup)}`);
      void loadEvents();
    }
  }

  function handleListKeyDown(e: KeyboardEvent) {
    if (selectedGroup) return;
    const tag = (e.target as HTMLElement)?.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || checkedGroups.length === 0) return;
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); checkedGroups = []; }
    else if (e.key === "Enter") { e.preventDefault(); e.stopPropagation(); viewSelectedGroups(); }
  }

  function toggleSummary() {
    summaryMode = !summaryMode;
    if (summaryMode) { pinsOnly = false; autoRefresh = false; closeDetail(); }
  }

  function backToGroups() {
    selectedGroup = ""; pinsOnly = false; summaryMode = false; checkedGroups = [];
    events = []; eventsTotal = 0; resetPaging(); autoRefresh = false; highlightTimestamp = "";
    window.location.hash = "logs";
    void loadGroups();
  }

  function applyFilters() { resetPaging(); syncLogLocation(); void loadEvents(); }
  function clearFilters() { filterLevels = []; filterPattern = ""; filterStream = ""; applyFilters(); }
  function setLevel(level: string) { filterLevels = filterLevels.includes(level) ? filterLevels.filter((l) => l !== level) : [...filterLevels, level]; applyFilters(); }
  function handleFilterBySelection(text: string) { filterPattern = text; applyFilters(); searchInputEl?.focus(); }
  function handleAddToFilter(text: string) {
    const formatted = formatFilterTerm(text);
    if (!formatted) return;
    const cur = filterPattern.trim();
    if (!cur) filterPattern = formatted;
    else if (!splitFilterTerms(cur).some((t) => t.toLowerCase() === formatted.toLowerCase())) filterPattern = `${cur} ${formatted}`;
    applyFilters();
    searchInputEl?.focus();
  }

  let patternTimer: ReturnType<typeof setTimeout> | null = null;
  function onPatternInput() {
    syncLogLocation();
    if (patternTimer) clearTimeout(patternTimer);
    patternTimer = setTimeout(applyFilters, 280);
  }

  async function toggleSort() {
    sortOrder = sortOrder === "desc" ? "asc" : "desc";
    if (contextSelection && !pinsOnly) {
      const index = events.length - 1 - contextSelection.index;
      events = [...events].reverse();
      contextSelection = { ...contextSelection, index };
      syncLogLocation();
      await tick();
      stream?.scrollToIndex(index);
      return;
    }
    if (pinsOnly) {
      await tick();
      const index = displayKeys.indexOf(selectedKey ?? "");
      if (index >= 0) stream?.scrollToIndex(index);
      return;
    }
    applyFilters();
  }

  async function handleClearLogs() {
    if (!selectedGroup || isAllGroup) return;
    clearing = true;
    try { await clearLogGroup(selectedGroup); events = []; eventsTotal = 0; resetPaging(); void loadGroups(); }
    catch (err) { eventsError = err instanceof Error ? err.message : "Failed to clear logs"; }
    finally { clearing = false; }
  }

  async function handleCopyStream() {
    if (!filterStream || !selectedGroup) return;
    copyingStream = true;
    try {
      const result = await fetchScopeEvents(selectedGroup, selectedGroupList, { limit: 10000, stream: filterStream, order: sortOrder });
      await navigator.clipboard.writeText((result.events ?? []).map((e) => `${new Date(e.timestamp).toISOString()} [${e.level}] ${e.message}`).join("\n"));
      setTimeout(() => (copyingStream = false), 2000);
    } catch { copyingStream = false; }
  }

  function nextPage() { if (!nextCursor) return; prevCursors = [...prevCursors, eventsCursor || ""]; eventsCursor = nextCursor; closeDetail(); void loadEvents(); }
  function prevPage() { eventsCursor = prevCursors.length > 0 ? prevCursors.at(-1) || null : null; prevCursors = prevCursors.slice(0, -1); closeDetail(); void loadEvents(); }

  function persistPins(next: PinnedLog[], onSuccess?: () => void) {
    try { savePinnedLogs(next, accountId); pinnedLogs = next; pinError = ""; onSuccess?.(); }
    catch { pinError = "Could not save pinned logs in this browser"; }
  }

  function togglePin(event: LogEvent, key: string) {
    const group = groupForEvent(event);
    if (!group) { pinError = "Could not identify this event's log group"; return; }
    const id = pinnedLogId(group, pinEventKey(group, event, key), accountId);
    const next = pinnedIds.has(id)
      ? pinnedLogs.filter((p) => p.id !== id)
      : [{ accountId, id, group, event: pinEventSnapshot(group, event) }, ...pinnedLogs];
    persistPins(next, () => {
      if (pinsOnly && selectedEvent && selectedKey && pinIdFor(selectedEvent, selectedKey) === id) closeDetail();
    });
  }

  function openPin(pin: PinnedLog) {
    if (!selectedGroup || (selectedGroup !== ALL_GROUP && !selectedGroupList.includes(pin.group))) {
      pendingPin = pin; selectGroup(pin.group); return;
    }
    void loadPinContext(pin);
  }

  async function togglePinsOnly() {
    pinsOnly = !pinsOnly;
    if (!pinsOnly) return;
    autoRefresh = false;
    if (!selectedIsPinned) closeDetail();
    await tick();
    const index = displayKeys.indexOf(selectedKey ?? "");
    if (index >= 0) stream?.scrollToIndex(index);
  }

  async function nextPin() {
    if (scopedPins.length === 0) return;
    const selectedId = selectedEvent && selectedKey ? pinIdFor(selectedEvent, selectedKey) : "";
    const currentId = scopedPins.some((p) => p.id === selectedId) ? selectedId : contextSelection?.pinId ?? "";
    await loadPinContext(scopedPins[nextPinnedIndex(scopedPins, currentId)]);
  }

  // Formatting & metadata helpers
  const formatDetailTimestamp = (ts: string) => { try { return new Date(ts).toISOString().replace("T", "  ").replace("Z", "  UTC"); } catch { return ts; } };
  function formatCompactTime(ts: string): string {
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return ts;
    const p = (n: number, w = 2) => String(n).padStart(w, "0");
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}.${p(d.getMilliseconds(), 3)}`;
  }
  function relativeAge(ts?: string): string {
    const ms = ts ? Date.now() - Date.parse(ts) : Number.NaN;
    if (Number.isNaN(ms)) return "—";
    if (ms < 5_000) return "now";
    if (ms < 60_000) return `${Math.floor(ms / 1000)}s`;
    if (ms < 3_600_000) return `${Math.floor(ms / 60_000)}m`;
    if (ms < 86_400_000) return `${Math.floor(ms / 3_600_000)}h`;
    return `${Math.floor(ms / 86_400_000)}d`;
  }
  const isRecent = (ts?: string, windowMs = 15_000) => { const t = ts ? Date.parse(ts) : Number.NaN; return !Number.isNaN(t) && Date.now() - t < windowMs; };

  const parsedSpringBootLog = $derived(selectedEvent ? parseSpringBootLog(selectedEvent.message) : null);
  const panelDisplayMessage = $derived(selectedEvent ? (parsedSpringBootLog ? parsedSpringBootLog.message : selectedEvent.message) : "");
  const panelIsComplex = $derived(selectedEvent ? isComplexMessage(selectedEvent.message) : false);
  const panelFormattedMessage = $derived(panelIsComplex ? computeFormattedMessage(panelDisplayMessage) : null);
  const panelHighlightedHtml = $derived(panelFormattedMessage !== null ? highlightFormatted(panelFormattedMessage, filterPattern) : null);

  const groupDisplayName = (name: string) =>
    name.startsWith("/services/") ? name.slice(10) : name.startsWith("/aws/lambda/") ? name.slice(12) : name.startsWith("/tarn/") ? name.slice(1) : name;

  function groupServiceKey(name: string): string {
    if (name.startsWith("/services/")) return "services";
    if (name.startsWith("/aws/lambda/")) return "lambda";
    if (name === "/tarn/api") return "api";
    if (name === "/tarn/system") return "system";
    if (name.startsWith("/tarn/apigateway")) return "apigatewayv2";
    if (name.startsWith("/tarn/sns")) return "sns";
    if (name.startsWith("/tarn/sqs")) return "sqs";
    if (name.startsWith("/tarn/secrets")) return "secretsmanager";
    return name.startsWith("/tarn/") ? "system" : "other";
  }
  const serviceLabel = (key: string) => SERVICE_LABELS[key] ?? "Other";

  const logWaterfallRows = $derived(logTrace ? buildWaterfall(orderSpans(logTrace.spans), logTrace.durationMs, logTrace.startedAt) : []);
  const selectedGroupIsLambda = $derived(selectedGroup.startsWith("/aws/lambda/"));
  const hasNextPage = $derived(!!nextCursor);
  const hasPrevPage = $derived(prevCursors.length > 0 || !!eventsCursor);
  const hasPagination = $derived(!pinsOnly && !contextSelection && !isLive && (hasNextPage || hasPrevPage));
  const pageInfo = $derived(
    pinsOnly ? `${scopedPins.length.toLocaleString()} pinned ${scopedPins.length === 1 ? "event" : "events"}`
      : contextSelection ? `${events.length.toLocaleString()} ${events.length === 1 ? "event" : "events"} around pin`
      : events.length > 0 ? `${events.length.toLocaleString()} of ${eventsTotal.toLocaleString()} events` : "No events",
  );

  const levelCounts = $derived.by(() => {
    const c: Record<string, number> = { ERROR: 0, WARN: 0, INFO: 0, DEBUG: 0 };
    for (const ev of displayEvents) c[ev.level] = (c[ev.level] ?? 0) + 1;
    return c;
  });
  const showLevelChips = $derived(!pinsOnly && (filterLevels.length > 0 || Object.values(levelCounts).filter((n) => n > 0).length > 1));

  const ribbon = $derived.by(() => {
    const n = displayEvents.length;
    if (n === 0) return null;
    let max = -Infinity;
    for (const ev of displayEvents) { const t = Date.parse(ev.timestamp); if (t > max) max = t; }
    let recent = 0;
    for (const ev of displayEvents) if (max - Date.parse(ev.timestamp) <= 10_000) recent++;
    return { rate: recent / 10 };
  });

  const totalEventCount = $derived(groups.reduce((sum, g) => sum + g.eventCount, 0));
  const serviceOptions = $derived.by(() => {
    const counts = new Map<string, number>();
    for (const g of groups) counts.set(groupServiceKey(g.name), (counts.get(groupServiceKey(g.name)) ?? 0) + 1);
    return [
      { key: "all", label: "All", count: groups.length },
      ...SERVICE_ORDER.filter((k) => (counts.get(k) ?? 0) > 0).map((k) => ({ key: k, label: serviceLabel(k), count: counts.get(k)! })),
    ];
  });
  const filteredGroups = $derived(
    groups.filter((g) => {
      if (serviceFilter !== "all" && groupServiceKey(g.name) !== serviceFilter) return false;
      const q = groupSearch.trim().toLowerCase();
      if (!q) return true;
      return g.name.toLowerCase().includes(q) || groupDisplayName(g.name).toLowerCase().includes(q) || (scanMatchMap.get(g.name) ?? 0) > 0;
    }).sort((a, b) => (scanMatchMap.get(b.name) ?? 0) - (scanMatchMap.get(a.name) ?? 0) || b.eventCount - a.eventCount),
  );
  const groupsCountLabel = $derived(filteredGroups.length === groups.length ? `${groups.length} groups` : `${filteredGroups.length} of ${groups.length} groups`);
  const maxGroupEvents = $derived(Math.max(1, ...groups.map((g) => g.eventCount)));
  const latestGroupEvent = $derived(groups.reduce<string | undefined>((lat, g) => (g.lastEvent && (!lat || g.lastEvent > lat) ? g.lastEvent : lat), undefined));

  function onGroupPointerMove(e: PointerEvent) {
    const row = (e.target as HTMLElement).closest<HTMLElement>("[data-group-row]");
    if (row && groupListEl) groupHover = { top: row.offsetTop, height: row.offsetHeight };
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === "Escape" && selectedEvent) closeDetail(); else handleListKeyDown(e); }} />

{#snippet toolButton(label: string, Icon: Component<{ size?: number; class?: string }>, onclick: () => void, opts: { active?: boolean; pressed?: boolean; spin?: boolean; disabled?: boolean; tone?: "danger"; title?: string } = {})}
  <button type="button" {onclick} disabled={opts.disabled} title={opts.title} aria-pressed={opts.pressed} class="rc-tool" class:active={opts.active} class:danger={opts.tone === "danger"}>
    <Icon size={12} class={opts.spin ? "animate-spin" : ""} /> {label}
  </button>
{/snippet}

{#if selectedGroup}
  <div class="flex h-full min-h-0 flex-col gap-3">
    <SectionHeader
      title={isAllGroup ? "All log groups" : isMultiGroup ? `Selected log groups (${selectedGroupList.length})` : groupDisplayName(selectedGroup)}
      description={isAllGroup ? pageInfo : isMultiGroup ? `${selectedGroupList.length} groups in selection · ${pageInfo}` : `${selectedGroup} · ${pageInfo}`}
      {sidebarCollapsed} {onToggleSidebar}
    >
      {#snippet lead()}
        <button type="button" onclick={selectedEvent ? closeDetail : backToGroups} class="rc-icon-btn" aria-label={selectedEvent ? "Back to log list" : "Back to log groups"}>
          <ArrowLeftIcon size={15} />
        </button>
      {/snippet}

      {#snippet actions()}
        <div class="flex flex-wrap items-center justify-end gap-1.5">
          <button
            type="button" class="rc-live" class:on={autoRefresh} disabled={pinsOnly || summaryMode}
            onclick={() => (autoRefresh = !autoRefresh)}
            title={pinsOnly ? "Show all events to tail logs" : autoRefresh ? "Stop tailing" : "Tail new events"}
          >
            <span class="rc-live-dot" aria-hidden="true"></span>
            {autoRefresh ? "Live" : "Tail"}
            {#if autoRefresh && ribbon}<span class="rc-live-rate">{ribbon.rate.toFixed(1)}/s</span>{/if}
          </button>
          {@render toolButton("Summary", RowsIcon, toggleSummary, { active: summaryMode, pressed: summaryMode, title: summaryMode ? "Show raw log events" : "Group structured log lines by a field" })}
          {#if !summaryMode}
            {@render toolButton(sortOrder === "desc" ? "Newest" : "Oldest", sortOrder === "desc" ? SortDescendingIcon : SortAscendingIcon, toggleSort, { title: sortOrder === "desc" ? "Showing newest first" : "Showing oldest first" })}
            {@render toolButton("Next pin", CaretRightIcon, nextPin, { disabled: eventsLoading || scopedPins.length === 0, title: scopedPins.length > 0 ? `Go to next of ${scopedPins.length} pinned logs` : "No pins in this log selection" })}
            {@render toolButton("Pins only", PushPinIcon, togglePinsOnly, { active: pinsOnly, pressed: pinsOnly, title: pinsOnly ? "Show all log events" : "Show saved pins in this log selection" })}
          {/if}
          {@render toolButton("Filters", FunnelIcon, () => (showFilters = !showFilters), { active: !pinsOnly && (showFilters || !!filterStream), disabled: pinsOnly })}
          {#if !summaryMode && !isAllGroup && !isMultiGroup}
            {@render toolButton("Clear", TrashIcon, handleClearLogs, { tone: "danger", disabled: pinsOnly || clearing || events.length === 0, title: "Clear all logs in this group" })}
          {/if}
          {@render toolButton("Refresh", ArrowsClockwiseIcon, () => { if (summaryMode) summaryReload++; void loadEvents(); }, { spin: summaryMode ? summaryLoading : eventsLoading, disabled: summaryMode ? summaryLoading : (pinsOnly || eventsLoading) })}
        </div>
      {/snippet}
    </SectionHeader>

    {#if !pinsOnly}
      <div class="rc-querybar">
        <label class="rc-search">
          <MagnifyingGlassIcon size={13} class="shrink-0 text-[var(--text-tertiary)]" />
          <input bind:this={searchInputEl} type="text" placeholder="Filter messages" aria-label="Filter log messages" bind:value={filterPattern} oninput={onPatternInput} onkeydown={(e) => e.key === "Enter" && applyFilters()} />
          {#if filterPattern}
            <span class="rc-mono text-[10.5px] text-[var(--text-tertiary)] shrink-0 pr-1">{eventsTotal.toLocaleString()} {eventsTotal === 1 ? "match" : "matches"}</span>
            <button type="button" class="rc-search-clear" aria-label="Clear search" onclick={() => { filterPattern = ""; applyFilters(); }}><XIcon size={11} /></button>
          {/if}
        </label>

        {#if showLevelChips}
          <div class="rc-levels" role="group" aria-label="Level filter" transition:fly={{ x: 6, duration: 220 }}>
            {#each LEVELS as level, i (level)}
              <button type="button" class="rc-level rc-level-reveal" style:--i={i} class:active={filterLevels.includes(level)} data-level={level} onclick={() => setLevel(level)} aria-pressed={filterLevels.includes(level)}>
                {level.toLowerCase()} <span class="rc-level-count">{levelCounts[level] ?? 0}</span>
              </button>
            {/each}
          </div>
        {/if}
      </div>
    {/if}

    {#if isMultiGroup}
      <div class="rc-selection-chips">
        <span class="rc-selection-label">Selection:</span>
        {#each selectedGroupList as g (g)}
          <span class="rc-group-chip">
            <span class="rc-chip-dot"></span>
            <span class="rc-chip-text" title={g}>{groupDisplayName(g)}</span>
            <button type="button" class="rc-chip-remove" onclick={() => removeGroupFromSelection(g)} aria-label="Remove {g} from selection"><XIcon size={11} /></button>
          </span>
        {/each}
        <button type="button" class="rc-chip-add" onclick={backToGroups}><PlusIcon size={11} /> Edit selection</button>
      </div>
    {/if}

    {#if showFilters && !pinsOnly}
      <div class="rc-filters">
        <label class="rc-field">
          <span>Stream</span>
          <input type="text" placeholder="Stream name" bind:value={filterStream} onkeydown={(e) => e.key === "Enter" && applyFilters()} />
        </label>
        <div class="flex items-end gap-1.5">
          {@render toolButton("Apply", CaretRightIcon, applyFilters, { active: true })}
          {@render toolButton("Reset", XIcon, clearFilters)}
          {@render toolButton(copyingStream ? "Copied" : "Copy stream", ClipboardTextIcon, handleCopyStream, { disabled: !filterStream, title: filterStream ? "Copy entire stream output to clipboard" : "Filter by a stream name first" })}
        </div>
      </div>
    {/if}

    {#if eventsError}<div class="rc-error">{eventsError}</div>{/if}
    {#if pinError}<div class="rc-error" role="alert">{pinError}</div>{/if}

    {#if !summaryMode && !pinsOnly}
      <LogActivity events={displayEvents} viewport={streamViewport} selectedTimestamp={selectedEvent?.timestamp ?? null} {groupForEvent} onSelectBucket={(index) => stream?.scrollToIndex(index)} />
    {/if}

    {#if summaryMode}
      <LogSummary groups={isAllGroup ? [] : selectedGroupList} level={filterLevels.join(",")} pattern={appliedPattern} stream={filterStream} {events} reloadToken={summaryReload} onDrill={(key) => { summaryMode = false; filterPattern = formatFilterTerm(key); applyFilters(); }} onLoadingChange={(v) => (summaryLoading = v)} />
    {:else if !pinsOnly && eventsLoading && events.length === 0}
      <div class="rc-panel flex-1 space-y-1.5">{#each Array(14) as _, i (i)}<Skeleton class="h-4 w-full" />{/each}</div>
    {:else if displayEvents.length === 0 && !eventsError && !selectedEvent}
      <EmptyState message={pinsOnly ? "No pinned logs in this selection. Pin a log row to see it here." : "No log events found. Try adjusting your filters or invoke a function."} icon={pinsOnly ? PushPinIcon : ScrollIcon} />
    {:else if displayEvents.length > 0 || selectedEvent}
      <div class="rc-panel min-h-0 flex-1">
        <div bind:this={splitEl} class="flex h-full min-h-0 w-full {draggingSplit ? 'select-none' : ''}">
          <div class="flex min-h-0 min-w-0 flex-col overflow-hidden" style:flex={selectedEvent ? `0 0 ${splitPct}%` : "1 1 100%"}>
            <div class="flex h-full min-h-0 flex-col"><div class="min-h-0 flex-1">
              <LogStream
                bind:this={stream} events={displayEvents} keys={displayKeys} {selectedKey}
                highlightKey={pinsOnly ? null : highlightKey} highlightPattern={pinsOnly ? "" : filterPattern}
                formatDatadog={uiSettings.formatDatadogLogs} order={sortOrder} showGroup={isAllGroup || isMultiGroup}
                showStream={!selectedEvent} {pinnedKeys} onTogglePin={togglePin}
                onSelect={(ev, key) => { selectedEvent = ev; selectedKey = key; }}
                onViewportChange={(range) => (streamViewport = range)}
              />
            </div></div>
          </div>
          {#if selectedEvent}
            {@const ev = selectedEvent}
            {@const dd = uiSettings.formatDatadogLogs ? formatLogMessage(ev.message) : null}
            <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
            <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="Resize log detail panel"
              aria-valuemin={35}
              aria-valuemax={75}
              aria-valuenow={Math.round(splitPct)}
              tabindex="0"
              class="relative flex w-px shrink-0 cursor-col-resize items-center justify-center transition-colors after:absolute after:inset-y-0 after:left-1/2 after:w-2 after:-translate-x-1/2 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring {draggingSplit ? 'bg-primary/40' : 'bg-border hover:bg-border/80'}"
              onpointerdown={onSplitDown}
              onpointermove={onSplitMove}
              onpointerup={onSplitUp}
              onpointercancel={onSplitUp}
              onkeydown={onSplitKey}
            >
              <div class="z-10 flex h-8 w-3 items-center justify-center rounded-sm border border-border bg-background">
                <svg width="6" height="14" viewBox="0 0 6 14" fill="none" class="text-border" aria-hidden="true">
                  <circle cx="1" cy="2" r="1" fill="currentColor" /><circle cx="5" cy="2" r="1" fill="currentColor" />
                  <circle cx="1" cy="6" r="1" fill="currentColor" /><circle cx="5" cy="6" r="1" fill="currentColor" />
                  <circle cx="1" cy="10" r="1" fill="currentColor" /><circle cx="5" cy="10" r="1" fill="currentColor" />
                </svg>
              </div>
            </div>
            <div class="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
              <div class="rc-detail" data-level={ev.level}>
                <div class="rc-detail-head">
                  <span class="rc-badge" data-level={ev.level}>{ev.level}</span>
                  <span class="rc-mono truncate text-[11px] text-[var(--text-tertiary)]">{formatCompactTime(ev.timestamp)}</span>
                  <button type="button" class="rc-detail-pin" class:pinned={selectedIsPinned} aria-pressed={selectedIsPinned} onclick={() => togglePin(ev, selectedKey ?? keyEvents([ev])[0])}>
                    <PushPinIcon size={12} weight={selectedIsPinned ? "fill" : "regular"} /> {selectedIsPinned ? "Pinned" : "Pin log"}
                  </button>
                  <button type="button" onclick={closeDetail} class="rc-icon-btn ml-auto" aria-label="Close detail panel"><XIcon size={13} /></button>
                </div>

                <div class="flex-1 space-y-5 overflow-y-auto p-4">
                  <section>
                    <p class="rc-label">Message</p>
                    {#if panelIsComplex}
                      <FormattedMessageViewer raw={ev.message} formatted={panelHighlightedHtml === null ? panelDisplayMessage : panelFormattedMessage} formattedHtml={panelHighlightedHtml} highlightPattern={filterPattern} variant="tabs" formattedContentClass="text-[12px] text-foreground" rawContentClass="text-[11px] text-muted-foreground" formattedMaxHeightClass="max-h-[55vh]" rawMaxHeightClass="max-h-[40vh]" />
                    {:else if looksLikeJSON(ev.message) && tryFormatInlineJSON(ev.message).isJSON}
                      <pre class="rc-code max-h-[55vh] overflow-y-auto">{@html highlightJSON(tryFormatInlineJSON(ev.message).formatted, filterPattern)}</pre>
                    {:else}
                      <pre class="rc-code">{@html highlightSearchText(ev.message, filterPattern)}</pre>
                    {/if}
                  </section>

                  <section>
                    <p class="rc-label">Details</p>
                    <dl class="rc-kv">
                      <div><dt>Time</dt><dd>{formatDetailTimestamp(ev.timestamp)}</dd></div>
                      {#if dd?.durationMs !== undefined}<div><dt>Duration</dt><dd>{dd.durationMs} ms</dd></div>{/if}
                      {#if parsedSpringBootLog}
                        <div><dt>Thread</dt><dd>{parsedSpringBootLog.thread}</dd></div>
                        <div><dt>Logger</dt><dd>{parsedSpringBootLog.logger}</dd></div>
                        <div><dt>PID</dt><dd>{parsedSpringBootLog.pid}</dd></div>
                      {/if}
                      {#if ev.streamName}
                        <div>
                          <dt>Stream</dt>
                          <dd><button type="button" class="rc-link" title="Filter to this stream" onclick={() => { filterStream = ev.streamName; showFilters = true; applyFilters(); }}>{ev.streamName}</button></dd>
                        </div>
                      {/if}
                      {#if ev.source}<div><dt>Source</dt><dd>{ev.source}</dd></div>{/if}
                    </dl>
                  </section>

                  {#if selectedGroupIsLambda || ev.traceId}
                    <section>
                      <div class="flex items-center justify-between">
                        <p class="rc-label">Trace context</p>
                        {#if logTrace}
                          {@const lt = logTrace}
                          <button type="button" onclick={() => (window.location.hash = `xray?trace=${encodeURIComponent(lt.id)}`)} class="rc-link inline-flex items-center gap-1 text-[10.5px]">
                            <ArrowUpRightIcon size={10} /> Traces
                          </button>
                        {/if}
                      </div>
                      {#if logTraceLoading}
                        <div class="rc-subpanel space-y-2 px-3 py-2.5"><Skeleton class="h-3 w-3/4" /><Skeleton class="h-2.5 w-full" /><Skeleton class="h-2.5 w-4/5" /></div>
                      {:else if logTrace}
                        {@const t = logTrace}
                        <div class="rc-subpanel overflow-hidden">
                          <div class="flex items-center gap-2 border-b border-[var(--border-subtle)] px-3 py-2">
                            <span class="rc-mono shrink-0 text-[10px] text-[var(--text-tertiary)]">via</span>
                            <span class="rc-mono truncate text-[11px] text-[var(--text-primary)]">{traceTitle(t)}</span>
                            <span class="rc-mono ml-auto shrink-0 text-[10px] text-[var(--text-tertiary)]">{formatMs(t.durationMs)}</span>
                          </div>
                          <div class="space-y-1.5 px-3 py-2">
                            {#each logWaterfallRows as { span, offsetPct, widthPct, depth }, i (i)}
                              {@const color = spanColor(span.kind)}
                              {@const nested = depth > 0}
                              <div class="flex items-center gap-2" style="padding-left:{depth * 0.75}rem">
                                {#if nested}<span class="rc-mono shrink-0 select-none text-[10px] text-[var(--text-tertiary)]">└</span>{/if}
                                <div class="w-[5.5rem] shrink-0">
                                  <span class="rc-mono block whitespace-nowrap rounded px-1 py-0.5 text-right text-[9px]" style="color:{color};background:{color}18;border:1px solid {color}28">{spanKindLabel(span.kind)}</span>
                                </div>
                                <span class="rc-mono w-24 shrink-0 truncate text-[10px] text-[var(--text-secondary)]" title={span.service ?? span.name}>{span.name}</span>
                                <div class="relative flex-1 overflow-hidden rounded bg-[var(--bg-element)] {nested ? 'h-2' : 'h-2.5'}">
                                  <div class="absolute top-0 h-full rounded" style="left:{offsetPct}%;width:{widthPct}%;background:{color};opacity:{span.status === 'error' ? 0.85 : nested ? 0.4 : 0.5};min-width:2px"></div>
                                </div>
                                <span class="rc-mono w-10 shrink-0 text-right text-[9px] text-[var(--text-tertiary)]">{formatSpanDuration(span)}</span>
                              </div>
                            {/each}
                          </div>
                        </div>
                      {:else}
                        <p class="text-[11px] italic text-[var(--text-tertiary)]">No trace recorded for this event</p>
                      {/if}
                    </section>
                  {/if}
                </div>
              </div>
            </div>
          {/if}
        </div>
      </div>

      {#if hasPagination}
        <div class="flex shrink-0 items-center justify-between px-1">
          <p class="rc-mono text-[11px] text-[var(--text-tertiary)]">{pageInfo}</p>
          <div class="flex items-center gap-1.5">
            {@render toolButton("Previous", ArrowLeftIcon, prevPage, { disabled: !hasPrevPage })}
            {@render toolButton("Next", CaretRightIcon, nextPage, { disabled: !hasNextPage })}
          </div>
        </div>
      {/if}
    {/if}

    <LogSelectionPrompt onFilter={handleFilterBySelection} onAddToFilter={handleAddToFilter} activeFilter={filterPattern} />
  </div>
{:else}
  <div class="relative flex h-full min-h-0 flex-col gap-3">
    <SectionHeader title="Log groups" description={groupsCountLabel} {sidebarCollapsed} {onToggleSidebar}>
      {#snippet actions()}
        {@render toolButton("Refresh", ArrowsClockwiseIcon, loadGroups, { spin: groupsLoading, disabled: groupsLoading })}
      {/snippet}
    </SectionHeader>

    {#if pinError}<div class="rc-error" role="alert">{pinError}</div>{/if}

    {#if pinnedLogs.length > 0}
      <section class="rc-pins" aria-label="Pinned logs">
        <div class="rc-pins-head"><PushPinIcon size={12} weight="fill" /> Pinned logs <span>{pinnedLogs.length}</span></div>
        <div class="rc-pins-list">
          {#each pinnedLogs as pin (pin.id)}
            <div class="rc-pin-row">
              <button type="button" class="rc-pin-open" onclick={() => openPin(pin)} title="Open pinned log in {pin.group}">
                <span class="rc-pin-time">{formatDetailTimestamp(pin.event.timestamp)}</span>
                <span class="rc-pin-group">{groupDisplayName(pin.group)}</span>
                <span class="rc-pin-message">{(uiSettings.formatDatadogLogs && formatLogMessage(pin.event.message)?.message) || pin.event.message}</span>
              </button>
              <button type="button" class="rc-pin-remove" onclick={() => persistPins(pinnedLogs.filter((p) => p.id !== pin.id))} aria-label="Unpin log from {pin.group}" title="Unpin log"><XIcon size={12} /></button>
            </div>
          {/each}
        </div>
      </section>
    {/if}

    <div class="rc-querybar">
      <label class="rc-search">
        <MagnifyingGlassIcon size={13} class="shrink-0 text-[var(--text-tertiary)]" />
        <input type="text" placeholder="Search logs (e.g. correlation-id) or groups" aria-label="Search logs or log groups" bind:value={groupSearch} />
        {#if scanning}
          <span role="status" aria-live="polite" class="rc-mono text-[10.5px] text-[var(--text-tertiary)] animate-pulse shrink-0">Scanning...</span>
        {:else if groupSearch.trim()}
          <button type="button" class="rc-search-clear" aria-label="Clear search" onclick={() => (groupSearch = "")}><XIcon size={11} /></button>
        {/if}
      </label>
      <div class="rc-levels" role="group" aria-label="Service filter">
        {#each serviceOptions as option (option.key)}
          <button type="button" class="rc-level" class:active={serviceFilter === option.key} onclick={() => (serviceFilter = option.key)} aria-pressed={serviceFilter === option.key}>
            {option.label} <span class="rc-level-count">{option.count}</span>
          </button>
        {/each}
      </div>
      {#if filteredGroups.length > 1}
        <div class="flex items-center gap-1.5 ml-auto">
          {#if checkedGroups.length > 0}<button type="button" class="rc-tool" onclick={() => (checkedGroups = [])}>Deselect ({checkedGroups.length})</button>{/if}
          <button type="button" class="rc-tool" onclick={() => (checkedGroups = Array.from(new Set([...checkedGroups, ...filteredGroups.map((g) => g.name)])))} title="Select all {filteredGroups.length} visible groups">Select all</button>
        </div>
      {/if}
    </div>

    {#if scanResult && groupSearch.trim()}
      <div class="flex items-center justify-between px-3 py-2 rounded-lg bg-[color-mix(in_srgb,var(--accent-amber)_8%,transparent)] border border-[color-mix(in_srgb,var(--accent-amber)_25%,transparent)] text-[11.5px]">
        <div class="flex items-center gap-2">
          <span class="font-semibold text-[var(--accent-amber)]">{scanResult.totalMatches.toLocaleString()} {scanResult.totalMatches === 1 ? "match" : "matches"}</span>
          <span class="text-[var(--text-secondary)]">across {scanResult.groups.length} {scanResult.groups.length === 1 ? "group" : "groups"} (scanned {scanResult.totalScanned.toLocaleString()} events in {scanResult.durationMs}ms)</span>
        </div>
        {#if scanResult.totalMatches > 0}
          <button type="button" class="rc-tool text-[11px] font-medium text-[var(--accent-amber)] hover:underline flex items-center gap-1" onclick={() => selectGroup(ALL_GROUP, groupSearch.trim())}>View all matches &rarr;</button>
        {/if}
      </div>
    {/if}

    {#if groupsError}<div class="rc-error">{groupsError}</div>{/if}

    {#if groupsLoading && groups.length === 0}
      <div class="space-y-1.5">{#each Array(5) as _, i (i)}<Skeleton class="h-11 w-full rounded-md" />{/each}</div>
    {:else if groups.length === 0}
      <EmptyState message="No log groups yet. Create a Lambda function or invoke one to see logs." icon={ScrollIcon} />
    {:else}
      <!-- svelte-ignore a11y_no_static_element_interactions -->
      <div class="rc-groups min-h-0 flex-1 overflow-y-auto" class:has-selection={checkedGroups.length > 0} bind:this={groupListEl} onpointermove={onGroupPointerMove} onpointerleave={() => (groupHover = null)}>
        <div class="rc-group-pill" style:transform="translate3d(0, {groupHover?.top ?? 0}px, 0)" style:height="{groupHover?.height ?? 0}px" style:opacity={groupHover ? 1 : 0} aria-hidden="true"></div>

        <button type="button" data-group-row class="rc-group all" onclick={() => selectGroup(ALL_GROUP, groupSearch.trim())}>
          <span class="rc-checkbox-spacer" aria-hidden="true"></span>
          <span aria-hidden="true"></span>
          <span class="rc-group-main">
            <span class="rc-group-name">All logs</span>
            <span class="rc-group-path">
              {#if scanResult && groupSearch.trim()}
                {scanResult.totalMatches.toLocaleString()} matching {scanResult.totalMatches === 1 ? "event" : "events"} across {scanResult.groups.length} {scanResult.groups.length === 1 ? "group" : "groups"} ({scanResult.durationMs}ms)
              {:else}
                Aggregated across every group
              {/if}
            </span>
          </span>
          {#if scanResult && groupSearch.trim()}
            <span class="rc-badge font-mono text-[11px] font-semibold text-[var(--accent-amber)] bg-[color-mix(in_srgb,var(--accent-amber)_15%,transparent)] border border-[color-mix(in_srgb,var(--accent-amber)_30%,transparent)] px-2 py-0.5 rounded-full">{scanResult.totalMatches.toLocaleString()} matches</span>
          {/if}
          <span class="rc-group-meter" aria-hidden="true"><span style:width="100%"></span></span>
          <span class="rc-group-stat">{totalEventCount.toLocaleString()}<small>events</small></span>
          <span class="rc-group-stat streams">{groups.length}<small>groups</small></span>
          <span class="rc-group-stat age">{relativeAge(latestGroupEvent)}</span>
        </button>

        <div class="rc-groups-divider"></div>

        {#if filteredGroups.length === 0}
          <p class="px-3 py-6 text-center text-[12px] text-[var(--text-tertiary)]">No log groups match the current filters.</p>
        {:else}
          {#each filteredGroups as group (group.name)}
            {@const isSelected = checkedGroups.includes(group.name)}
            {@const matchCount = scanMatchMap.get(group.name) ?? 0}
            <div
              role="button" tabindex="0" data-group-row class="rc-group" class:is-selected={isSelected}
              onclick={(e) => handleGroupClick(e, group)}
              onkeydown={(e) => {
                if (e.key === " ") { e.preventDefault(); toggleGroup(group.name); }
                else if (e.key === "Enter") { e.preventDefault(); e.stopPropagation(); if (checkedGroups.length > 0) viewSelectedGroups(); else selectGroup(group.name, groupSearch.trim()); }
              }}
            >
              <span class="rc-checkbox" class:checked={isSelected} role="checkbox" aria-checked={isSelected} tabindex="-1" aria-label="Select {group.name}">
                {#if isSelected}<CheckIcon size={10} weight="bold" />{/if}
              </span>
              <span class="rc-group-activity" class:live={isRecent(group.lastEvent)} aria-hidden="true"></span>
              <span class="rc-group-main">
                <span class="rc-group-name"><span class="rc-group-kind">{serviceLabel(groupServiceKey(group.name))}</span>{groupDisplayName(group.name)}</span>
                <span class="rc-group-path">{group.name}</span>
              </span>
              <span class="rc-group-meter" aria-hidden="true"><span style:width="{Math.max(2, (group.eventCount / maxGroupEvents) * 100)}%"></span></span>
              <span class="rc-group-stat">{group.eventCount.toLocaleString()}<small>events</small></span>
              <span class="rc-group-stat streams">{group.streamCount}<small>streams</small></span>
              {#if matchCount > 0}
                <span class="rc-badge font-mono text-[10.5px] font-medium text-[var(--accent-amber)] bg-[color-mix(in_srgb,var(--accent-amber)_15%,transparent)] border border-[color-mix(in_srgb,var(--accent-amber)_30%,transparent)] px-1.5 py-0.5 rounded">{matchCount.toLocaleString()} {matchCount === 1 ? "match" : "matches"}</span>
              {/if}
              <span class="rc-group-stat age" title={group.lastEvent ? new Date(group.lastEvent).toLocaleString() : undefined}>{relativeAge(group.lastEvent)}</span>
            </div>
          {/each}
        {/if}
      </div>

      {#if checkedGroups.length > 0}
        <div class="rc-selectionbar" transition:fly={{ y: 16, duration: 220 }}>
          <span class="rc-selectionbar-dot"></span>
          <span class="rc-selectionbar-text">
            <strong>{checkedGroups.length}</strong> log {checkedGroups.length === 1 ? "group" : "groups"} selected
            <span class="rc-selectionbar-count">({selectedEventCount.toLocaleString()} events)</span>
          </span>
          <button type="button" class="rc-pill-btn ghost" onclick={() => (checkedGroups = [])}>Clear <kbd>Esc</kbd></button>
          <button type="button" class="rc-pill-btn primary" onclick={viewSelectedGroups}>View logs ({checkedGroups.length}) <kbd>↵</kbd></button>
        </div>
      {/if}
    {/if}
  </div>
{/if}

<style>
  .rc-detail-pin, .rc-pin-remove { display: inline-flex; align-items: center; justify-content: center; gap: 5px; border: 0; background: transparent; color: var(--text-tertiary); cursor: pointer; }
  .rc-detail-pin { font-size: 11px; padding: 4px 6px; }
  .rc-detail-pin:hover, .rc-detail-pin.pinned, .rc-pin-remove:hover { color: var(--accent-amber); }
  .rc-detail-pin:focus-visible, .rc-pin-open:focus-visible, .rc-pin-remove:focus-visible { outline: 2px solid var(--border-focus); outline-offset: -2px; }
  .rc-pins { border: 1px solid var(--border-subtle); min-height: 0; flex-shrink: 0; }
  .rc-pins-head { display: flex; align-items: center; gap: 6px; padding: 7px 10px; color: var(--accent-amber); font-size: 11px; font-weight: 600; border-bottom: 1px solid var(--border-subtle); }
  .rc-pins-head span { color: var(--text-tertiary); font-weight: 400; }
  .rc-pins-list { max-height: 160px; overflow-y: auto; }
  .rc-pin-row { display: flex; align-items: stretch; border-bottom: 1px solid var(--border-subtle); }
  .rc-pin-row:last-child { border-bottom: 0; }
  .rc-pin-open { display: flex; align-items: center; gap: 10px; min-width: 0; flex: 1; padding: 7px 10px; border: 0; background: transparent; color: var(--text-secondary); text-align: left; cursor: pointer; }
  .rc-pin-open:hover { background: var(--bg-element-hover); }
  .rc-pin-time { flex-shrink: 0; color: var(--text-tertiary); font: 10px var(--font-ui-mono, monospace); }
  .rc-pin-group { flex-shrink: 0; max-width: 140px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text-secondary); font-size: 11px; }
  .rc-pin-message { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text-primary); font: 11px var(--font-ui-mono, monospace); }
  .rc-pin-remove { width: 32px; flex-shrink: 0; }
  @media (max-width: 640px) { .rc-pin-time { display: none; } }
  .rc-mono, .rc-live-rate, .rc-level-count, .rc-field input, .rc-badge, .rc-code, .rc-kv dd, .rc-link, .rc-selectionbar-count, .rc-selectionbar kbd, .rc-group-chip, .rc-group-kind, .rc-group-path, .rc-group-stat { font-family: var(--font-ui-mono, var(--font-mono, monospace)); }
  .rc-tool, .rc-live { display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 9px; border-radius: 6px; border: 1px solid var(--border-subtle); background: transparent; color: var(--text-secondary); font-size: 11.5px; white-space: nowrap; cursor: pointer; transition: color 100ms ease, background 100ms ease, border-color 100ms ease; }
  .rc-tool:hover:not(:disabled), .rc-live:hover:not(:disabled) { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element-hover); }
  .rc-tool:active:not(:disabled), .rc-live:active:not(:disabled) { transform: scale(0.97); }
  .rc-tool.active { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element); }
  .rc-tool.danger:hover:not(:disabled) { color: var(--accent-red); border-color: color-mix(in srgb, var(--accent-red) 35%, transparent); }
  .rc-tool:disabled, .rc-live:disabled { opacity: 0.4; cursor: not-allowed; }
  .rc-icon-btn { display: flex; align-items: center; justify-content: center; width: 26px; height: 26px; flex-shrink: 0; border-radius: 6px; border: 1px solid transparent; color: var(--text-tertiary); transition: color 100ms ease, background 100ms ease, border-color 100ms ease; }
  .rc-icon-btn:hover { color: var(--text-primary); background: var(--bg-element-hover); border-color: var(--border-subtle); }
  .rc-live-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--text-tertiary); transition: background 150ms ease; }
  .rc-live.on { color: var(--text-primary); border-color: color-mix(in srgb, var(--accent-green) 40%, transparent); background: color-mix(in srgb, var(--accent-green) 8%, transparent); }
  .rc-live.on .rc-live-dot, .rc-group-activity.live { background: var(--accent-green); animation: live-pulse 1.6s ease-out infinite; }
  .rc-live-rate { font-size: 10.5px; color: var(--text-tertiary); font-variant-numeric: tabular-nums; }
  @keyframes live-pulse { 0% { box-shadow: 0 0 0 0 color-mix(in srgb, var(--accent-green) 55%, transparent); } 100% { box-shadow: 0 0 0 6px transparent; } }
  .rc-querybar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; flex-shrink: 0; }
  .rc-search { display: flex; align-items: center; gap: 7px; flex: 1 1 260px; max-width: 420px; height: 28px; padding: 0 8px; border-radius: 6px; border: 1px solid var(--border-subtle); transition: border-color 100ms ease, background 100ms ease; }
  .rc-search:focus-within { border-color: var(--border-focus); background: var(--bg-element-hover); }
  .rc-search input { flex: 1; min-width: 0; background: transparent; border: none; outline: none; font-size: 12px; color: var(--text-primary); }
  .rc-search input::placeholder { color: var(--text-tertiary); }
  .rc-search-clear { display: flex; color: var(--text-tertiary); }
  .rc-search-clear:hover { color: var(--text-primary); }
  .rc-levels { display: flex; flex-wrap: wrap; gap: 4px; }
  .rc-level { --lvl: var(--text-secondary); display: inline-flex; align-items: center; gap: 6px; height: 24px; padding: 0 8px; border-radius: 8px; border: 1px solid var(--border-subtle); color: var(--text-secondary); font-size: 11.5px; transition: color 100ms ease, background 100ms ease, border-color 100ms ease, transform 100ms ease; }
  .rc-level:hover { color: var(--text-primary); border-color: var(--border-default); }
  .rc-level.active { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element); }
  .rc-level-reveal { animation: levelIn 260ms var(--ease-snappy) both; animation-delay: calc(var(--i) * 35ms); }
  @keyframes levelIn { from { opacity: 0; transform: translateY(3px) scale(0.97); } }
  @media (prefers-reduced-motion: reduce) { .rc-level-reveal { animation: none; } }
  .rc-level[data-level="ERROR"] { --lvl: var(--accent-red); }
  .rc-level[data-level="WARN"] { --lvl: var(--accent-amber); }
  .rc-level[data-level="INFO"] { --lvl: var(--accent-green); }
  .rc-level:active { transform: scale(0.96); }
  .rc-level[data-level].active { color: var(--lvl); background: color-mix(in srgb, var(--lvl) 10%, transparent); border-color: color-mix(in srgb, var(--lvl) 45%, transparent); }
  .rc-level-count { font-size: 10.5px; color: var(--text-tertiary); font-variant-numeric: tabular-nums; }
  .rc-filters { display: flex; flex-wrap: wrap; align-items: flex-end; gap: 10px; padding: 10px 12px; border-radius: 8px; border: 1px solid var(--border-subtle); flex-shrink: 0; animation: drop-in 180ms var(--ease-snappy) both; }
  @keyframes drop-in { from { opacity: 0; transform: translateY(-3px); } to { opacity: 1; transform: translateY(0); } }
  .rc-field { display: flex; flex-direction: column; gap: 4px; min-width: 240px; }
  .rc-field span { font-size: 10px; font-weight: 600; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .rc-field input { height: 26px; padding: 0 8px; border-radius: 6px; border: 1px solid var(--border-subtle); background: transparent; font-size: 11.5px; color: var(--text-primary); outline: none; }
  .rc-field input:focus { border-color: var(--border-focus); }
  .rc-error { flex-shrink: 0; padding: 8px 12px; border-radius: 6px; border: 1px solid color-mix(in srgb, var(--accent-red) 30%, transparent); color: var(--accent-red); font-size: 12px; }
  .rc-panel { overflow: hidden; }
  .rc-detail { display: flex; flex-direction: column; height: 100%; border-left: 1px solid var(--border-subtle); }
  .rc-detail-head { display: flex; align-items: center; gap: 8px; height: 40px; padding: 0 8px 0 14px; border-bottom: 1px solid var(--border-subtle); flex-shrink: 0; }
  .rc-badge { font-size: 10px; font-weight: 600; letter-spacing: 0.04em; padding: 1px 6px; border-radius: 4px; border: 1px solid var(--border-default); color: var(--text-secondary); }
  .rc-badge[data-level="ERROR"] { color: var(--accent-red); border-color: color-mix(in srgb, var(--accent-red) 35%, transparent); background: color-mix(in srgb, var(--accent-red) 8%, transparent); }
  .rc-badge[data-level="WARN"] { color: var(--accent-amber); border-color: color-mix(in srgb, var(--accent-amber) 35%, transparent); background: color-mix(in srgb, var(--accent-amber) 8%, transparent); }
  .rc-badge[data-level="INFO"] { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 35%, transparent); background: color-mix(in srgb, var(--accent-green) 8%, transparent); }
  .rc-label { margin-bottom: 8px; font-size: 10px; font-weight: 600; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .rc-code { padding: 10px 12px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--code-bg, var(--bg-element-hover)); font-size: 12px; line-height: 1.6; white-space: pre-wrap; word-break: break-all; color: var(--text-primary); }
  .rc-subpanel, .rc-kv { border-radius: 6px; border: 1px solid var(--border-subtle); }
  .rc-kv > div { display: flex; align-items: baseline; gap: 14px; padding: 7px 12px; }
  .rc-kv > div + div { border-top: 1px solid var(--border-subtle); }
  .rc-kv dt { width: 64px; flex-shrink: 0; font-size: 10px; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .rc-kv dd { min-width: 0; font-size: 11.5px; color: var(--text-secondary); word-break: break-all; }
  .rc-link { color: var(--text-secondary); text-align: left; text-decoration: underline; text-decoration-color: var(--border-default); text-underline-offset: 3px; transition: color 100ms ease, text-decoration-color 100ms ease; }
  .rc-link:hover { color: var(--text-primary); text-decoration-color: var(--text-secondary); }
  .rc-groups { position: relative; padding: 2px 0; scrollbar-width: thin; }
  .rc-group-pill { position: absolute; top: 0; left: 0; right: 0; border-radius: 7px; background: var(--bg-element-hover); border: 1px solid var(--border-subtle); pointer-events: none; will-change: transform, height, opacity; transition: transform 130ms var(--ease-snappy), height 120ms ease, opacity 80ms ease; z-index: 0; }
  .rc-groups.has-selection { padding-bottom: 56px; }
  .rc-group { position: relative; z-index: 1; display: grid; grid-template-columns: 15px 6px minmax(0, 1fr) 120px 76px 64px 44px; align-items: center; gap: 12px; width: 100%; padding: 8px 14px 8px 10px; text-align: left; border-radius: 7px; border: 1px solid transparent; cursor: pointer; user-select: none; transition: transform 80ms ease, background 120ms ease, border-color 120ms ease; }
  .rc-group.is-selected { background: color-mix(in srgb, var(--accent-green) 7%, var(--bg-element)); border-color: color-mix(in srgb, var(--accent-green) 32%, var(--border-default)); }
  .rc-group.is-selected::before { content: ""; position: absolute; left: 0; top: 6px; bottom: 6px; width: 2.5px; border-radius: 2px 0 0 2px; background: var(--accent-green); opacity: 0.95; }
  .rc-checkbox { display: inline-flex; align-items: center; justify-content: center; width: 15px; height: 15px; border-radius: 4px; border: 1px solid var(--border-default); background: transparent; color: var(--bg-stage); cursor: pointer; flex-shrink: 0; transition: border-color 100ms ease, background 100ms ease, opacity 100ms ease; opacity: 0.35; }
  .rc-group:hover .rc-checkbox, .rc-checkbox.checked, .rc-checkbox:focus-visible { opacity: 1; }
  .rc-checkbox.checked { background: var(--text-primary); border-color: var(--text-primary); color: var(--bg-stage); }
  .rc-checkbox-spacer { width: 15px; height: 15px; flex-shrink: 0; }
  .rc-selectionbar { position: absolute; bottom: 14px; left: 50%; transform: translateX(-50%); z-index: 20; display: inline-flex; align-items: center; gap: 10px; height: 42px; padding: 0 8px 0 14px; border-radius: 9px; border: 1px solid var(--border-default); background: var(--bg-element); box-shadow: 0 4px 20px rgba(0, 0, 0, 0.24), 0 1px 4px rgba(0, 0, 0, 0.12); backdrop-filter: blur(8px); }
  .rc-selectionbar-dot { width: 7px; height: 7px; border-radius: 50%; background: var(--accent-green); animation: breathe 1.6s ease-in-out infinite; flex-shrink: 0; }
  @keyframes breathe { 50% { opacity: 0.35; } }
  .rc-selectionbar-text { font-size: 12px; color: var(--text-primary); display: flex; align-items: baseline; gap: 6px; margin-right: 4px; white-space: nowrap; }
  .rc-selectionbar-count { font-size: 11px; color: var(--text-tertiary); }
  .rc-pill-btn { display: inline-flex; align-items: center; gap: 5px; height: 28px; padding: 0 12px; border-radius: 7px; font-size: 11.5px; font-weight: 500; cursor: pointer; transition: color 120ms ease, background 120ms ease, border-color 120ms ease, transform 100ms ease; white-space: nowrap; }
  .rc-pill-btn:active { transform: scale(0.97); }
  .rc-pill-btn.ghost { color: var(--text-secondary); border: 1px solid var(--border-subtle); background: transparent; }
  .rc-pill-btn.ghost:hover { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element-hover); }
  .rc-pill-btn.primary { color: var(--bg-stage); background: var(--text-primary); border: 1px solid var(--text-primary); }
  .rc-pill-btn.primary:hover { opacity: 0.9; }
  .rc-selectionbar kbd { font-size: 10px; opacity: 0.6; margin-left: 2px; }
  .rc-selection-chips { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; padding: 2px 2px 4px; }
  .rc-selection-label { font-size: 11px; color: var(--text-tertiary); font-weight: 500; margin-right: 2px; }
  .rc-group-chip { display: inline-flex; align-items: center; gap: 6px; height: 24px; padding: 0 6px 0 9px; border-radius: 6px; border: 1px solid color-mix(in srgb, var(--accent-green) 40%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); font-size: 11px; color: var(--text-primary); }
  .rc-chip-dot { width: 5px; height: 5px; border-radius: 50%; background: var(--accent-green); flex-shrink: 0; }
  .rc-chip-text { max-width: 160px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .rc-chip-remove { display: inline-flex; align-items: center; justify-content: center; width: 15px; height: 15px; border-radius: 3px; color: var(--text-tertiary); cursor: pointer; transition: color 100ms ease, background 100ms ease; }
  .rc-chip-remove:hover { color: var(--accent-red); background: color-mix(in srgb, var(--accent-red) 15%, transparent); }
  .rc-chip-add { display: inline-flex; align-items: center; gap: 4px; height: 24px; padding: 0 8px; border-radius: 6px; border: 1px dashed var(--border-default); background: transparent; color: var(--text-tertiary); font-size: 11px; cursor: pointer; transition: color 100ms ease, border-color 100ms ease; }
  .rc-chip-add:hover { color: var(--text-primary); border-color: var(--text-secondary); }
  .rc-group:active { transform: scale(0.995); }
  .rc-group:focus-visible { outline: none; box-shadow: 0 0 0 1.5px var(--border-focus); }
  .rc-group-activity { width: 6px; height: 6px; border-radius: 50%; background: var(--border-default); }
  .rc-group-main { display: flex; flex-direction: column; gap: 1px; min-width: 0; }
  .rc-group-name { display: flex; align-items: baseline; gap: 8px; min-width: 0; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; font-size: 12.5px; font-weight: 500; color: var(--text-primary); }
  .rc-group-kind { flex-shrink: 0; font-size: 10px; font-weight: 500; color: var(--text-tertiary); }
  .rc-group-path { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; font-size: 10.5px; color: var(--text-tertiary); }
  .rc-group-meter { height: 3px; border-radius: 9999px; background: var(--border-subtle); overflow: hidden; }
  .rc-group-meter > span { display: block; height: 100%; border-radius: inherit; background: var(--text-tertiary); transition: width 300ms var(--ease-snappy), background 100ms ease; }
  .rc-group:hover .rc-group-meter > span { background: var(--text-secondary); }
  .rc-group-stat { display: flex; flex-direction: column; align-items: flex-end; font-size: 12px; color: var(--text-primary); font-variant-numeric: tabular-nums; line-height: 1.2; }
  .rc-group-stat small { font-family: var(--font-ui-sans, sans-serif); font-size: 10px; color: var(--text-tertiary); }
  .rc-group-stat.age { color: var(--text-tertiary); }
  .rc-groups-divider { height: 1px; margin: 4px 12px; background: var(--border-subtle); }
  @media (max-width: 720px) { .rc-group { grid-template-columns: 10px minmax(0, 1fr) 64px 44px; } .rc-group-meter, .rc-group-stat.streams { display: none; } }
</style>
