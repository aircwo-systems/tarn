<script lang="ts">
  import { Layer, type Render } from "svelte-canvas";
  import {
    activityOpacity, activityWidth, portPos,
    type EdgeActivity, type HoverFocusState, type LaneEdge,
    type TopologyGraphModel, type ViewportTransform,
  } from "../topology-connection-model";
  import { kindColor, type TopologyCanvasPalette } from "../topology-canvas-theme";
  import type { ConnectionNode } from "../types";

  const MONO_FONT = '"JetBrains Mono Variable", "SF Mono", ui-monospace, monospace';
  const pathCache = new Map<string, Path2D>();
  const gradients = new Map<string, CanvasGradient>();
  const TUBE_LINES: Array<[string, string]> = [
    ["#0b72d9", "#4ea3ff"], ["#c2410c", "#fb923c"], ["#7c3aed", "#a78bfa"],
    ["#0f766e", "#2dd4bf"], ["#be185d", "#f472b6"], ["#4d7c0f", "#a3e635"],
  ];

  let { model, hoverFocus, palette, viewportTransform, activityAnimationsEnabled = true }: {
    model: TopologyGraphModel;
    hoverFocus: HoverFocusState;
    palette: TopologyCanvasPalette;
    viewportTransform: ViewportTransform;
    activityAnimationsEnabled?: boolean;
  } = $props();

  const px = (units: number, screen: number) => Math.max(units, screen / Math.max(0.05, viewportTransform.scale));
  const isEdgeFocused = (id: string) => !hoverFocus.active || hoverFocus.edgeIds.has(id);

  function focusOpacity(base: number, focused: boolean): number {
    const boosted = palette.isDark ? base : Math.min(1, base * 1.38 + 0.05);
    return !hoverFocus.active || focused ? boosted : boosted * (palette.isDark ? 0.18 : 0.1);
  }

  function makeEdgeGradient(ctx: CanvasRenderingContext2D, from: ConnectionNode, to: ConnectionNode, c1: string, c2: string): CanvasGradient {
    const s = portPos(from, "output");
    const e = portPos(to, "input");
    const key = `${s.x},${s.y},${e.x},${e.y},${c1},${c2}`;
    const hit = gradients.get(key);
    if (hit) return hit;
    if (gradients.size > 2000) gradients.clear();
    const grad = ctx.createLinearGradient(s.x, s.y, e.x, e.y);
    grad.addColorStop(0, c1);
    grad.addColorStop(1, c2);
    gradients.set(key, grad);
    return grad;
  }

  function getPath(path: string): Path2D {
    let shape = pathCache.get(path);
    if (!shape) {
      if (pathCache.size >= 4096) pathCache.clear();
      shape = new Path2D(path);
      pathCache.set(path, shape);
    }
    return shape;
  }

  function drawPath(
    ctx: CanvasRenderingContext2D,
    path: string,
    stroke: string | CanvasGradient,
    width: number,
    opacity: number,
    dash: number[] = [],
    animateDash = false,
    time = 0,
  ) {
    const shape = getPath(path);
    const grow = Math.max(1, width / 2);
    ctx.save();
    ctx.lineCap = "round";
    ctx.lineJoin = "round";
    ctx.strokeStyle = palette.background;
    ctx.lineWidth = width + px(2, 3);
    ctx.globalAlpha = Math.min(1, opacity * 1.4);
    ctx.stroke(shape);
    ctx.strokeStyle = stroke;
    ctx.lineWidth = width;
    ctx.globalAlpha = opacity;
    ctx.setLineDash(dash.map((d) => d * grow));
    ctx.lineDashOffset = animateDash ? -(time / 90) * grow : 0;
    ctx.stroke(shape);
    ctx.restore();
  }

  function drawLabel(ctx: CanvasRenderingContext2D, text: string, x: number, y: number, color: string, alpha: number, size: number) {
    ctx.save();
    ctx.fillStyle = color;
    ctx.globalAlpha = alpha;
    ctx.font = `${size}px ${MONO_FONT}`;
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillText(text, x, y);
    ctx.restore();
  }

  function drawGradientEdges<T extends LaneEdge & { activity?: EdgeActivity }>(
    ctx: CanvasRenderingContext2D,
    edges: T[],
    fromKind: string,
    toKind: string,
    time: number,
    opts: {
      width?: [number, number];
      baseAlpha: number | ((e: T) => number);
      dash?: (e: T) => number[];
      label?: (e: T, focused: boolean) => { text: string; color: string; alpha: number; size: number; dy: number } | null;
      useActivity?: boolean;
    },
  ) {
    const [u, s] = opts.width ?? [1.8, 2.75];
    const c1 = kindColor(fromKind, palette);
    const c2 = kindColor(toKind, palette);
    const useAct = opts.useActivity ?? true;
    for (const e of edges) {
      const focused = isEdgeFocused(e.id);
      const act = useAct ? e.activity : undefined;
      const base = typeof opts.baseAlpha === "function" ? opts.baseAlpha(e) : opts.baseAlpha;
      const stroke = act?.hasError ? palette.destructive : makeEdgeGradient(ctx, e.from, e.to, c1, c2);
      const dash = opts.dash ? opts.dash(e) : act ? [6, 3] : [];
      drawPath(ctx, e.path, stroke, activityWidth(act, px(u, s)), focusOpacity(activityOpacity(act, base), focused), dash, activityAnimationsEnabled && !!act, time);
      const lbl = opts.label?.(e, focused);
      if (lbl) drawLabel(ctx, lbl.text, (e.from.x + e.to.x) / 2, (e.from.y + e.to.y) / 2 + lbl.dy, lbl.color, focusOpacity(lbl.alpha, focused), lbl.size);
    }
  }

  const render: Render = ({ context: ctx, time }) => {
    if (!model.hasData) return;
    ctx.save();
    ctx.translate(viewportTransform.offsetX, viewportTransform.offsetY);
    ctx.scale(viewportTransform.scale, viewportTransform.scale);

    for (const e of model.edges.functionToInfra) {
      const active = !!e.activity && e.isConnected;
      const focused = isEdgeFocused(e.id);
      const line = TUBE_LINES[(e.lane ?? 0) % TUBE_LINES.length][palette.isDark ? 1 : 0];
      const act = active ? e.activity : undefined;
      drawPath(
        ctx, e.path, active && e.activity?.hasError ? palette.destructive : line,
        activityWidth(act, px(2.4, 4)), focusOpacity(activityOpacity(act, e.isConnected ? 0.85 : 0.4), focused),
        active ? [6, 3] : [], activityAnimationsEnabled && active, time,
      );
      if (active && e.activity) {
        drawLabel(ctx, `${e.activity.latestMs}ms`, (e.from.x + e.to.x) / 2, (e.from.y + e.to.y) / 2 - 7, line, focusOpacity(0.76, focused), 6.5);
      }
    }

    const qColor = kindColor("queue", palette);
    const fnColor = kindColor("function", palette);
    const ddbColor = kindColor("dynamodb", palette);

    drawGradientEdges(ctx, model.edges.apigwToQueue, "gateway", "queue", time, {
      baseAlpha: (e) => (e.active ? 0.74 : 0.5),
      dash: (e) => (e.activity ? [6, 3] : e.active ? [] : [5, 3]),
    });
    drawGradientEdges(ctx, model.edges.apigwToFunction, "gateway", "function", time, {
      baseAlpha: (e) => (e.active ? 0.82 : 0.58),
      label: (e) => (e.activity ? { text: `${e.activity.count} req · ${e.activity.latestMs}ms`, color: fnColor, alpha: 0.88, size: 7, dy: -7 } : null),
    });
    drawGradientEdges(ctx, model.edges.eventbridgeToFunction, "eventbridge", "function", time, { baseAlpha: 0.7 });
    drawGradientEdges(ctx, model.edges.eventbridgeToQueue, "eventbridge", "queue", time, { baseAlpha: 0.7 });
    drawGradientEdges(ctx, model.edges.eventbridgeToEventbridge, "eventbridge", "eventbridge", time, { baseAlpha: 0.72 });
    drawGradientEdges(ctx, model.edges.dynamodbToEventbridge, "dynamodb", "eventbridge", time, {
      baseAlpha: 0.74,
      label: (e) => (e.filterLabel ? { text: `⊘ ${e.filterLabel}`, color: ddbColor, alpha: 0.68, size: 6.5, dy: -6 } : null),
    });
    drawGradientEdges(ctx, model.edges.snsToQueue, "topic", "queue", time, { baseAlpha: 0.7 });
    drawGradientEdges(ctx, model.edges.snsToFunction, "topic", "function", time, { baseAlpha: 0.76 });
    drawGradientEdges(ctx, model.edges.queueToFunction, "queue", "function", time, {
      baseAlpha: 0.72,
      label: (e) =>
        e.activity
          ? { text: `${e.activity.count} msg · ${e.activity.latestMs}ms`, color: qColor, alpha: 0.88, size: 7, dy: -7 }
          : e.filterLabel
            ? { text: `⊘ ${e.filterLabel}`, color: qColor, alpha: 0.68, size: 6.5, dy: -6 }
            : null,
    });
    drawGradientEdges(ctx, model.edges.dynamodbToFunction, "dynamodb", "function", time, {
      baseAlpha: 0.72,
      label: (e) => (e.filterLabel ? { text: `⊘ ${e.filterLabel}`, color: ddbColor, alpha: 0.68, size: 6.5, dy: -6 } : null),
    });

    for (const e of model.edges.queueToDlq) {
      const focused = isEdgeFocused(e.id);
      drawPath(
        ctx, e.path, palette.destructive, activityWidth(e.activity, px(1.4, 2)),
        focusOpacity(activityOpacity(e.activity, 0.45), focused),
        e.activity ? [5, 2] : [3, 3], activityAnimationsEnabled && !!e.activity, time,
      );
      if (e.activity) {
        drawLabel(ctx, `${e.activity.count} dlq`, e.from.x - 80, (e.from.y + e.to.y) / 2, palette.destructive, focusOpacity(0.88, focused), 7);
      }
    }

    drawGradientEdges(ctx, model.edges.bucketToFunction, "bucket", "function", time, { baseAlpha: 0.68, useActivity: false });
    drawGradientEdges(ctx, model.edges.functionToDynamodb, "function", "dynamodb", time, { width: [2.4, 4], baseAlpha: 0.7 });

    if (model.cacheBus?.in) {
      drawPath(ctx, model.cacheBus.in, kindColor("extension", palette), px(2.4, 4), focusOpacity(0.65, model.edges.functionToCache.some((e) => isEdgeFocused(e.id))));
    }
    if (model.cacheBus?.out) {
      drawPath(ctx, model.cacheBus.out, kindColor("secret", palette), px(2, 3), focusOpacity(0.7, model.edges.cacheToSecret.some((e) => isEdgeFocused(e.id))));
    }

    const act = model.traces.cacheActivity;
    const ext = model.nodes.cacheExtension;
    if (act && ext) {
      drawLabel(
        ctx, `${act.count} call${act.count !== 1 ? "s" : ""} · ${act.latestMs}ms`,
        ext.x, ext.y - 26, kindColor("extension", palette),
        focusOpacity(0.84, hoverFocus.nodeIds.has(ext.id)), 7,
      );
    }

    ctx.restore();
  };
</script>

<Layer {render} />
