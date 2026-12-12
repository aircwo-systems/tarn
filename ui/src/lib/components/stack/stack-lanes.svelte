<script lang="ts">
  import { ArrowSquareOutIcon, CaretRightIcon, MagnifyingGlassIcon, PushPinIcon, XIcon } from "phosphor-svelte";
  import type { NodeKind } from "#lib/components/topology/types";
  import { handleStackSearchKey, KIND_LABEL, KIND_TAB, kindVar, type StackGroup } from "./stack-model";

  let { groups, onNavigate = (_tab: string) => {}, detail = false }: {
    groups: StackGroup[]; onNavigate?: (tab: string) => void; detail?: boolean;
  } = $props();

  const COLUMNS: { title: string; kinds: NodeKind[] }[] = [
    { title: "Entry", kinds: ["gateway", "eventbridge", "bucket", "topic"] },
    { title: "Queue", kinds: ["queue"] },
    { title: "Compute", kinds: ["function"] },
    { title: "Data", kinds: ["dynamodb"] },
    { title: "Cache · External", kinds: ["extension", "infra"] },
    { title: "Secrets", kinds: ["secret"] },
  ];
  const SHARED_FROM = 4, NODE_H = 28, PITCH = 36, LANE_HEAD = 34, LANE_PAD = 12, LANE_GAP = 10, COLLAPSED_H = 34, GUTTER = 44, RADIUS = 7, SHELF_MAX = 2, SHARED_W = 188, NODE_MAX = 268;
  const SHARED_ORDER: NodeKind[] = ["infra", "extension", "secret"];
  const COLLAPSE_KEY = "tarn-ui-stack-collapsed";
  const colOf = (kind: NodeKind) => COLUMNS.findIndex((c) => c.kinds.includes(kind));

  type Placed = { id: string; kind: NodeKind; label: string; sub: string; col: number; y: number; lanes: Set<string> };
  type Link = { id: string; from: string; to: string; lane: string };
  type Lane = { id: string; title: string; y: number; h: number; collapsed: boolean; kinds: [NodeKind, number][]; total: number };
  type ShelfNode = { id: string; kind: NodeKind; label: string; sub: string };
  type Shelf = { id: string; title: string; nodes: ShelfNode[]; shared: ShelfNode[]; kinds: [NodeKind, number][] };

  function readCollapsed(): Set<string> {
    try { const raw = localStorage.getItem(COLLAPSE_KEY); return new Set(raw ? (JSON.parse(raw) as string[]) : ["loose"]); }
    catch { return new Set(["loose"]); }
  }
  let collapsed = $state<Set<string>>(readCollapsed());
  const saveCollapsed = (next: Set<string>) => { collapsed = next; localStorage.setItem(COLLAPSE_KEY, JSON.stringify([...next])); };
  const toggle = (id: string) => { const n = new Set(collapsed); if (!n.delete(id)) n.add(id); saveCollapsed(n); };

  let width = $state(0), hoverNode = $state<string | null>(null), hoverLane = $state<string | null>(null);
  let pinned = $state<string | null>(null), query = $state(""), searchEl = $state<HTMLInputElement | null>(null);

  const usedCols = $derived.by(() => {
    const used = new Set<number>();
    for (const g of groups) for (const r of g.rows) used.add(colOf(r.node.kind));
    return [...used].filter((c) => c >= 0).sort((a, b) => a - b);
  });

  const layout = $derived.by(() => {
    const nodes = new Map<string, Placed>(), links: Link[] = [], lanes: Lane[] = [], shelf: Shelf[] = [], seen = new Set<string>();
    let y = 0;

    for (const g of groups) {
      const kinds = Object.entries(g.kinds) as [NodeKind, number][];
      const total = kinds.reduce((n, [, c]) => n + c, 0);
      const ownRows = g.rows.filter((r) => colOf(r.node.kind) < SHARED_FROM);
      const addShared = (row: (typeof g.rows)[number]) => {
        const col = colOf(row.node.kind);
        const node = nodes.get(row.node.id) ?? { id: row.node.id, kind: row.node.kind, label: row.node.fullLabel ?? row.node.label, sub: row.node.sub, col, y: 0, lanes: new Set<string>() };
        node.lanes.add(g.id);
        nodes.set(row.node.id, node);
      };
      if (!detail && !collapsed.has(g.id) && g.id !== "loose" && ownRows.length && ownRows.length <= SHELF_MAX) {
        for (const r of g.rows) if (colOf(r.node.kind) >= SHARED_FROM) addShared(r);
        const toShelf = (r: (typeof g.rows)[number]) => ({ id: r.node.id, kind: r.node.kind, label: r.node.fullLabel ?? r.node.label, sub: r.node.sub });
        shelf.push({
          id: g.id, title: g.title, kinds,
          nodes: ownRows.map(toShelf),
          shared: g.rows.filter((r) => colOf(r.node.kind) >= SHARED_FROM).map(toShelf).sort((a, b) => SHARED_ORDER.indexOf(a.kind) - SHARED_ORDER.indexOf(b.kind) || a.label.localeCompare(b.label)),
        });
        continue;
      }
      if (!detail && collapsed.has(g.id)) {
        for (const r of g.rows) nodes.get(r.node.id)?.lanes.add(g.id);
        lanes.push({ id: g.id, title: g.title, y, h: COLLAPSED_H, collapsed: true, kinds, total });
        y += COLLAPSED_H + LANE_GAP;
        continue;
      }

      const top = y + (detail ? 0 : LANE_HEAD), own: Placed[] = [];
      for (const r of g.rows) {
        const col = colOf(r.node.kind);
        if (col >= SHARED_FROM) { addShared(r); continue; }
        const n: Placed = { id: `${g.id}::${r.node.id}`, kind: r.node.kind, label: r.node.fullLabel ?? r.node.label, sub: r.node.sub, col, y: 0, lanes: new Set([g.id]) };
        own.push(n); nodes.set(n.id, n);
      }
      const key = (i: number) => (colOf(g.rows[i].node.kind) >= SHARED_FROM ? g.rows[i].node.id : `${g.id}::${g.rows[i].node.id}`);
      const push = (from: string, to: string, id: string) => {
        const global = !from.includes("::") && !to.includes("::");
        const lid = global ? `shared:${from}>${to}` : id;
        if (!seen.has(lid)) { seen.add(lid); links.push({ id: lid, from, to, lane: global ? "" : g.id }); }
      };
      g.rows.forEach((row, i) => {
        if (row.parentIndex !== null) push(key(row.parentIndex), key(i), `${g.id}:${row.parentIndex}>${i}`);
        for (const ci of row.refs) push(key(i), key(ci), `${g.id}:${i}>${ci}`);
      });

      const slot = new Map<string, number>();
      let rowsUsed = 1;
      for (const col of [...new Set(own.map((n) => n.col))].sort((a, b) => a - b)) {
        const inCol = own.filter((n) => n.col === col);
        const weight = (n: Placed) => {
          const feeders = links.filter((l) => l.to === n.id && slot.has(l.from)).map((l) => slot.get(l.from)!);
          return feeders.length ? feeders.reduce((s, v) => s + v, 0) / feeders.length : Infinity;
        };
        inCol.map((n, i) => ({ n, w: weight(n), i })).sort((a, b) => a.w - b.w || a.i - b.i).forEach(({ n }, i) => slot.set(n.id, i));
        rowsUsed = Math.max(rowsUsed, inCol.length);
      }
      for (const n of own) n.y = top + slot.get(n.id)! * PITCH;
      const h = (detail ? 0 : LANE_HEAD) + rowsUsed * PITCH - (PITCH - NODE_H) + LANE_PAD;
      lanes.push({ id: g.id, title: g.title, y, h, collapsed: false, kinds, total });
      y += h + LANE_GAP;
    }

    const shared = [...nodes.values()].filter((n) => n.col >= SHARED_FROM);
    for (let pass = 0; pass < 2; pass++) {
      for (const n of shared) {
        const feeders = links.filter((l) => l.to === n.id).map((l) => nodes.get(l.from)!).filter((f) => f && f !== n);
        if (feeders.length) n.y = feeders.reduce((s, f) => s + f.y + NODE_H / 2, 0) / feeders.length - NODE_H / 2;
      }
      for (const col of [SHARED_FROM, SHARED_FROM + 1]) {
        let floor = LANE_HEAD;
        for (const n of shared.filter((x) => x.col === col).sort((a, b) => a.y - b.y || a.label.localeCompare(b.label))) {
          n.y = Math.max(n.y, floor); floor = n.y + PITCH;
        }
      }
    }
    return {
      nodes, links, lanes, shelf,
      height: Math.max(y - LANE_GAP, ...shared.map((n) => n.y + NODE_H + LANE_PAD)),
      railBottom: shared.length ? Math.max(...shared.map((n) => n.y + NODE_H)) + LANE_PAD : 0,
    };
  });

  const colWidths = $derived.by(() => {
    if (!usedCols.length || !width) return new Map<number, number>();
    const sc = usedCols.filter((c) => c >= SHARED_FROM).length, fc = usedCols.length - sc;
    const st = Math.min(sc * SHARED_W, width * 0.34);
    return new Map(usedCols.map((c) => [c, c >= SHARED_FROM ? (sc ? st / sc : 0) : (fc ? (width - st) / fc : 0)]));
  });

  const xStart = (col: number) => { let x = 0; for (const c of usedCols) { if (c === col) break; x += colWidths.get(c) ?? 0; } return x; };
  const xOf = (col: number) => xStart(col) + GUTTER / 2;
  const wOf = (col: number) => Math.max(0, Math.min(NODE_MAX, (colWidths.get(col) ?? 0) - GUTTER));
  const sharedX = $derived(usedCols.some((c) => c >= SHARED_FROM) ? xStart(usedCols.find((c) => c >= SHARED_FROM)!) : width);

  const tracks = $derived.by(() => {
    const buckets = new Map<string, { key: string; y: number }[]>(), trackKey = new Map<string, [string, string]>();
    for (const l of layout.links) {
      const a = layout.nodes.get(l.from), b = layout.nodes.get(l.to);
      if (!a || !b || a.col === b.col || xOf(b.col) < xOf(a.col)) continue;
      const toRail = b.col >= SHARED_FROM && a.col < SHARED_FROM;
      const gap = toRail ? "rail" : `${l.lane}|${a.col}`, key = toRail ? `t:${b.id}` : `s:${a.id}`;
      trackKey.set(l.id, [gap, key]);
      const list = buckets.get(gap) ?? [];
      if (!list.some((t) => t.key === key)) list.push({ key, y: (toRail ? b : a).y });
      buckets.set(gap, list);
    }
    const frac = new Map<string, number>();
    for (const [gap, list] of buckets) {
      list.sort((p, q) => p.y - q.y);
      list.forEach((t, i) => frac.set(`${gap}#${t.key}`, (i + 1) / (list.length + 1)));
    }
    const out = new Map<string, number>();
    for (const [id, [gap, key]] of trackKey) out.set(id, frac.get(`${gap}#${key}`) ?? 0.5);
    return out;
  });

  function route(link: Link, a: Placed, b: Placed): string {
    const x1 = xOf(a.col) + wOf(a.col), y1 = a.y + NODE_H / 2, x2 = xOf(b.col), y2 = b.y + NODE_H / 2;
    if (a.col === b.col) {
      const out = x1 + 12, r = Math.min(RADIUS, Math.abs(y2 - y1) / 2), s = Math.sign(y2 - y1) || 1;
      return `M ${x1} ${y1} H ${out - r} Q ${out} ${y1} ${out} ${y1 + s * r} V ${y2 - s * r} Q ${out} ${y2} ${out - r} ${y2} H ${x1}`;
    }
    if (x2 < x1) {
      const low = Math.max(a.y, b.y) + NODE_H + 10, ax = xOf(a.col) + wOf(a.col) / 2, bx = xOf(b.col) + wOf(b.col) / 2;
      return `M ${ax} ${a.y + NODE_H} C ${ax} ${low} ${bx} ${low} ${bx} ${b.y + NODE_H}`;
    }
    const f = tracks.get(link.id) ?? 0.5, toRail = b.col >= SHARED_FROM && a.col < SHARED_FROM;
    const mid = (toRail ? sharedX - GUTTER / 2 : x1) + (GUTTER - 4) * f + (toRail ? 0 : 2);
    if (!toRail && usedCols.indexOf(b.col) - usedCols.indexOf(a.col) > 1) {
      const cy = b.y - (PITCH - NODE_H) / 2, mid2 = x2 - 6;
      const r1 = Math.max(0, Math.min(RADIUS, Math.abs(cy - y1) / 2)), r2 = Math.max(0, Math.min(RADIUS, Math.abs(y2 - cy) / 2, 6)), s1 = Math.sign(cy - y1) || 1;
      return `M ${x1} ${y1} H ${mid - r1} Q ${mid} ${y1} ${mid} ${y1 + s1 * r1} V ${cy - s1 * r1} Q ${mid} ${cy} ${mid + r1} ${cy} H ${mid2 - r2} Q ${mid2} ${cy} ${mid2} ${cy + r2} V ${y2 - r2} Q ${mid2} ${y2} ${mid2 + r2} ${y2} H ${x2}`;
    }
    const dy = y2 - y1;
    if (Math.abs(dy) < 1) return `M ${x1} ${y1} H ${x2}`;
    const r = Math.max(0, Math.min(RADIUS, Math.abs(dy) / 2, mid - x1, x2 - mid)), s = Math.sign(dy);
    return `M ${x1} ${y1} H ${mid - r} Q ${mid} ${y1} ${mid} ${y1 + s * r} V ${y2 - s * r} Q ${mid} ${y2} ${mid + r} ${y2} H ${x2}`;
  }

  const activeNode = $derived(pinned && layout.nodes.has(pinned) ? pinned : hoverNode);
  const matches = $derived.by(() => {
    const q = query.trim().toLowerCase();
    if (!q) return null;
    const ids = new Set<string>(), lanes = new Set<string>();
    for (const n of layout.nodes.values()) {
      if (!`${n.label} ${n.sub ?? ""} ${KIND_LABEL[n.kind]}`.toLowerCase().includes(q)) continue;
      ids.add(n.id);
      if (n.col < SHARED_FROM) for (const l of n.lanes) lanes.add(l);
    }
    for (const card of layout.shelf) for (const n of card.nodes) {
      if (!`${n.label} ${n.sub ?? ""} ${KIND_LABEL[n.kind]}`.toLowerCase().includes(q)) continue;
      ids.add(n.id); lanes.add(card.id);
    }
    return { ids, lanes };
  });

  const shelfIds = $derived(new Set(layout.shelf.map((c) => c.id)));
  const collapsible = $derived(groups.filter((g) => !shelfIds.has(g.id)));
  const allCollapsed = $derived(collapsible.length > 0 && collapsible.every((g) => collapsed.has(g.id)));
  const toggleAll = () => saveCollapsed(allCollapsed ? new Set() : new Set(collapsible.map((g) => g.id)));

  function walk(start: string, dir: "from" | "to", edges: Set<string>, nodeIds: Set<string>) {
    const other = dir === "from" ? "to" : "from", queue = [start];
    while (queue.length) {
      const id = queue.pop()!;
      for (const l of layout.links) {
        if (l[dir] !== id || edges.has(l.id)) continue;
        edges.add(l.id); nodeIds.add(l[other]);
        if (layout.nodes.get(l[other])?.id.includes("::") || l[other] === start) queue.push(l[other]);
      }
    }
  }

  const focus = $derived.by(() => {
    if (activeNode) {
      const edges = new Set<string>(), nodeIds = new Set([activeNode]), lanes = new Set<string>();
      walk(activeNode, "from", edges, nodeIds); walk(activeNode, "to", edges, nodeIds);
      for (const id of nodeIds) for (const lane of layout.nodes.get(id)?.lanes ?? []) if (id.includes("::") || id === activeNode) lanes.add(lane);
      return { edges, nodeIds, lanes };
    }
    if (hoverLane) {
      const inLane = (id: string) => layout.nodes.get(id)?.lanes.has(hoverLane!) ?? false;
      const edges = new Set(layout.links.filter((l) => l.lane === hoverLane || (!l.lane && inLane(l.from) && inLane(l.to))).map((l) => l.id));
      const nodeIds = new Set<string>();
      for (const n of layout.nodes.values()) if (n.lanes.has(hoverLane)) nodeIds.add(n.id);
      return { edges, nodeIds, lanes: new Set([hoverLane]) };
    }
    return null;
  });

  const hovered = $derived(activeNode ? layout.nodes.get(activeNode) : null);
  const neighbours = $derived.by(() => {
    if (!pinned) return null;
    const up: Placed[] = [], down: Placed[] = [];
    for (const l of layout.links) {
      if (l.to === pinned) { const n = layout.nodes.get(l.from); if (n && !up.includes(n)) up.push(n); }
      if (l.from === pinned) { const n = layout.nodes.get(l.to); if (n && !down.includes(n)) down.push(n); }
    }
    return { up, down };
  });
</script>

<svelte:window onkeydown={(e) => handleStackSearchKey(e, () => query, () => (query = ""), () => searchEl?.focus(), () => (pinned = null))} />

<div class="lanes-view">
  <div class="toolbar">
    <label class="search" class:active={query}>
      <MagnifyingGlassIcon size={12} />
      <input bind:this={searchEl} bind:value={query} type="search" placeholder="Find a resource" spellcheck="false" aria-label="Find a resource" />
      {#if query}<button type="button" class="clear" onclick={() => (query = "")} aria-label="Clear search"><XIcon size={10} weight="bold" /></button>{:else}<kbd>/</kbd>{/if}
    </label>
    {#if matches}<span class="hits">{matches.ids.size} match{matches.ids.size === 1 ? "" : "es"} in {matches.lanes.size} stack{matches.lanes.size === 1 ? "" : "s"}</span>{/if}
    {#if !detail}<button type="button" class="ghost" onclick={toggleAll}>{allCollapsed ? "Expand all" : "Collapse all"}</button>{/if}
  </div>

  {#if pinned && hovered && neighbours}
    <div class="inspector">
      <span class="pin" aria-hidden="true"><PushPinIcon size={11} weight="fill" /></span>
      <span class="ins-kind" style:--c={kindVar(hovered.kind)}>{KIND_LABEL[hovered.kind]}</span>
      <span class="ins-name">{hovered.label}</span>
      {#if hovered.sub}<span class="ins-sub">{hovered.sub}</span>{/if}
      <div class="ins-rel">
        {#each [["Upstream", neighbours.up], ["Downstream", neighbours.down]] as const as [label, list] (label)}
          {#if list.length}
            <span class="rel-label">{label}</span>
            {#each list as n (n.id)}<button type="button" class="rel" style:--c={kindVar(n.kind)} onclick={() => (pinned = n.id)}>{n.label}</button>{/each}
          {/if}
        {/each}
      </div>
      {#if KIND_TAB[hovered.kind]}
        <button type="button" class="ghost open" onclick={() => onNavigate(KIND_TAB[hovered.kind]!)}>Open in {KIND_TAB[hovered.kind]?.replace(/^./, (c) => c.toUpperCase())}<ArrowSquareOutIcon size={11} /></button>
      {/if}
      <button type="button" class="ghost" onclick={() => (pinned = null)} aria-label="Unpin"><XIcon size={11} weight="bold" /></button>
    </div>
  {/if}

  <div class="cols-head" style:grid-template-columns={usedCols.map((c) => `${colWidths.get(c) ?? 0}px`).join(" ")}>
    {#each usedCols as c, i (c)}<span class:shared={c >= SHARED_FROM}><em>{String(i + 1).padStart(2, "0")}</em>{COLUMNS[c].title}</span>{/each}
  </div>

  <div class="canvas" bind:clientWidth={width} style:height="{layout.height}px">
    {#if width}
      {#if layout.railBottom}<div class="rail" style:left="{sharedX}px" style:height="{layout.railBottom}px"></div>{/if}
      {#each layout.lanes as lane, li (lane.id)}
        <div class="lane" class:bare={detail} class:collapsed={lane.collapsed} class:dim={focus && !focus.lanes.has(lane.id)} class:faint={matches && !matches.lanes.has(lane.id)} style:top="{lane.y}px" style:height="{lane.h}px" style:width="{sharedX - 8}px" style:--i={li} role="presentation" onmouseenter={() => (hoverLane = lane.id)} onmouseleave={() => (hoverLane = null)}>
          {#if !detail}
            <button type="button" class="lane-head" onclick={() => toggle(lane.id)} aria-expanded={!lane.collapsed}>
              <span class="caret"><CaretRightIcon size={10} weight="bold" /></span>
              <span class="lane-title" title={lane.title}>{lane.title}</span>
              <span class="mix" aria-hidden="true">{#each lane.kinds as [kind, n] (kind)}<span style:flex-grow={n} style:background={kindVar(kind)}></span>{/each}</span>
              <span class="lane-count">{lane.total}</span>
              {#if !pinned && hovered && hovered.lanes.has(lane.id) && hovered.id.includes("::")}
                <span class="peek" style:--c={kindVar(hovered.kind)}>
                  <span class="peek-kind">{KIND_LABEL[hovered.kind]}</span>
                  <span class="peek-name">{hovered.label}</span>
                  {#if hovered.sub}<span>{hovered.sub}</span>{/if}
                  {#if focus}<span>{focus.nodeIds.size - 1} linked</span>{/if}
                </span>
              {:else if lane.collapsed}
                <span class="lane-summary">{#each lane.kinds as [kind, n] (kind)}<span style:--c={kindVar(kind)}>{n} {KIND_LABEL[kind]}</span>{/each}</span>
              {/if}
            </button>
          {/if}
        </div>
      {/each}

      <svg width={width} height={layout.height} aria-hidden="true">
        {#each layout.links as link (link.id)}
          {@const a = layout.nodes.get(link.from)}
          {@const b = layout.nodes.get(link.to)}
          {#if a && b}<path d={route(link, a, b)} class:shared={b.col >= SHARED_FROM} class:dim={focus && !focus.edges.has(link.id)} class:lit={focus?.edges.has(link.id)} style:stroke={kindVar(a.kind)} />{/if}
        {/each}
      </svg>

      {#each [...layout.nodes.values()] as node (node.id)}
        {#if node.col < SHARED_FROM || [...node.lanes].some((l) => !collapsed.has(l))}
          <button type="button" class="node" class:shared={node.col >= SHARED_FROM} class:hot={hoverNode === node.id} class:dim={focus && !focus.nodeIds.has(node.id)} class:faint={matches && !matches.ids.has(node.id)} class:hit={matches?.ids.has(node.id)} class:pinned={pinned === node.id} style:--c={kindVar(node.kind)} style:left="{xOf(node.col)}px" style:top="{node.y}px" style:width="{wOf(node.col)}px" onmouseenter={() => (hoverNode = node.id)} onmouseleave={() => (hoverNode = null)} onfocus={() => (hoverNode = node.id)} onblur={() => (hoverNode = null)} onclick={() => (pinned = pinned === node.id ? null : node.id)}>
            <span class="name">{node.label}</span>
            {#if node.lanes.size > 1}<span class="count">×{node.lanes.size}</span>{:else}<span class="kind">{KIND_LABEL[node.kind]}</span>{/if}
          </button>
        {/if}
      {/each}
    {/if}
  </div>

  {#if layout.shelf.length}
    <div class="shelf">
      <span class="shelf-label">Small stacks</span>
      <div class="shelf-grid">
        {#each layout.shelf as card (card.id)}
          <div class="card" class:dim={focus && !focus.lanes.has(card.id)} class:faint={matches && !matches.lanes.has(card.id)} role="presentation" onmouseenter={() => (hoverLane = card.id)} onmouseleave={() => (hoverLane = null)}>
            <span class="card-title" title={card.title}>{card.title}</span>
            <div class="chips">
              {#each card.nodes as n, i (n.id)}
                {#if i > 0}<span class="arrow" aria-hidden="true">→</span>{/if}
                <button type="button" class="chip" class:faint={matches && !matches.ids.has(n.id)} style:--c={kindVar(n.kind)} title="{KIND_LABEL[n.kind]} · {n.label}" onclick={() => KIND_TAB[n.kind] && onNavigate(KIND_TAB[n.kind]!)}>{n.label}</button>
              {/each}
              {#if card.shared.length}
                <span class="arrow" aria-hidden="true">→</span>
                {#each card.shared.slice(0, 2) as n (n.id)}
                  <button type="button" class="chip shared" class:faint={matches && !matches.ids.has(n.id)} style:--c={kindVar(n.kind)} title="{KIND_LABEL[n.kind]} · {n.label}" onmouseenter={() => (hoverNode = n.id)} onmouseleave={() => (hoverNode = null)} onclick={() => (pinned = pinned === n.id ? null : n.id)}>{n.label}</button>
                {/each}
                {#if card.shared.length > 2}<span class="card-shared">+{card.shared.length - 2}</span>{/if}
              {/if}
            </div>
          </div>
        {/each}
      </div>
    </div>
  {/if}
</div>

<style>
  .lanes-view { display: flex; flex-direction: column; gap: 10px; }
  .cols-head { display: grid; border-bottom: 1px solid var(--border-subtle); }
  .cols-head span { display: flex; align-items: baseline; gap: 6px; padding: 0 22px 7px; font: 10px var(--font-mono, ui-monospace, monospace); letter-spacing: 0.05em; text-transform: uppercase; color: var(--text-secondary); }
  .cols-head em { font-style: normal; color: var(--text-tertiary); opacity: 0.6; }
  .cols-head span.shared { color: color-mix(in srgb, var(--color-chart-2) 75%, var(--text-secondary)); }
  .canvas { position: relative; }
  .rail { position: absolute; top: 0; right: 0; border-radius: 8px; border: 1px dashed color-mix(in srgb, var(--color-chart-2) 25%, var(--border-subtle)); background: repeating-linear-gradient(135deg, transparent 0 7px, color-mix(in srgb, var(--color-chart-2) 4%, transparent) 7px 8px), color-mix(in srgb, var(--color-chart-2) 2%, transparent); }
  .lane { position: absolute; left: 0; border: 1px solid transparent; border-radius: 8px; transition: opacity 160ms ease, background 160ms ease, height 220ms var(--ease-snappy); animation: laneIn 240ms var(--ease-snappy) both; animation-delay: calc(var(--i) * 30ms); }
  .lane:hover { background: var(--bg-element-hover); }
  .lane.bare { background: none; }
  @keyframes laneIn { from { opacity: 0; transform: translateY(3px); } }
  .lane-head { display: flex; align-items: center; gap: 8px; width: 100%; height: 32px; padding: 0 12px 0 8px; text-align: left; border-radius: 8px; }
  .caret { display: inline-flex; color: var(--text-tertiary); transform: rotate(90deg); transition: transform 180ms var(--ease-snappy), color 120ms ease; }
  .collapsed .caret { transform: rotate(0deg); }
  .lane-head:hover .caret, .clear:hover { color: var(--text-primary); }
  .lane-head:focus-visible { outline: 1px solid var(--border-focus); outline-offset: -1px; }
  .lane-title, .card-title { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-weight: 600; color: var(--text-primary); }
  .lane-title { font-size: 12px; }
  .card-title { font-size: 11.5px; }
  .mix { display: flex; flex-shrink: 0; gap: 1px; width: 56px; height: 4px; border-radius: 2px; overflow: hidden; opacity: 0.8; }
  .mix span { min-width: 3px; }
  .lane-count { flex-shrink: 0; font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .lane-summary { display: flex; gap: 10px; min-width: 0; margin-left: auto; overflow: hidden; }
  .lane-summary span { flex-shrink: 0; padding-left: 6px; border-left: 2px solid var(--c); font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); white-space: nowrap; }
  svg { position: absolute; inset: 0; overflow: visible; pointer-events: none; }
  path { fill: none; stroke-width: 1.4; stroke-linecap: round; opacity: 0.92; transition: opacity 160ms ease, stroke-width 160ms ease; }
  path.shared { stroke-dasharray: 1 4; opacity: 0.82; }
  path.lit { opacity: 1; stroke-width: 1.6; stroke-dasharray: 6 5; animation: flow 900ms linear infinite; }
  path.dim { opacity: 0.12; }
  @keyframes flow { to { stroke-dashoffset: -22; } }
  .node { position: absolute; height: 28px; display: flex; align-items: center; gap: 8px; padding: 0 9px 0 11px; border: 1px solid color-mix(in srgb, var(--c) 88%, var(--bg-stage)); border-radius: 7px; background: var(--bg-stage); text-align: left; transition: opacity 160ms ease, border-color 120ms ease, background 120ms ease, transform 160ms var(--ease-snappy); }
  .node:hover, .node.hot { border-color: color-mix(in srgb, var(--c) 70%, transparent); background: color-mix(in srgb, var(--c) 9%, var(--bg-stage)); }
  .node:active { transform: scale(0.98); }
  .node:focus-visible { outline: 1px solid var(--border-focus); outline-offset: 2px; }
  .node.shared, .chip.shared { border-style: dashed; }
  .name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 11.5px; color: var(--text-primary); }
  .kind, .count { flex-shrink: 0; font: 9.5px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .count, .card-shared { color: var(--color-chart-2); }
  .dim { opacity: 0.25; }
  .faint { opacity: 0.22; }
  .peek { display: flex; align-items: baseline; gap: 10px; min-width: 0; margin-left: auto; overflow: hidden; white-space: nowrap; font: 10.5px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); animation: peekIn 140ms var(--ease-snappy) both; }
  @keyframes peekIn { from { opacity: 0; transform: translateX(3px); } }
  .peek-kind, .ins-kind, .rel-label { font: 9.5px var(--font-mono, ui-monospace, monospace); letter-spacing: 0.05em; text-transform: uppercase; }
  .peek-kind, .ins-kind { color: var(--c); }
  .peek-name { font: 600 11.5px var(--font-sans, inherit); color: var(--text-primary); overflow: hidden; text-overflow: ellipsis; }
  .toolbar { display: flex; align-items: center; gap: 10px; }
  .search { display: flex; align-items: center; gap: 7px; height: 26px; padding: 0 8px; border-radius: 7px; border: 1px solid var(--border-subtle); color: var(--text-tertiary); transition: border-color 140ms ease, color 140ms ease; }
  .search:focus-within, .search.active { border-color: var(--border-focus); color: var(--text-secondary); }
  .search input { width: 180px; background: none; border: 0; outline: none; font-size: 11.5px; color: var(--text-primary); }
  .search input::placeholder { color: var(--text-tertiary); }
  .search input::-webkit-search-cancel-button { display: none; }
  kbd { padding: 0 4px; border: 1px solid var(--border-subtle); border-radius: 4px; font: 9.5px/14px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .clear, .pin { display: inline-flex; color: var(--text-tertiary); }
  .hits, .ins-sub { font: 10.5px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .ghost { display: inline-flex; align-items: center; gap: 5px; height: 26px; padding: 0 9px; border-radius: 7px; border: 1px solid var(--border-subtle); font-size: 11.5px; color: var(--text-secondary); transition: border-color 120ms ease, color 120ms ease; }
  .toolbar .ghost, .inspector .open { margin-left: auto; }
  .ghost:hover { border-color: var(--border-focus); color: var(--text-primary); }
  .inspector { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 10px; padding: 8px 10px; border: 1px solid color-mix(in srgb, var(--text-primary) 14%, transparent); border-radius: 8px; background: var(--bg-stage); animation: insIn 160ms var(--ease-snappy) both; }
  @keyframes insIn { from { opacity: 0; transform: translateY(-3px); } }
  .ins-name { font-size: 12.5px; font-weight: 600; color: var(--text-primary); }
  .ins-rel { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
  .rel-label { color: var(--text-tertiary); }
  .rel-label:not(:first-child) { margin-left: 6px; }
  .rel, .chip { border-radius: 5px; border: 1px solid color-mix(in srgb, var(--c) 85%, var(--bg-stage)); font-size: 11px; color: var(--text-secondary); transition: border-color 120ms ease, color 120ms ease; }
  .rel { height: 20px; padding: 0 7px; }
  .chip { max-width: 100%; padding: 0 8px; height: 21px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .rel:hover, .chip:hover { border-color: color-mix(in srgb, var(--c) 70%, transparent); color: var(--text-primary); }
  .node.hit { border-color: color-mix(in srgb, var(--c) 60%, transparent); }
  .node.pinned { border-color: color-mix(in srgb, var(--c) 80%, transparent); background: color-mix(in srgb, var(--c) 12%, var(--bg-stage)); }
  .shelf { display: flex; flex-direction: column; gap: 8px; padding-top: 2px; }
  .shelf-label { font: 10px var(--font-mono, ui-monospace, monospace); letter-spacing: 0.05em; text-transform: uppercase; color: var(--text-tertiary); }
  .shelf-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 8px; }
  .card { display: flex; flex-direction: column; gap: 7px; min-height: 64px; padding: 9px 11px 10px; border: 1px solid var(--border-subtle); border-radius: 8px; background: var(--bg-stage); transition: opacity 160ms ease, border-color 160ms ease; }
  .card:hover { border-color: color-mix(in srgb, var(--text-primary) 16%, transparent); }
  .chips { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
  .arrow { font-size: 10px; color: var(--text-tertiary); }
  .card-shared { font: 10px var(--font-mono, ui-monospace, monospace); }
  @media (prefers-reduced-motion: reduce) { .lane, .peek, .inspector { animation: none; } path.lit { animation: none; stroke-dasharray: none; } }
</style>
