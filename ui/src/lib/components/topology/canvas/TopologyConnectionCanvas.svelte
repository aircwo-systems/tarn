<script lang="ts">
  import { onMount, untrack } from "svelte";
  import { MagnifyingGlassMinusIcon, MagnifyingGlassPlusIcon } from "phosphor-svelte";
  import { Canvas, type CanvasResizeEvent } from "svelte-canvas";
  import Button from "#lib/components/ui/button/button.svelte";
  import * as ContextMenu from "#lib/components/ui/context-menu/index.js";
  import type { RequestTrace } from "#lib/types";
  import { getDashboard } from "#lib/state.svelte";
  import { getTopologyNodeConfigTab, getTopologyNodeSupportedSizes, getTopologyNodeViews } from "../registry";
  import type { ConnectionNode, NodeSide, NodeSize, NodeView } from "../types";
  import {
    applyPreviewNodePositions, clampViewportTransform, CONNECTION_CANVAS,
    computeViewportTransform, findNodeAt, findSectionHeaderAt, framesCollide,
    hoverFocusState, nodeBounds, onNodeToggle, resolveSnappedNodePosition,
    viewportToCanvasPoint, type InfraNodePosition, type NodeOverride,
    type TopologyGraphModel, type TopologySection, type ViewportTransform,
  } from "../topology-connection-model";
  import { readTopologyCanvasPalette, type TopologyCanvasPalette } from "../topology-canvas-theme";
  import TopologyCanvasBackgroundLayer from "./TopologyCanvasBackgroundLayer.svelte";
  import TopologyCanvasEdgeLayer from "./TopologyCanvasEdgeLayer.svelte";
  import TopologyCanvasMiniMap from "./TopologyCanvasMiniMap.svelte";
  import TopologyCanvasNodeLayer from "./TopologyCanvasNodeLayer.svelte";

  type Pos = InfraNodePosition;
  export interface TopologyNodeHoverPayload { node: ConnectionNode; clientX: number; clientY: number; }

  let {
    model, selectedTrace = null, canvasExpanded = false, panEnabled = false, bare = false,
    viewportResetToken = 0, onGatewayClick = () => {}, onNodeHover = () => {}, onNodeLeave = () => {},
    onNodePositionChange = () => {}, onNodeOverrideChange = () => {},
    onSectionOrderChange = () => {}, onSectionMove = () => {}, onNavigate = () => {},
  }: {
    model: TopologyGraphModel; selectedTrace?: RequestTrace | null;
    canvasExpanded?: boolean; panEnabled?: boolean; bare?: boolean; viewportResetToken?: number;
    onGatewayClick?: (id: string) => void; onNodeHover?: (payload: TopologyNodeHoverPayload) => void;
    onNodeLeave?: () => void; onNavigate?: (tab: string) => void;
    onNodePositionChange?: (id: string, kind: ConnectionNode["kind"], position: Pos) => void;
    onNodeOverrideChange?: (id: string, override: NodeOverride) => void;
    onSectionOrderChange?: (sectionId: string, keys: string[]) => void;
    onSectionMove?: (sectionId: string, offset: Pos) => void;
  } = $props();

  type DragInteraction = {
    kind: "infra"; pointerId: number; anchorNodeId: string; anchorNodeKind: ConnectionNode["kind"];
    dragKeys: string[]; startClientX: number; startClientY: number;
    originPositions: Record<string, Pos>; latestPositions: Record<string, Pos>;
    dragging: boolean; section?: TopologySection; tangled?: boolean;
    reorder?: { section: TopologySection; order: string[]; slots: Pos[] };
  };
  type PressInteraction = {
    kind: "press"; pointerId: number; targetNodeId: string | null; targetNodeKind: ConnectionNode["kind"] | null;
    startClientX: number; startClientY: number; lastClientX: number; lastClientY: number; moved: boolean;
  };
  type PointerInteraction = { kind: "idle" } | DragInteraction | PressInteraction;

  const DRAG_THRESHOLD_PX = 6, DRAG_SETTLE_DELAY_MS = 1200, KEYBOARD_PAN_STEP = 96;
  const ZOOM_STEP = 1.14, TRACKPAD_ZOOM_SENSITIVITY = 0.0025;
  const PLACEMENT_FLASHES = 3, PLACEMENT_DURATION_MS = 1320;
  const SIDES: Array<[NodeSide, string]> = [["left", "← Left"], ["right", "→ Right"], ["top", "↑ Top"], ["bottom", "↓ Bottom"]];
  const SIZES: Array<[NodeSize, string]> = [["small", "Small"], ["medium", "Medium"], ["large", "Large"]];

  let viewportWidth = $state<number>(CONNECTION_CANVAS.width), viewportHeight = $state<number>(CONNECTION_CANVAS.height);
  let hoveredNodeId = $state<string | null>(null), viewportDirty = $state(false);
  let canvasContainer = $state<HTMLDivElement | null>(null), canvasVisible = $state(false), pageVisible = $state(true);
  let pointerInteraction = $state<PointerInteraction>({ kind: "idle" }), appliedViewportResetToken = $state(0);
  let placementConfirmation = $state<{ nodeKeys: string[]; startedAt: number; flashes: number; durationMs: number } | null>(null);
  let selectedNodeKeys = $state<Set<string>>(new Set()), redraw = $state<() => void>(() => {});
  let palette = $state<TopologyCanvasPalette>(readTopologyCanvasPalette()), contextMenuKey = $state<string | null>(null);
  let hoveredHeader = $state(false), menuOpen = $state(false), hoveredToggle = $state(false);
  let viewportTransform = $state<ViewportTransform>(
    computeViewportTransform(CONNECTION_CANVAS.width, CONNECTION_CANVAS.height, {
      canvasWidth: untrack(() => model.canvasSize.width),
      canvasHeight: untrack(() => model.canvasSize.height),
    }),
  );
  let dragSettleTimer: ReturnType<typeof window.setTimeout> | null = null;
  let placementTimer: ReturnType<typeof window.setTimeout> | null = null;
  let hoverFrame: number | null = null;
  let pendingHoverPointer: { clientX: number; clientY: number } | null = null;
  let captor: Element | null = null;

  const dashboard = getDashboard();
  const nodeKey = (kind: ConnectionNode["kind"], id: string) => `${kind}:${id}`;
  const parseNodeKey = (key: string): { kind: ConnectionNode["kind"]; id: string } | null => {
    const i = key.indexOf(":");
    const id = i === -1 ? "" : key.slice(i + 1);
    return id ? { kind: key.slice(0, i) as ConnectionNode["kind"], id } : null;
  };
  const isEditableTarget = (t: EventTarget | null) =>
    t instanceof HTMLElement && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName));
  const dragMovedEnough = (i: DragInteraction | PressInteraction, e: PointerEvent) =>
    Math.abs(e.clientX - i.startClientX) >= DRAG_THRESHOLD_PX || Math.abs(e.clientY - i.startClientY) >= DRAG_THRESHOLD_PX;

  const contextMenuNode = $derived(contextMenuKey ? (model.nodeByGraphKey.get(contextMenuKey) ?? null) : null);
  const contextMenuViews = $derived(contextMenuNode ? getTopologyNodeViews(contextMenuNode.kind, contextMenuNode.size ?? "small") : []);
  const contextMenuConfigTab = $derived(contextMenuNode ? getTopologyNodeConfigTab(contextMenuNode.kind) : null);
  const contextMenuSupportedSizes = $derived(contextMenuNode ? getTopologyNodeSupportedSizes(contextMenuNode.kind) : []);
  const contextMenuRedisTarget = $derived(
    (dashboard.data?.config?.redisViewerEnabled ?? false) &&
      contextMenuNode?.kind === "infra" &&
      (contextMenuNode.id.startsWith("redis-") || contextMenuNode.id.startsWith("rediss-"))
      ? contextMenuNode.id : null,
  );
  const baselineViewport = $derived(
    computeViewportTransform(viewportWidth, viewportHeight, {
      expanded: canvasExpanded, canvasWidth: model.canvasSize.width, canvasHeight: model.canvasSize.height,
    }),
  );
  const hoverFocus = $derived(hoverFocusState(model, hoveredNodeId));
  const activeDragKeys = $derived(
    pointerInteraction.kind === "infra" && pointerInteraction.dragging
      ? pointerInteraction.reorder
        ? [nodeKey(pointerInteraction.anchorNodeKind, pointerInteraction.anchorNodeId)]
        : pointerInteraction.dragKeys
      : [],
  );
  const activityAnimationsEnabled = $derived(model.allNodes.length <= 42 && model.allEdges.length <= 84);
  const shouldAnimate = $derived(
    !!selectedTrace || !!placementConfirmation || activeDragKeys.length > 0 ||
      (activityAnimationsEnabled && model.traces.edgeActivity.size > 0),
  );
  const fullFitScale = $derived(Math.min(viewportWidth / (model.canvasSize.width + 32), viewportHeight / (model.canvasSize.height + 32)));
  const minZoomScale = $derived(Math.min(baselineViewport.scale * 0.78, fullFitScale * 0.94));
  const maxZoomScale = $derived(baselineViewport.scale * 2.2);
  const canZoomOut = $derived(viewportTransform.scale > minZoomScale + 0.001);
  const canZoomIn = $derived(viewportTransform.scale < maxZoomScale - 0.001);
  const hoveredNode = $derived(hoveredNodeId ? (model.nodeById.get(hoveredNodeId) ?? null) : null);
  const panning = $derived(pointerInteraction.kind === "press" && pointerInteraction.moved && !pointerInteraction.targetNodeId);
  const overlayCursor = $derived(
    hoveredToggle ? "pointer" : canvasExpanded && panning ? "grabbing" : canvasExpanded && (hoveredNode || hoveredHeader) ? "grab" : "default",
  );

  const clearTimer = (t: ReturnType<typeof window.setTimeout> | null) => {
    if (t !== null && typeof window !== "undefined") window.clearTimeout(t);
    return null;
  };
  const clearDragSettle = () => { dragSettleTimer = clearTimer(dragSettleTimer); };
  const clearPlacement = () => {
    placementTimer = clearTimer(placementTimer);
    if (placementConfirmation) { placementConfirmation = null; redraw?.(); }
  };
  const clearHoverFrame = () => {
    pendingHoverPointer = null;
    if (hoverFrame !== null && typeof window !== "undefined") { window.cancelAnimationFrame(hoverFrame); hoverFrame = null; }
  };
  const leaveNode = () => { clearHoverFrame(); hoveredNodeId = null; onNodeLeave(); };
  const releasePointer = (id: number) => { if (captor?.hasPointerCapture?.(id)) { captor.releasePointerCapture(id); captor = null; } };
  const canvasPoint = (cx: number, cy: number) => {
    const r = canvasContainer?.getBoundingClientRect();
    return r ? viewportToCanvasPoint(cx - r.left, cy - r.top, viewportTransform) : null;
  };

  onMount(() => {
    if (typeof window === "undefined") return;
    const observer = new MutationObserver(() => { palette = readTopologyCanvasPalette(); redraw?.(); });
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["class", "style", "data-theme"] });
    const visObs = new IntersectionObserver(([e]) => { canvasVisible = e?.isIntersecting ?? false; });
    if (canvasContainer) visObs.observe(canvasContainer);
    const onVis = () => { pageVisible = !document.hidden; };
    const onKey = (e: KeyboardEvent) => {
      if (!canvasExpanded || !panEnabled || isEditableTarget(e.target)) return;
      const d: Record<string, [number, number]> = {
        ArrowLeft: [KEYBOARD_PAN_STEP, 0], ArrowRight: [-KEYBOARD_PAN_STEP, 0],
        ArrowUp: [0, KEYBOARD_PAN_STEP], ArrowDown: [0, -KEYBOARD_PAN_STEP],
      };
      if (d[e.key]) { e.preventDefault(); panViewportBy(d[e.key][0], d[e.key][1]); }
    };
    onVis();
    document.addEventListener("visibilitychange", onVis);
    window.addEventListener("keydown", onKey);
    return () => {
      clearDragSettle(); clearPlacement(); clearHoverFrame();
      observer.disconnect(); visObs.disconnect();
      document.removeEventListener("visibilitychange", onVis);
      window.removeEventListener("keydown", onKey);
    };
  });

  function collectNodePositions(keys: string[], fallback?: ConnectionNode | null): Record<string, Pos> {
    const out: Record<string, Pos> = {};
    for (const k of keys) {
      const n = model.nodeByGraphKey.get(k) ?? (fallback && k === nodeKey(fallback.kind, fallback.id) ? fallback : null);
      if (n) out[k] = { x: n.x, y: n.y };
    }
    return out;
  }

  function startDrag(
    event: PointerEvent,
    anchor: { id: string; kind: ConnectionNode["kind"] },
    dragKeys: string[],
    originPositions: Record<string, Pos>,
    extra: Pick<DragInteraction, "section" | "reorder" | "tangled">,
  ) {
    captor = event.currentTarget as Element;
    captor.setPointerCapture?.(event.pointerId);
    leaveNode();
    pointerInteraction = {
      kind: "infra", pointerId: event.pointerId, anchorNodeId: anchor.id, anchorNodeKind: anchor.kind,
      dragKeys, startClientX: event.clientX, startClientY: event.clientY,
      originPositions, latestPositions: originPositions, dragging: false, ...extra,
    };
    event.preventDefault();
  }

  function handlePointerDown(event: PointerEvent) {
    if (!canvasContainer || event.button !== 0) return;
    clearPlacement();
    const pt = canvasPoint(event.clientX, event.clientY);
    const matched = pt ? findNodeAt(model, pt.x, pt.y) : null;

    if (matched && pt && onNodeToggle(matched, pt.x, pt.y)) {
      onNodeOverrideChange(nodeKey(matched.kind, matched.id), { expanded: !matched.expanded });
      event.preventDefault();
      return;
    }

    if (canvasExpanded && matched && !event.shiftKey) {
      const key = nodeKey(matched.kind, matched.id);
      const home = model.sections.find((s) => s.nodeKeys.includes(key));
      const reorder = home
        ? { section: home, order: [...home.nodeKeys], slots: home.nodeKeys.map((k) => { const n = model.nodeByGraphKey.get(k); return { x: n?.x ?? 0, y: n?.y ?? 0 }; }) }
        : undefined;
      const dragKeys = reorder ? reorder.order : selectedNodeKeys.has(key) && selectedNodeKeys.size > 0 ? [...selectedNodeKeys] : [key];
      const originPositions = collectNodePositions(dragKeys, matched);
      if (!selectedNodeKeys.has(key) || selectedNodeKeys.size === 0) selectedNodeKeys = new Set([key]);
      startDrag(event, matched, dragKeys, originPositions, { reorder, tangled: !reorder && framesCollide(model, originPositions) });
      return;
    }

    const header = canvasExpanded && !matched && !event.shiftKey && pt ? findSectionHeaderAt(model, pt.x, pt.y) : null;
    const anchor = header ? parseNodeKey(header.nodeKeys[0] ?? "") : null;
    if (header && anchor) {
      const originPositions = collectNodePositions(header.nodeKeys);
      selectedNodeKeys = new Set();
      startDrag(event, anchor, header.nodeKeys, originPositions, { section: header, tangled: framesCollide(model, originPositions) });
      return;
    }

    pointerInteraction = {
      kind: "press", pointerId: event.pointerId,
      targetNodeId: matched?.id ?? null, targetNodeKind: matched?.kind ?? null,
      startClientX: event.clientX, startClientY: event.clientY,
      lastClientX: event.clientX, lastClientY: event.clientY, moved: false,
    };
    scheduleHoverUpdate(event.clientX, event.clientY);
  }

  function handlePointerMove(event: PointerEvent) {
    if (pointerInteraction.kind === "infra") {
      const drag = pointerInteraction;
      if (event.pointerId !== drag.pointerId || !dragMovedEnough(drag, event)) return;
      const next = resolveDraggedPositions(
        drag,
        (event.clientX - drag.startClientX) / viewportTransform.scale,
        (event.clientY - drag.startClientY) / viewportTransform.scale,
      );
      const changed = drag.dragKeys.some((k) => {
        const a = next[k], b = drag.latestPositions[k];
        return !a || !b || a.x !== b.x || a.y !== b.y;
      });
      pointerInteraction = { ...drag, dragging: drag.dragging || changed, latestPositions: changed ? next : drag.latestPositions };
      if (changed) {
        applyPreviewNodePositions(model, next);
        redraw?.();
        if (typeof window !== "undefined") {
          clearDragSettle();
          dragSettleTimer = window.setTimeout(() => {
            if (pointerInteraction.kind === "infra" && pointerInteraction.dragging) finalizeDrag(pointerInteraction);
          }, DRAG_SETTLE_DELAY_MS);
        }
      }
      leaveNode();
      return;
    }

    if (pointerInteraction.kind === "press") {
      if (event.pointerId !== pointerInteraction.pointerId) return;
      if (pointerInteraction.moved || dragMovedEnough(pointerInteraction, event)) {
        if (panEnabled && !pointerInteraction.targetNodeId) {
          panViewportBy(event.clientX - pointerInteraction.lastClientX, event.clientY - pointerInteraction.lastClientY);
        }
        leaveNode();
        pointerInteraction = { ...pointerInteraction, moved: true, lastClientX: event.clientX, lastClientY: event.clientY };
      } else {
        scheduleHoverUpdate(event.clientX, event.clientY);
      }
      return;
    }

    scheduleHoverUpdate(event.clientX, event.clientY);
  }

  function handlePointerUp(event: PointerEvent) {
    if (pointerInteraction.kind === "idle" || event.pointerId !== pointerInteraction.pointerId) return;
    const finished = pointerInteraction;
    clearDragSettle();
    if (finished.kind === "infra") { finalizeDrag(finished); return; }

    releasePointer(event.pointerId);
    pointerInteraction = { kind: "idle" };
    if (!finished.moved) {
      if (finished.targetNodeId && finished.targetNodeKind) {
        const k = nodeKey(finished.targetNodeKind, finished.targetNodeId);
        if (event.shiftKey) {
          const next = new Set(selectedNodeKeys);
          if (next.has(k)) next.delete(k); else next.add(k);
          selectedNodeKeys = next;
        } else {
          if (!(selectedNodeKeys.size === 1 && selectedNodeKeys.has(k))) selectedNodeKeys = new Set([k]);
          if (finished.targetNodeKind === "gateway") onGatewayClick(finished.targetNodeId);
        }
      } else if (!event.shiftKey && selectedNodeKeys.size > 0) {
        selectedNodeKeys = new Set();
      }
    }
    scheduleHoverUpdate(event.clientX, event.clientY);
  }

  function handlePointerCancel(event: PointerEvent) {
    clearDragSettle();
    if (pointerInteraction.kind !== "idle" && event.pointerId === pointerInteraction.pointerId) {
      if (pointerInteraction.kind === "infra" && pointerInteraction.dragging) {
        applyPreviewNodePositions(model, pointerInteraction.originPositions);
        redraw?.();
      }
      releasePointer(event.pointerId);
      pointerInteraction = { kind: "idle" };
    }
    leaveNode();
  }

  function handleContextMenu(e: MouseEvent) {
    const pt = canvasPoint(e.clientX, e.clientY);
    const inBounds = !!pt && pt.x >= 0 && pt.y >= 0 && pt.x <= model.canvasSize.width && pt.y <= model.canvasSize.height;
    const matched = inBounds ? findNodeAt(model, pt!.x, pt!.y) : null;
    if (!matched) { e.preventDefault(); contextMenuKey = null; return; }
    contextMenuKey = nodeKey(matched.kind, matched.id);
    clearHoverFrame();
    onNodeLeave();
    hoveredNodeId = matched.id;
  }

  function setClampedTransform(next: ViewportTransform) {
    viewportDirty = true;
    viewportTransform = clampViewportTransform(viewportWidth, viewportHeight, next, {
      canvasWidth: model.canvasSize.width, canvasHeight: model.canvasSize.height,
    });
  }

  function panViewportBy(dx: number, dy: number) {
    setClampedTransform({ scale: viewportTransform.scale, offsetX: viewportTransform.offsetX + dx, offsetY: viewportTransform.offsetY + dy });
    leaveNode();
  }

  function zoomViewportBy(factor: number, px = viewportWidth / 2, py = viewportHeight / 2) {
    const cur = viewportTransform.scale;
    const next = Math.min(maxZoomScale, Math.max(minZoomScale, cur * factor));
    if (Math.abs(next - cur) < 0.001) return;
    setClampedTransform({
      scale: next,
      offsetX: px - ((px - viewportTransform.offsetX) / cur) * next,
      offsetY: py - ((py - viewportTransform.offsetY) / cur) * next,
    });
    if (hoveredNodeId !== null) leaveNode();
  }

  function focusViewportAt(cx: number, cy: number) {
    setClampedTransform({
      scale: viewportTransform.scale,
      offsetX: viewportWidth / 2 - cx * viewportTransform.scale,
      offsetY: viewportHeight / 2 - cy * viewportTransform.scale,
    });
    leaveNode();
  }

  function handleWheel(event: WheelEvent) {
    if (!canvasExpanded || !panEnabled || isEditableTarget(event.target)) return;
    event.preventDefault();
    event.stopPropagation();
    if (event.ctrlKey || event.metaKey) {
      const r = canvasContainer?.getBoundingClientRect();
      zoomViewportBy(Math.exp(-event.deltaY * TRACKPAD_ZOOM_SENSITIVITY), r ? event.clientX - r.left : undefined, r ? event.clientY - r.top : undefined);
    } else {
      panViewportBy(-event.deltaX, -event.deltaY);
    }
  }

  function navigateToConfigTab(tab: string) {
    onNavigate(tab);
    if (typeof window === "undefined") return;
    if (window.location.pathname !== "/") window.location.assign(`/#${tab}`);
    else if (window.location.hash !== `#${tab}`) window.location.hash = tab;
  }

  function scheduleHoverUpdate(clientX: number, clientY: number) {
    pendingHoverPointer = { clientX, clientY };
    if (typeof window === "undefined" || hoverFrame !== null) return;
    hoverFrame = window.requestAnimationFrame(() => {
      hoverFrame = null;
      const p = pendingHoverPointer;
      pendingHoverPointer = null;
      if (!p || menuOpen) return;
      const pt = canvasPoint(p.clientX, p.clientY);
      if (!pt || pt.x < 0 || pt.y < 0 || pt.x > model.canvasSize.width || pt.y > model.canvasSize.height) { leaveNode(); return; }
      const matched = findNodeAt(model, pt.x, pt.y);
      hoveredNodeId = matched?.id ?? null;
      hoveredHeader = canvasExpanded && !matched && !!findSectionHeaderAt(model, pt.x, pt.y);
      hoveredToggle = !!matched && onNodeToggle(matched, pt.x, pt.y);
      if (matched) onNodeHover({ node: matched, clientX: p.clientX, clientY: p.clientY });
      else onNodeLeave();
    });
  }

  function triggerPlacement(nodeKeys: string[]) {
    clearPlacement();
    placementConfirmation = {
      nodeKeys, startedAt: typeof performance !== "undefined" ? performance.now() : Date.now(),
      flashes: PLACEMENT_FLASHES, durationMs: PLACEMENT_DURATION_MS,
    };
    redraw?.();
    if (typeof window !== "undefined") {
      placementTimer = window.setTimeout(() => { placementConfirmation = null; placementTimer = null; redraw?.(); }, PLACEMENT_DURATION_MS);
    }
  }

  function finalizeDrag(i: DragInteraction) {
    clearDragSettle();
    releasePointer(i.pointerId);
    pointerInteraction = { kind: "idle" };
    const anchorKey = nodeKey(i.anchorNodeKind, i.anchorNodeId);
    selectedNodeKeys = i.section ? new Set() : i.reorder || (i.dragging && i.dragKeys.length > 1) ? new Set([anchorKey]) : new Set(i.dragKeys);

    if (i.dragging && i.reorder) {
      const { section, order, slots } = i.reorder;
      const anchor = i.latestPositions[anchorKey];
      const next = anchor ? reorderTo(order, anchorKey, slots, anchor) : order;
      applyPreviewNodePositions(model, Object.fromEntries(next.map((k, idx) => [k, slots[idx]])));
      if (next.some((k, idx) => k !== order[idx])) onSectionOrderChange(section.id, next);
      triggerPlacement([anchorKey]);
    } else if (i.dragging && i.section) {
      const o = i.originPositions[anchorKey], l = i.latestPositions[anchorKey];
      applyPreviewNodePositions(model, i.latestPositions);
      if (o && l) onSectionMove(i.section.id, { x: i.section.offset.x + l.x - o.x, y: i.section.offset.y + l.y - o.y });
    } else if (i.dragging) {
      applyPreviewNodePositions(model, i.latestPositions);
      for (const k of i.dragKeys) {
        const parsed = parseNodeKey(k), pos = i.latestPositions[k];
        if (parsed && pos) onNodePositionChange(parsed.id, parsed.kind, pos);
      }
      triggerPlacement(i.dragKeys);
    } else if ((i.reorder || i.dragKeys.length === 1) && i.anchorNodeKind === "gateway") {
      onGatewayClick(i.anchorNodeId);
    }
    leaveNode();
  }

  function reorderTo(order: string[], key: string, slots: Pos[], at: Pos): string[] {
    let nearest = 0, best = Infinity;
    slots.forEach((s, idx) => { const d = (s.x - at.x) ** 2 + (s.y - at.y) ** 2; if (d < best) [best, nearest] = [d, idx]; });
    const rest = order.filter((k) => k !== key);
    rest.splice(nearest, 0, key);
    return rest;
  }

  function resolveDraggedPositions(i: DragInteraction, dx: number, dy: number): Record<string, Pos> {
    const anchorKey = nodeKey(i.anchorNodeKind, i.anchorNodeId);
    if (i.reorder) {
      const start = i.originPositions[anchorKey];
      if (!start) return i.latestPositions;
      const carried = { x: start.x + dx, y: start.y + dy };
      const next = reorderTo(i.reorder.order, anchorKey, i.reorder.slots, carried);
      return { ...Object.fromEntries(next.map((k, idx) => [k, i.reorder!.slots[idx]])), [anchorKey]: carried };
    }
    if (i.tangled) return moveDragged(i, dx, dy);
    const o = i.originPositions[anchorKey], l = i.latestPositions[anchorKey];
    const lastX = o && l ? l.x - o.x : 0, lastY = o && l ? l.y - o.y : 0;
    for (const [x, y] of [[dx, dy], [dx, lastY], [lastX, dy]]) {
      const next = moveDragged(i, x, y);
      if (!framesCollide(model, next)) return next;
    }
    return i.latestPositions;
  }

  function moveDragged(i: DragInteraction, dx: number, dy: number): Record<string, Pos> {
    if (i.dragKeys.length <= 1) {
      const k = nodeKey(i.anchorNodeKind, i.anchorNodeId);
      const o = i.originPositions[k];
      return { [k]: resolveSnappedNodePosition(model, { id: i.anchorNodeId, kind: i.anchorNodeKind }, (o?.x ?? 0) + dx, (o?.y ?? 0) + dy) };
    }
    let minX = -Infinity, maxX = Infinity, minY = -Infinity, maxY = Infinity;
    for (const k of i.dragKeys) {
      const n = model.nodeByGraphKey.get(k), o = i.originPositions[k];
      if (!n || !o) continue;
      const b = nodeBounds({ ...n, x: o.x, y: o.y });
      minX = Math.max(minX, 24 - b.left); maxX = Math.min(maxX, model.canvasSize.width - 24 - b.right);
      minY = Math.max(minY, 24 - b.top); maxY = Math.min(maxY, model.canvasSize.height - 24 - b.bottom);
    }
    const cx = Math.min(maxX, Math.max(minX, dx)), cy = Math.min(maxY, Math.max(minY, dy));
    return Object.fromEntries(i.dragKeys.flatMap((k) => (i.originPositions[k] ? [[k, { x: i.originPositions[k].x + cx, y: i.originPositions[k].y + cy }]] : [])));
  }

  const pointerHandlers = {
    onpointerdown: handlePointerDown,
    onpointermove: handlePointerMove,
    onpointerup: handlePointerUp,
    onpointercancel: handlePointerCancel,
    onpointerleave: () => { if (pointerInteraction.kind === "idle") leaveNode(); },
  };

  $effect(() => {
    model; hoveredNodeId; selectedNodeKeys;
    viewportTransform.scale; viewportTransform.offsetX; viewportTransform.offsetY; palette;
    redraw?.();
  });
  $effect(() => { if (!viewportDirty || !canvasExpanded) viewportTransform = baselineViewport; });
  $effect(() => {
    if (viewportResetToken === appliedViewportResetToken) return;
    appliedViewportResetToken = viewportResetToken;
    viewportDirty = false;
    viewportTransform = baselineViewport;
    leaveNode();
  });
  $effect(() => { if (!canvasExpanded) viewportDirty = false; });
  $effect(() => {
    const valid = new Set(model.allNodes.map((n) => nodeKey(n.kind, n.id)));
    const filtered = [...selectedNodeKeys].filter((k) => valid.has(k));
    if (filtered.length !== selectedNodeKeys.size) selectedNodeKeys = new Set(filtered);
  });
</script>

<div
  bind:this={canvasContainer}
  class="relative h-full min-h-0 w-full overflow-hidden bg-card/30 {bare ? '' : `border border-border/70 shadow-inner ${canvasExpanded ? 'rounded-xl' : 'rounded-lg'}`}"
  onwheel={handleWheel}
>
  {#if canvasExpanded && panEnabled}
    {#if selectedNodeKeys.size > 0}
      <div class="absolute left-3 top-3 z-20 rounded-lg border border-primary/40 bg-background/90 px-3 py-2 font-mono text-[10px] text-foreground shadow-lg backdrop-blur-sm">
        <div class="flex items-center gap-2">
          <span class="inline-block h-2 w-2 rounded-full bg-primary"></span>
          <span>{selectedNodeKeys.size} selected</span>
          <span class="text-muted-foreground/60">Shift+Click to add/remove</span>
        </div>
      </div>
    {/if}
    <div class="absolute bottom-3 left-3 z-20 flex flex-col gap-1">
      <div class="flex flex-col gap-1">
        {#each [
          { label: "Zoom in", factor: ZOOM_STEP, disabled: !canZoomIn, Icon: MagnifyingGlassPlusIcon },
          { label: "Zoom out", factor: 1 / ZOOM_STEP, disabled: !canZoomOut, Icon: MagnifyingGlassMinusIcon },
        ] as btn}
          <Button
            variant="secondary" size="icon" class="h-9 w-9 rounded-xl shadow-lg"
            aria-label={btn.label} title={btn.label} disabled={btn.disabled}
            onclick={() => zoomViewportBy(btn.factor)}
            onpointerdown={(e: PointerEvent) => { e.preventDefault(); e.stopPropagation(); zoomViewportBy(btn.factor); }}
          >
            <btn.Icon size={18} />
          </Button>
        {/each}
      </div>
    </div>
    <TopologyCanvasMiniMap {model} {palette} {viewportTransform} {viewportWidth} {viewportHeight} onFocusCanvas={focusViewportAt} />
  {/if}

  {#if canvasVisible && pageVisible}
    <Canvas bind:redraw class="h-full" autoplay={shouldAnimate} onresize={(d: CanvasResizeEvent) => { viewportWidth = d.width; viewportHeight = d.height; }}>
      <TopologyCanvasBackgroundLayer {model} {palette} {viewportTransform} />
      <TopologyCanvasEdgeLayer {model} {hoverFocus} {palette} {viewportTransform} {activityAnimationsEnabled} />
      <TopologyCanvasNodeLayer {model} {selectedTrace} {hoverFocus} {palette} {viewportTransform} {hoveredNodeId} {selectedNodeKeys} {activeDragKeys} {placementConfirmation} />
    </Canvas>
  {/if}

  {#if canvasExpanded}
    <ContextMenu.Root bind:open={menuOpen}>
      <ContextMenu.Trigger
        class="absolute inset-0 z-10 touch-none block" role="presentation" aria-hidden="true"
        style={`cursor: ${overlayCursor};`} oncontextmenu={handleContextMenu} {...pointerHandlers}
      />
      <ContextMenu.Content>
        {#if contextMenuNode}
          {@const overrideKey = nodeKey(contextMenuNode.kind, contextMenuNode.id)}
          <ContextMenu.Label class="text-[10px] font-mono uppercase tracking-wide text-muted-foreground/60 px-1.5 pb-0.5">{contextMenuNode.label}</ContextMenu.Label>
          <ContextMenu.Separator />
          {#each [
            { title: "Input port", val: contextMenuNode.inputSide ?? "left", set: (v: string) => onNodeOverrideChange(overrideKey, { inputSide: v as NodeSide }) },
            { title: "Output port", val: contextMenuNode.outputSide ?? "right", set: (v: string) => onNodeOverrideChange(overrideKey, { outputSide: v as NodeSide }) },
          ] as pm}
            <ContextMenu.Sub>
              <ContextMenu.SubTrigger>{pm.title}</ContextMenu.SubTrigger>
              <ContextMenu.SubContent>
                <ContextMenu.RadioGroup value={pm.val} onValueChange={pm.set}>
                  {#each SIDES as [val, label]}<ContextMenu.RadioItem value={val}>{label}</ContextMenu.RadioItem>{/each}
                </ContextMenu.RadioGroup>
              </ContextMenu.SubContent>
            </ContextMenu.Sub>
          {/each}
          <ContextMenu.Separator />
          <ContextMenu.Sub>
            <ContextMenu.SubTrigger>Size</ContextMenu.SubTrigger>
            <ContextMenu.SubContent>
              <ContextMenu.RadioGroup value={contextMenuNode.size ?? "small"} onValueChange={(v) => onNodeOverrideChange(overrideKey, { size: v as NodeSize })}>
                {#each SIZES as [val, label]}
                  <ContextMenu.RadioItem value={val} disabled={!contextMenuSupportedSizes.includes(val)}>{label}</ContextMenu.RadioItem>
                {/each}
              </ContextMenu.RadioGroup>
            </ContextMenu.SubContent>
          </ContextMenu.Sub>
          {#if contextMenuViews.length > 1}
            <ContextMenu.Separator />
            <ContextMenu.Sub>
              <ContextMenu.SubTrigger>View</ContextMenu.SubTrigger>
              <ContextMenu.SubContent>
                <ContextMenu.RadioGroup value={contextMenuNode.view ?? "standard"} onValueChange={(v) => onNodeOverrideChange(overrideKey, { view: v as NodeView })}>
                  {#each contextMenuViews as view}<ContextMenu.RadioItem value={view.id}>{view.label}</ContextMenu.RadioItem>{/each}
                </ContextMenu.RadioGroup>
              </ContextMenu.SubContent>
            </ContextMenu.Sub>
          {/if}
          {#if contextMenuRedisTarget}
            <ContextMenu.Separator />
            <ContextMenu.Item onSelect={() => navigateToConfigTab(`redis?target=${encodeURIComponent(contextMenuRedisTarget)}`)}>Open in Redis Viewer</ContextMenu.Item>
          {/if}
          {#if contextMenuConfigTab}
            <ContextMenu.Separator />
            <ContextMenu.Item onSelect={() => navigateToConfigTab(contextMenuConfigTab)}>View config</ContextMenu.Item>
          {/if}
        {/if}
      </ContextMenu.Content>
    </ContextMenu.Root>
  {:else}
    <div class="absolute inset-0 z-10" role="presentation" aria-hidden="true" style={`cursor: ${overlayCursor};`} {...pointerHandlers}></div>
  {/if}
</div>
