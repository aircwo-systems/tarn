<script lang="ts">
  import { nodeBounds, type TopologyGraphModel, type ViewportTransform } from "../topology-connection-model";
  import { infraKindColor, kindColor, type TopologyCanvasPalette } from "../topology-canvas-theme";
  import type { ConnectionNode } from "../types";

  const W = 220;
  const H = 132;
  const PAD = 10;
  const PLOT_W = W - PAD * 2;
  const PLOT_H = H - PAD * 2;

  let { model, palette, viewportTransform, viewportWidth, viewportHeight, onFocusCanvas = (_x: number, _y: number) => {} }: {
    model: TopologyGraphModel;
    palette: TopologyCanvasPalette;
    viewportTransform: ViewportTransform;
    viewportWidth: number;
    viewportHeight: number;
    onFocusCanvas?: (x: number, y: number) => void;
  } = $props();

  let miniMapElement = $state<HTMLDivElement | null>(null);
  const clamp = (v: number, min: number, max: number) => Math.min(max, Math.max(min, v));
  const mx = (x: number) => PAD + (x / model.canvasSize.width) * PLOT_W;
  const my = (y: number) => PAD + (y / model.canvasSize.height) * PLOT_H;

  const allNodes = $derived(
    model.allNodes.map((node) => ({
      node,
      stroke:
        node.kind === "infra"
          ? node.status === "connected"
            ? infraKindColor(model.infraById.get(node.id)?.kind ?? "", palette)
            : palette.destructive
          : kindColor(node.kind, palette),
    })),
  );

  const allEdges = $derived(
    model.allEdges.map((edge, i) => ({
      edge,
      key: `${edge.from.kind}:${edge.from.id}→${edge.to.kind}:${edge.to.id}:${i}`,
    })),
  );

  const visibleRect = $derived.by(() => {
    const { width: cw, height: ch } = model.canvasSize;
    const { scale, offsetX, offsetY } = viewportTransform;
    return {
      left: clamp(-offsetX / scale, 0, cw),
      top: clamp(-offsetY / scale, 0, ch),
      right: clamp((viewportWidth - offsetX) / scale, 0, cw),
      bottom: clamp((viewportHeight - offsetY) / scale, 0, ch),
    };
  });

  const showMiniMap = $derived(
    model.hasData &&
      (visibleRect.left > 1 || visibleRect.top > 1 ||
        visibleRect.right < model.canvasSize.width - 1 || visibleRect.bottom < model.canvasSize.height - 1),
  );

  function handlePointerDown(event: PointerEvent) {
    if (!miniMapElement) return;
    const rect = miniMapElement.getBoundingClientRect();
    const lx = clamp(event.clientX - rect.left, PAD, PAD + PLOT_W);
    const ly = clamp(event.clientY - rect.top, PAD, PAD + PLOT_H);
    onFocusCanvas(((lx - PAD) / PLOT_W) * model.canvasSize.width, ((ly - PAD) / PLOT_H) * model.canvasSize.height);
  }

  function minimapNodeRect(node: ConnectionNode) {
    const b = nodeBounds(node);
    const x = mx(b.left);
    const y = my(b.top);
    return { x, y, width: Math.max(4, mx(b.right) - x), height: Math.max(3, my(b.bottom) - y) };
  }
</script>

{#if showMiniMap}
  <div
    bind:this={miniMapElement}
    class="absolute bottom-3 right-3 z-20"
    role="button"
    tabindex="0"
    aria-label="Mini-map"
    onpointerdown={handlePointerDown}
  >
    <svg width={W} height={H} viewBox={`0 0 ${W} ${H}`} class="block">
      <rect x={0.5} y={0.5} width={W - 1} height={H - 1} rx={16} fill={palette.popover} fill-opacity={0.82} stroke={palette.border} />
      {#each allEdges as { edge, key } (key)}
        <line
          x1={mx(edge.from.x)} y1={my(edge.from.y)} x2={mx(edge.to.x)} y2={my(edge.to.y)}
          stroke={palette.mutedForeground} stroke-opacity={palette.isDark ? 0.26 : 0.18} stroke-width={1} stroke-linecap="round"
        />
      {/each}
      {#each allNodes as { node, stroke } (`${node.kind}:${node.id}`)}
        {@const r = minimapNodeRect(node)}
        <rect x={r.x} y={r.y} width={r.width} height={r.height} rx={3} fill={palette.background} fill-opacity={0.95} {stroke} stroke-width={1.2} />
      {/each}
      <rect
        x={mx(visibleRect.left)} y={my(visibleRect.top)}
        width={Math.max(14, mx(visibleRect.right) - mx(visibleRect.left))}
        height={Math.max(10, my(visibleRect.bottom) - my(visibleRect.top))}
        rx={8} fill={palette.warning} fill-opacity={0.08} stroke={palette.warning} stroke-width={1.3}
      />
    </svg>
  </div>
{/if}
