<script lang="ts">
  import { Layer, type Render } from "svelte-canvas";
  import type { EventBridgeRuleSummary, FunctionSummary, InfraProbe, RequestTrace } from "#lib/types";
  import { formatBytes } from "#lib/utils";
  import {
    CONNECTION_CANVAS, DETAIL_ROW, nodeBounds, nodeHeaderY, nodeOpen, portPos,
    TOGGLE_INSET, selectedTraceNodes, traceStatusTone,
    type HoverFocusState, type TopologyGraphModel, type ViewportTransform,
  } from "../topology-connection-model";
  import { infraKindColor, kindColor, normalizeTopologyExternalKind, type TopologyCanvasPalette } from "../topology-canvas-theme";
  import type { ConnectionNode } from "../types";

  const MONO = '"JetBrains Mono Variable", "SF Mono", ui-monospace, monospace';
  const SANS = '"Inter Variable", Inter, ui-sans-serif, system-ui, sans-serif';
  const KIND_TAG: Record<string, string> = {
    gateway: "API", eventbridge: "EB", topic: "SNS", queue: "SQS",
    function: "λ", dynamodb: "DDB", bucket: "S3", secret: "KEY", extension: "EXT",
  };
  const INFRA_TAG: Record<string, string> = {
    postgresql: "PG", mysql: "SQL", redis: "RDS", mongodb: "MDB", docker: "DKR", http: "HTTP", https: "HTTP",
  };
  const INFRA_LABEL: Record<string, string> = {
    postgres: "PostgreSQL", postgresql: "PostgreSQL", mysql: "MySQL",
    redis: "Redis", mongodb: "MongoDB", mongo: "MongoDB", http: "HTTP", https: "HTTP", docker: "Docker",
  };

  type Bounds = ReturnType<typeof nodeBounds>;
  type NodeStyle = {
    palette: TopologyCanvasPalette;
    stroke: string; fill: string; titleColor: string; subColor: string;
    hovered: boolean; focused: boolean; time: number;
  };

  let {
    model, selectedTrace = null, hoverFocus, palette, viewportTransform,
    hoveredNodeId = null, selectedNodeKeys = new Set(), activeDragKeys = [], placementConfirmation = null,
  }: {
    model: TopologyGraphModel;
    selectedTrace?: RequestTrace | null;
    hoverFocus: HoverFocusState;
    palette: TopologyCanvasPalette;
    viewportTransform: ViewportTransform;
    hoveredNodeId?: string | null;
    selectedNodeKeys?: Set<string>;
    activeDragKeys?: string[];
    placementConfirmation?: { nodeKeys: string[]; startedAt: number; flashes: number; durationMs: number } | null;
  } = $props();

  const inputNodeIds = $derived(
    new Set(
      model.allEdges
        .filter((e) => !(e.from.kind === "extension" && e.to.kind === "secret"))
        .map((e) => `${e.to.kind}:${e.to.id}`),
    ),
  );
  const outputNodeIds = $derived(new Set(model.allEdges.map((e) => `${e.from.kind}:${e.from.id}`)));
  const activeDragKeySet = $derived(new Set(activeDragKeys));
  const placementConfirmationKeySet = $derived(new Set(placementConfirmation?.nodeKeys ?? []));

  const isFocused = (id: string) => !hoverFocus.active || hoverFocus.nodeIds.has(id);
  const screenPx = (units: number, screen: number) => Math.max(units, screen / Math.max(0.05, viewportTransform.scale));

  function focusOpacity(base: number, focused: boolean, p: TopologyCanvasPalette = palette): number {
    const boosted = p.isDark ? base : Math.min(1, base * 1.3 + 0.06);
    return !hoverFocus.active || focused ? boosted : boosted * (p.isDark ? 0.22 : 0.12);
  }

  function fillBox(ctx: CanvasRenderingContext2D, x: number, y: number, w: number, h: number, r: number, color: string, alpha: number) {
    ctx.save();
    ctx.fillStyle = color;
    ctx.globalAlpha = alpha;
    ctx.beginPath();
    ctx.roundRect(x, y, w, h, r);
    ctx.fill();
    ctx.restore();
  }

  function drawText(
    ctx: CanvasRenderingContext2D, text: string, x: number, y: number,
    color: string, alpha: number, font: string, align: CanvasTextAlign = "left",
  ) {
    ctx.textBaseline = "middle";
    ctx.textAlign = align;
    ctx.fillStyle = color;
    ctx.globalAlpha = alpha;
    ctx.font = font;
    ctx.fillText(text, x, y);
  }

  function clipCard(ctx: CanvasRenderingContext2D, b: Bounds, r = 7) {
    ctx.save();
    ctx.beginPath();
    ctx.roundRect(b.left + 1, b.top + 1, b.right - b.left - 2, b.bottom - b.top - 2, r);
    ctx.clip();
  }

  function drawKeyValueRows(
    ctx: CanvasRenderingContext2D, rows: Array<[string, string]>, b: Bounds,
    padX: number, rowTop: number, rowGap: number, fontSize: number, style: NodeStyle, labelAlpha = 0.82,
  ) {
    const font = `${fontSize}px ${MONO}`;
    rows.forEach(([label, value], i) => {
      const y = rowTop + i * rowGap;
      drawText(ctx, label, b.left + padX + 10, y, style.subColor, focusOpacity(labelAlpha, style.focused), font, "left");
      drawText(ctx, value, b.right - padX - 10, y, style.titleColor, focusOpacity(0.94, style.focused), font, "right");
    });
  }

  const fittedText = new Map<string, Map<number, Map<string, string>>>();
  const widths = new Map<string, Map<string, number>>();
  let cached = 0;

  function fitCanvasText(ctx: CanvasRenderingContext2D, text: string, width: number): string {
    const w = Math.round(width);
    let byWidth = fittedText.get(ctx.font);
    if (!byWidth) fittedText.set(ctx.font, (byWidth = new Map()));
    let byText = byWidth.get(w);
    if (!byText) byWidth.set(w, (byText = new Map()));
    let fitted = byText.get(text);
    if (fitted === undefined) {
      if (++cached > 8000) { fittedText.clear(); widths.clear(); cached = 0; }
      if (ctx.measureText(text).width <= width) fitted = text;
      else {
        let lo = 0;
        let hi = text.length;
        while (lo < hi) {
          const mid = Math.ceil((lo + hi) / 2);
          if (ctx.measureText(`${text.slice(0, mid)}…`).width <= width) lo = mid;
          else hi = mid - 1;
        }
        fitted = `${text.slice(0, Math.max(1, lo))}…`;
      }
      byText.set(text, fitted);
    }
    return fitted;
  }

  function textWidth(ctx: CanvasRenderingContext2D, text: string): number {
    let byText = widths.get(ctx.font);
    if (!byText) widths.set(ctx.font, (byText = new Map()));
    let w = byText.get(text);
    if (w === undefined) { cached += 1; w = ctx.measureText(text).width; byText.set(text, w); }
    return w;
  }

  const trimText = (text: string, width: number, approxChars: number) => {
    const max = Math.max(6, Math.min(approxChars, Math.floor(width / 6.5)));
    return text.length <= max ? text : `${text.slice(0, max - 1)}…`;
  };

  function splitTextLines(text: string, width: number, maxLines: number, approxChars: number): string[] {
    const max = Math.max(10, Math.min(approxChars, Math.floor(width / 6.5)));
    const words = text.split(/\s+/).filter(Boolean);
    const lines: string[] = [];
    let cur = "";
    for (const word of words) {
      const next = cur ? `${cur} ${word}` : word;
      if (next.length <= max) { cur = next; continue; }
      lines.push(cur || trimText(word, width, max));
      cur = word;
      if (lines.length === maxLines - 1) break;
    }
    if (lines.length < maxLines && cur) lines.push(cur);
    if (lines.length > maxLines) return lines.slice(0, maxLines);
    if (words.length > 0 && lines.length === maxLines) lines[maxLines - 1] = trimText(lines[maxLines - 1], width, max);
    return lines;
  }

  const bucketObjectLabel = (key: string) => key.split("/").filter(Boolean).at(-1) ?? key;

  function compactTimestamp(value?: string, empty = "recently"): string {
    const n = value?.trim();
    if (!n) return empty;
    const [d, t = ""] = n.replace("Z", "").split("T");
    return t.slice(0, 5) ? `${d} ${t.slice(0, 5)}` : d;
  }

  function bucketArtifactColor(ct: string, p: TopologyCanvasPalette): string {
    if (ct.startsWith("image/")) return p.chart4;
    if (ct.includes("json")) return p.chart5;
    if (ct.startsWith("text/")) return p.primary;
    if (ct.includes("pdf") || ct.includes("zip")) return p.warning;
    return p.chart2;
  }

  const render: Render = ({ context: ctx, width, height, time }) => {
    if (!model.hasData) return;
    const { scale, offsetX, offsetY } = viewportTransform;
    const viewL = -offsetX / scale - 40;
    const viewT = -offsetY / scale - 40;
    const viewR = (width - offsetX) / scale + 40;
    const viewB = (height - offsetY) / scale + 40;

    ctx.save();
    ctx.translate(offsetX, offsetY);
    ctx.scale(scale, scale);

    for (const node of model.allNodes) {
      const b = nodeBounds(node);
      if (b.right < viewL || b.left > viewR || b.bottom < viewT || b.top > viewB) continue;
      const stroke =
        node.kind === "infra"
          ? node.status === "connected"
            ? infraKindColor(model.infraById.get(node.id)?.kind ?? "", palette)
            : palette.destructive
          : kindColor(node.kind, palette);
      const focused = isFocused(node.id);
      drawNode(ctx, node, {
        palette, stroke, fill: palette.popover,
        titleColor: palette.foreground, subColor: palette.mutedForeground,
        hovered: hoveredNodeId === node.id, focused, time,
      });
      const key = `${node.kind}:${node.id}`;
      drawNodePorts(ctx, node, stroke, focused, inputNodeIds.has(key), outputNodeIds.has(key));
    }

    if (selectedTrace) {
      const tone = traceStatusTone(selectedTrace.status);
      const highlight = tone === "destructive" ? palette.destructive : tone === "warning" ? palette.warning : palette.primary;
      const pulseAlpha = 0.35 + 0.35 * (0.5 + 0.5 * Math.sin(time / 280));
      for (const node of selectedTraceNodes(model, selectedTrace)) {
        const b = nodeBounds(node);
        ctx.save();
        ctx.strokeStyle = highlight;
        ctx.globalAlpha = focusOpacity(pulseAlpha, isFocused(node.id));
        ctx.lineWidth = 1.5;
        ctx.setLineDash([4, 2]);
        ctx.lineDashOffset = -(time / 110);
        ctx.beginPath();
        ctx.roundRect(b.left - 3, b.top - 3, b.right - b.left + 6, b.bottom - b.top + 6, 8);
        ctx.stroke();
        ctx.restore();
      }
    }

    for (const node of model.allNodes) {
      const key = `${node.kind}:${node.id}`;
      if (activeDragKeySet.has(key)) drawActiveDragBorder(ctx, node, time);
      if (placementConfirmation && placementConfirmationKeySet.has(key)) drawPlacementConfirmation(ctx, node, time);
    }

    ctx.restore();
  };

  function drawNodePorts(ctx: CanvasRenderingContext2D, node: ConnectionNode, color: string, focused: boolean, showIn: boolean, showOut: boolean) {
    if (!showIn && !showOut) return;
    const r = screenPx(3.5, 3.75);
    ctx.save();
    ctx.fillStyle = palette.background;
    ctx.strokeStyle = color;
    ctx.lineWidth = screenPx(1.8, 2);
    ctx.globalAlpha = focusOpacity(1, focused);
    for (const role of [showIn && "input", showOut && "output"] as const) {
      if (!role) continue;
      const at = portPos(node, role);
      ctx.beginPath();
      ctx.arc(at.x, at.y, r, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
    }
    ctx.restore();
  }

  function drawNode(ctx: CanvasRenderingContext2D, node: ConnectionNode, style: NodeStyle) {
    const b = nodeBounds(node);
    const boost = hoverFocus.active && style.focused ? 1 + 0.024 * (0.5 + 0.5 * Math.sin(style.time / 190)) : 1;

    ctx.save();
    if (boost !== 1) {
      ctx.translate(node.x, node.y);
      ctx.scale(boost, boost);
      ctx.translate(-node.x, -node.y);
    }

    const baseAlpha = palette.isDark ? (style.hovered ? 0.96 : 0.84) : style.hovered ? 1 : 0.97;
    ctx.fillStyle = style.fill;
    ctx.globalAlpha = focusOpacity(baseAlpha, style.focused);
    ctx.beginPath();
    ctx.roundRect(b.left, b.top, b.right - b.left, b.bottom - b.top, 10);
    ctx.fill();

    const trouble = node.kind === "infra" && node.status !== "connected";
    ctx.strokeStyle = style.stroke;
    ctx.globalAlpha = focusOpacity(trouble || style.hovered ? 1 : palette.isDark ? 0.8 : 0.85, style.focused);
    ctx.lineWidth = style.hovered ? screenPx(2.5, 2.75) : screenPx(1.75, 1.75);
    ctx.stroke();

    const expandedSize = !!node.size && node.size !== "small";
    if (expandedSize && node.kind === "bucket" && node.bucket) {
      drawBucketContent(ctx, node, b, style);
    } else if (expandedSize && node.kind === "eventbridge" && model.eventBridgeRuleById.has(node.id)) {
      drawEventBridgeContent(ctx, node, b, style, model.eventBridgeRuleById.get(node.id)!);
    } else if (expandedSize && node.kind === "function" && model.functionById.has(node.id)) {
      drawFunctionContent(ctx, node, b, style, model.functionById.get(node.id)!);
    } else if (expandedSize && node.kind === "extension") {
      drawCacheExtensionContent(ctx, node, b, style);
    } else if (expandedSize && node.kind === "infra" && model.infraById.has(node.id)) {
      drawExternalContent(ctx, node, b, style, model.infraById.get(node.id)!);
    } else {
      drawCompactContent(ctx, node, b, style);
    }
    ctx.restore();
  }

  function drawCompactContent(ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle) {
    const probe = node.kind === "infra" ? model.infraById.get(node.id) : undefined;
    const tag = probe ? (INFRA_TAG[normalizeTopologyExternalKind(probe.kind)] ?? "SVC") : (KIND_TAG[node.kind] ?? "•");
    const trouble = !!probe && probe.status !== "connected";
    const hy = nodeHeaderY(node);
    const canOpen = !!node.details?.length;

    ctx.font = `700 11px ${MONO}`;
    const chipW = Math.max(30, textWidth(ctx, tag) + 14);
    const chipX = b.left + 12;
    ctx.fillStyle = style.stroke;
    ctx.globalAlpha = focusOpacity(palette.isDark ? 0.18 : 0.14, style.focused);
    ctx.beginPath();
    ctx.roundRect(chipX, hy - 12, chipW, 24, 6);
    ctx.fill();
    ctx.strokeStyle = style.stroke;
    ctx.lineWidth = 1;
    ctx.globalAlpha = focusOpacity(0.7, style.focused);
    ctx.stroke();
    drawText(ctx, tag, chipX + chipW / 2, hy + 0.5, style.titleColor, focusOpacity(0.92, style.focused), `700 11px ${MONO}`, "center");

    const textX = chipX + chipW + 12;
    const textW = b.right - (canOpen ? 38 : 14) - textX;
    const detail = trouble ? probe!.status : node.sub;
    ctx.font = `600 15px ${SANS}`;
    drawText(ctx, fitCanvasText(ctx, node.fullLabel ?? node.label, textW), textX, detail ? hy - 8 : hy, style.titleColor, focusOpacity(1, style.focused), `600 15px ${SANS}`);
    if (detail) {
      ctx.font = `12px ${MONO}`;
      drawText(ctx, fitCanvasText(ctx, detail, textW), textX, hy + 11, trouble ? palette.destructive : style.subColor, focusOpacity(1, style.focused), `12px ${MONO}`);
    }

    if (!canOpen) return;
    const open = nodeOpen(node);
    const cx = b.right - TOGGLE_INSET;
    ctx.strokeStyle = style.subColor;
    ctx.globalAlpha = focusOpacity(0.9, style.focused);
    ctx.lineWidth = 1.75;
    ctx.lineCap = "round";
    ctx.lineJoin = "round";
    ctx.beginPath();
    if (open) { ctx.moveTo(cx - 5, hy - 2.5); ctx.lineTo(cx, hy + 2.5); ctx.lineTo(cx + 5, hy - 2.5); }
    else { ctx.moveTo(cx - 2.5, hy - 5); ctx.lineTo(cx + 2.5, hy); ctx.lineTo(cx - 2.5, hy + 5); }
    ctx.stroke();
    if (!open) return;

    const rowsTop = hy + CONNECTION_CANVAS.nodeHalfHeight;
    ctx.strokeStyle = style.stroke;
    ctx.globalAlpha = focusOpacity(0.25, style.focused);
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(b.left + 12, rowsTop);
    ctx.lineTo(b.right - 12, rowsTop);
    ctx.stroke();
    node.details!.forEach(([label, value], i) => {
      const y = rowsTop + 8 + DETAIL_ROW * (i + 0.5);
      drawText(ctx, label, b.left + 14, y, style.subColor, focusOpacity(1, style.focused), `12px ${MONO}`, "left");
      const labelW = textWidth(ctx, label);
      ctx.font = `500 13px ${SANS}`;
      drawText(ctx, fitCanvasText(ctx, value, b.right - b.left - 42 - labelW), b.right - 14, y, style.titleColor, focusOpacity(1, style.focused), `500 13px ${SANS}`, "right");
    });
  }

  function drawDetailCard(
    ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle,
    opts: {
      titleTrim: [number, number];
      badge?: string;
      panelAlpha: number;
      chip?: { text: string; height: number };
      rows: Array<[string, string]>;
      rowTopOffset: number;
      rowGap: number;
      labelAlpha?: number;
      footer?: string;
    },
  ) {
    const large = node.size === "large";
    const padX = large ? 18 : 14;
    const headerY = b.top + (large ? 24 : 18);
    const panelTop = headerY + 14;
    const panelW = b.right - b.left - padX * 2;
    const panelH = b.bottom - panelTop - padX;

    clipCard(ctx, b);
    drawText(ctx, trimText(node.label, panelW - opts.titleTrim[0], opts.titleTrim[1]), b.left + padX, headerY, style.titleColor, focusOpacity(palette.isDark ? 1 : 0.95, style.focused), `${large ? 13 : 12}px ${MONO}`);
    if (opts.badge) {
      drawText(ctx, opts.badge, b.right - padX, headerY, style.stroke, focusOpacity(0.86, style.focused), `${large ? 10 : 9}px ${MONO}`, "right");
    }
    fillBox(ctx, b.left + padX, panelTop, panelW, panelH, 10, style.stroke, focusOpacity(opts.panelAlpha, style.focused));
    if (opts.chip) {
      fillBox(ctx, b.left + padX + 10, panelTop + 10, panelW - 20, opts.chip.height, 9, style.stroke, focusOpacity(0.14, style.focused));
      drawText(ctx, opts.chip.text, b.left + padX + 18, panelTop + 10 + opts.chip.height / 2, style.stroke, focusOpacity(0.92, style.focused), `${large ? 11 : 10}px ${MONO}`);
    }
    drawKeyValueRows(ctx, opts.rows, b, padX, panelTop + opts.rowTopOffset, opts.rowGap, large ? 10 : 9, style, opts.labelAlpha);
    if (opts.footer) {
      drawText(ctx, trimText(opts.footer, panelW - 20, 34), b.left + padX + 10, b.bottom - padX - 10, style.subColor, focusOpacity(0.78, style.focused), `9px ${MONO}`);
    }
    ctx.restore();
  }

  function drawEventBridgeContent(ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle, rule: EventBridgeRuleSummary) {
    const large = node.size === "large";
    const panelW = b.right - b.left - (large ? 36 : 28);
    drawDetailCard(ctx, node, b, style, {
      titleTrim: [34, large ? 34 : 30],
      badge: rule.state === "ENABLED" ? "Live" : "Paused",
      panelAlpha: 0.1,
      rowTopOffset: large ? 18 : 16,
      rowGap: large ? 24 : 19,
      rows: [
        ["Schedule", trimText(rule.scheduleExpression, panelW - (large ? 74 : 70), large ? 34 : 32)],
        ["State", rule.state],
        ["Targets", `${rule.targets?.length ?? 0}`],
        ["Next", compactTimestamp(rule.nextRunAt, "pending")],
        ["Previous", compactTimestamp(rule.lastRunAt, "pending")],
      ],
    });
  }

  function drawFunctionContent(ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle, fn: FunctionSummary) {
    const large = node.size === "large";
    const panelW = b.right - b.left - (large ? 36 : 28);
    const chipH = large ? 24 : 22;
    const rows: Array<[string, string]> = [
      ["Memory", `${fn.memoryMB} MB`], ["Timeout", `${fn.timeoutSec}s`], ["Layers", `${fn.layers}`],
      ...(large ? [["Code", formatBytes(fn.codeSize)] as [string, string], ["Version", fn.version || "$LATEST"] as [string, string]] : []),
    ];
    drawDetailCard(ctx, node, b, style, {
      titleTrim: [8, large ? 30 : 22],
      panelAlpha: 0.12,
      chip: { text: trimText(fn.runtime, panelW - 28, large ? 34 : 24), height: chipH },
      rows,
      rowTopOffset: chipH + 28,
      rowGap: large ? 24 : 22,
      labelAlpha: 0.84,
      footer: large ? `Updated ${compactTimestamp(fn.lastModified)}` : undefined,
    });
  }

  function drawExternalContent(ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle, probe: InfraProbe) {
    const large = node.size === "large";
    const panelW = b.right - b.left - (large ? 36 : 28);
    const rows: Array<[string, string]> = [
      ["Host", trimText(probe.host, panelW - 84, large ? 26 : 22)],
      ["Port", `${probe.port}`],
      ["State", probe.status],
      ...(large ? [
        ["Latency", probe.latencyMs > 0 ? `${probe.latencyMs.toFixed(0)}ms` : "n/a"] as [string, string],
        ["Version", probe.version || "unknown"] as [string, string],
      ] : []),
    ];
    drawDetailCard(ctx, node, b, style, {
      titleTrim: [72, large ? 26 : 20],
      badge: INFRA_LABEL[probe.kind?.toLowerCase()] ?? (probe.kind || "External"),
      panelAlpha: 0.1,
      rowTopOffset: 18,
      rowGap: large ? 24 : 22,
      rows,
    });
  }

  function drawBucketContent(ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle) {
    const bucket = node.bucket!;
    const large = node.size === "large";
    const padX = large ? 18 : 14;
    const headerY = b.top + (large ? 24 : 18);
    const panelW = b.right - b.left - padX * 2;
    const previews = bucket.previewObjects ?? [];
    const startY = headerY + 34;

    clipCard(ctx, b);
    drawText(ctx, trimText(node.label, panelW - 74, large ? 22 : 18), b.left + padX, headerY, style.titleColor, focusOpacity(palette.isDark ? 1 : 0.95, style.focused), `${large ? 13 : 12}px ${MONO}`);
    drawText(ctx, formatBytes(bucket.totalSize), b.right - padX, headerY, style.stroke, focusOpacity(0.82, style.focused), `${large ? 10 : 9}px ${MONO}`, "right");
    drawText(ctx, `${bucket.objects} object${bucket.objects === 1 ? "" : "s"}`, b.left + padX, headerY + 18, style.subColor, focusOpacity(palette.isDark ? 0.88 : 0.82, style.focused), `${large ? 10 : 9}px ${MONO}`);

    if (node.view === "recent-artifacts") {
      const rows = previews.slice(0, large ? 4 : 3);
      const rowH = large ? 26 : 22;
      if (!rows.length) {
        drawText(ctx, "No recent artifacts available for this bucket yet.", b.left + padX, startY + 10, style.subColor, focusOpacity(0.88, style.focused), `10px ${MONO}`);
      } else {
        rows.forEach((obj, i) => {
          const y = startY + i * (rowH + 7);
          fillBox(ctx, b.left + padX, y, panelW, rowH, 9, style.stroke, focusOpacity(0.08, style.focused));
          drawText(ctx, trimText(bucketObjectLabel(obj.key), panelW - 78, large ? 24 : 18), b.left + padX + 10, y + rowH / 2, style.titleColor, focusOpacity(0.94, style.focused), `${large ? 10 : 9}px ${MONO}`);
          drawText(ctx, formatBytes(obj.size), b.right - padX - 10, y + rowH / 2, style.subColor, focusOpacity(0.82, style.focused), `${large ? 10 : 9}px ${MONO}`, "right");
        });
      }
    } else if (node.view === "artifact-grid") {
      const cols = large ? 6 : 5;
      const rows = large ? 5 : 4;
      const gap = large ? 8 : 7;
      const gH = b.bottom - padX - startY;
      const cellW = Math.max(14, (panelW - gap * (cols - 1)) / cols);
      const cellH = Math.max(14, (gH - gap * (rows - 1)) / rows);
      const filled = Math.min(previews.length, cols * rows);
      fillBox(ctx, b.left + padX - 4, startY - 4, panelW + 8, gH + 8, 12, style.stroke, focusOpacity(0.06, style.focused));
      for (let i = 0; i < cols * rows; i += 1) {
        const x = b.left + padX + (i % cols) * (cellW + gap);
        const y = startY + Math.floor(i / cols) * (cellH + gap);
        const isFilled = i < filled;
        ctx.save();
        ctx.fillStyle = isFilled ? bucketArtifactColor(previews[i]?.contentType ?? "", palette) : palette.mutedForeground;
        ctx.globalAlpha = isFilled ? 0.88 : 0.14;
        ctx.beginPath();
        ctx.roundRect(x, y, cellW, cellH, Math.min(8, Math.min(cellW, cellH) * 0.22));
        ctx.fill();
        if (isFilled) { ctx.strokeStyle = style.fill; ctx.globalAlpha = 0.22; ctx.lineWidth = 1; ctx.stroke(); }
        ctx.restore();
      }
    } else {
      const rows = previews.slice(0, large ? 4 : 3);
      const panelTop = startY - 7;
      const panelH = Math.max(large ? 108 : 100, b.bottom - panelTop - padX);
      const slots = Math.max(rows.length, large ? 4 : 3);
      const itemsTop = panelTop + (large ? 42 : 46);
      const bandH = Math.max(large ? 24 : 22, (panelTop + panelH - 12 - itemsTop) / Math.max(1, slots));
      const rowH = Math.min(large ? 28 : 24, Math.max(large ? 22 : 20, bandH - 8));
      fillBox(ctx, b.left + padX, panelTop, panelW, panelH, 10, style.stroke, focusOpacity(0.08, style.focused));
      drawText(ctx, "Preview dataset", b.left + padX + 10, panelTop + 15, style.subColor, focusOpacity(0.9, style.focused), `${large ? 11 : 10}px ${MONO}`);
      drawText(ctx, `${rows.length} recent`, b.right - padX - 10, panelTop + 15, style.stroke, focusOpacity(0.86, style.focused), `${large ? 11 : 10}px ${MONO}`, "right");
      if (rows.length) {
        rows.forEach((obj, i) => {
          const midY = itemsTop + bandH * i + bandH / 2;
          fillBox(ctx, b.left + padX + 8, midY - rowH / 2, panelW - 16, rowH, 8, style.stroke, focusOpacity(0.08, style.focused));
          drawText(ctx, `${i + 1}. ${trimText(bucketObjectLabel(obj.key), panelW - 84, large ? 30 : 22)}`, b.left + padX + 10, midY, style.titleColor, focusOpacity(0.92, style.focused), `${large ? 10 : 9}px ${MONO}`);
          drawText(ctx, formatBytes(obj.size), b.right - padX - 10, midY, style.subColor, focusOpacity(0.8, style.focused), `${large ? 10 : 9}px ${MONO}`, "right");
        });
      } else {
        splitTextLines("Switch to the recent artifacts or artifact grid view for a richer bucket preview.", panelW - 20, large ? 4 : 3, large ? 34 : 28).forEach((line, i) => {
          drawText(ctx, line, b.left + padX + 10, itemsTop + 10 + i * 16, style.titleColor, focusOpacity(0.92, style.focused), `${large ? 10 : 9}px ${MONO}`);
        });
      }
    }
    ctx.restore();
  }

  function drawCacheExtensionContent(ctx: CanvasRenderingContext2D, node: ConnectionNode, b: Bounds, style: NodeStyle) {
    const padX = 14;
    const headerY = b.top + 18;
    const panelTop = headerY + 16;
    const panelW = b.right - b.left - padX * 2;
    const panelH = b.bottom - panelTop - padX;
    const lambdaEdges = model.edges.functionToCache.filter((e) => e.to.id === node.id).sort((a, c) => a.from.y - c.from.y);
    const secretEdges = model.edges.cacheToSecret.filter((e) => e.from.id === node.id).sort((a, c) => a.to.y - c.to.y);
    const lambdaNames = [...new Set(lambdaEdges.map((e) => e.from.id))];
    const secretNames = [...new Set(secretEdges.map((e) => e.to.id))];
    const fnColor = kindColor("function", palette);
    const secColor = kindColor("secret", palette);
    const extColor = kindColor("extension", palette);
    const footerH = 40;
    const footerTop = b.bottom - padX - footerH;
    const bodyTop = panelTop + 14;
    const bodyH = Math.max(92, footerTop - 10 - bodyTop);
    const slotsTop = bodyTop + 30;
    const slotsBottom = footerTop - 18;
    const slotCount = Math.max(Math.min(lambdaNames.length, 4), Math.min(secretNames.length, 4), 3);
    const slotGap = slotCount <= 1 ? 0 : (slotsBottom - slotsTop) / Math.max(1, slotCount - 1);
    const chipW = Math.min(58, panelW * 0.27);
    const leftX = b.left + padX + 8;
    const rightX = b.right - padX - 8 - chipW;
    const cacheW = 46;
    const cacheH = Math.min(96, Math.max(80, bodyH - 18));
    const cacheX = b.left + (b.right - b.left - cacheW) / 2;
    const cacheY = bodyTop + (bodyH - cacheH) / 2;
    const cacheCX = cacheX + cacheW / 2;

    clipCard(ctx, b, 9);
    drawText(ctx, trimText(node.label, panelW - 52, 26), b.left + padX, headerY, style.titleColor, focusOpacity(palette.isDark ? 1 : 0.95, style.focused), `12px ${MONO}`);
    drawText(ctx, trimText(node.sub, 74, 14), b.right - padX, headerY, style.subColor, focusOpacity(0.82, style.focused), `9px ${MONO}`, "right");
    fillBox(ctx, b.left + padX, panelTop, panelW, panelH, 10, style.stroke, focusOpacity(0.08, style.focused));
    drawText(ctx, "callers", leftX, bodyTop + 10, fnColor, focusOpacity(0.82, style.focused), `8px ${MONO}`);
    drawText(ctx, "secrets", rightX + chipW, bodyTop + 10, secColor, focusOpacity(0.82, style.focused), `8px ${MONO}`, "right");

    fillBox(ctx, cacheX, cacheY, cacheW, cacheH, 12, extColor, focusOpacity(0.12, style.focused));
    ctx.strokeStyle = extColor;
    ctx.globalAlpha = focusOpacity(0.36, style.focused);
    ctx.lineWidth = 1.2;
    ctx.beginPath();
    ctx.moveTo(cacheCX, cacheY + 12);
    ctx.lineTo(cacheCX, cacheY + cacheH - 12);
    ctx.stroke();
    for (let i = 0; i < 3; i += 1) fillBox(ctx, cacheX + 10, cacheY + 16 + i * 18, cacheW - 20, 8, 4, extColor, focusOpacity(0.8, style.focused));
    drawText(ctx, "cache", cacheCX, cacheY + cacheH - 12, style.titleColor, focusOpacity(0.92, style.focused), `9px ${MONO}`, "center");

    const drawChips = (names: string[], side: "left" | "right", color: string) => {
      const visible = names.slice(0, 3);
      visible.forEach((label, i) => {
        const y = slotsTop + slotGap * i;
        const x = side === "left" ? leftX : rightX;
        fillBox(ctx, x, y - 9, chipW, 18, 7, color, focusOpacity(0.12, style.focused));
        ctx.strokeStyle = color;
        ctx.globalAlpha = focusOpacity(0.34, style.focused);
        ctx.lineWidth = 1.1;
        ctx.beginPath();
        ctx.moveTo(side === "left" ? x + chipW + 4 : cacheX + cacheW + 2, y);
        ctx.lineTo(side === "left" ? cacheX - 2 : x - 4, y);
        ctx.stroke();
        drawText(ctx, trimText(label, chipW - 16, 10), side === "left" ? x + 8 : x + chipW - 8, y + 0.5, style.titleColor, focusOpacity(0.92, style.focused), `9px ${MONO}`, side);
      });
      if (names.length > visible.length) {
        drawText(ctx, `+${names.length - visible.length} more`, side === "left" ? leftX + 4 : rightX + chipW - 4, Math.min(slotsBottom + 10, footerTop - 8), style.subColor, focusOpacity(0.76, style.focused), `8px ${MONO}`, side);
      }
    };
    drawChips(lambdaNames, "left", fnColor);
    drawChips(secretNames, "right", secColor);

    const metricW = Math.floor((panelW - 12) / 3);
    const metricY = footerTop + 8;
    [
      { color: fnColor, value: `${lambdaNames.length}`, label: "callers" },
      { color: extColor, value: `${model.traces.cacheActivity?.count ?? lambdaEdges.length}`, label: "reads" },
      { color: secColor, value: `${secretNames.length}`, label: "secrets" },
    ].forEach((m, i) => {
      const x = b.left + padX + i * (metricW + 6);
      fillBox(ctx, x, metricY, metricW, footerH - 8, 8, m.color, focusOpacity(0.1, style.focused));
      drawText(ctx, m.value, x + metricW / 2, metricY + 11, m.color, focusOpacity(0.94, style.focused), `11px ${MONO}`, "center");
      drawText(ctx, m.label, x + metricW / 2, metricY + 24, style.subColor, focusOpacity(0.76, style.focused), `8px ${MONO}`, "center");
    });
    ctx.restore();
  }

  function drawPlacementConfirmation(ctx: CanvasRenderingContext2D, node: ConnectionNode, time: number) {
    if (!placementConfirmation) return;
    const elapsed = (typeof performance !== "undefined" ? performance.now() : time) - placementConfirmation.startedAt;
    if (elapsed < 0 || elapsed > placementConfirmation.durationMs) return;
    const cycle = (elapsed % (placementConfirmation.durationMs / placementConfirmation.flashes)) / (placementConfirmation.durationMs / placementConfirmation.flashes);
    if (cycle > 0.56) return;
    const pulse = Math.sin((cycle / 0.56) * Math.PI);
    const b = nodeBounds(node);
    const inset = 3 + pulse * 2;
    ctx.save();
    ctx.strokeStyle = palette.warning;
    ctx.globalAlpha = 0.18 + pulse * 0.38;
    ctx.lineWidth = 1.4 + pulse * 0.8;
    ctx.shadowColor = palette.warning;
    ctx.shadowBlur = 5 + pulse * 5;
    ctx.beginPath();
    ctx.roundRect(b.left - inset, b.top - inset, b.right - b.left + inset * 2, b.bottom - b.top + inset * 2, node.kind === "extension" ? 11 : 10);
    ctx.stroke();
    ctx.restore();
  }

  function drawActiveDragBorder(ctx: CanvasRenderingContext2D, node: ConnectionNode, now: number) {
    const b = nodeBounds(node);
    const wave = 0.5 + 0.5 * Math.sin(now / 520);
    ctx.save();
    ctx.strokeStyle = node.kind === "infra" ? palette.warning : kindColor(node.kind, palette);
    ctx.globalAlpha = palette.isDark ? 0.42 + 0.12 * wave : 0.58 + 0.1 * wave;
    ctx.lineWidth = 1.5;
    ctx.setLineDash([7, 5]);
    ctx.lineDashOffset = -(now / 95);
    ctx.beginPath();
    ctx.roundRect(b.left - 5, b.top - 5, b.right - b.left + 10, b.bottom - b.top + 10, 10);
    ctx.stroke();
    ctx.restore();
  }
</script>

<Layer {render} />
