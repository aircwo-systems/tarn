<script lang="ts">
  import { Layer, type Render } from "svelte-canvas";
  import type { TopologyGraphModel, ViewportTransform } from "../topology-connection-model";
  import type { TopologyCanvasPalette } from "../topology-canvas-theme";

  const GRID_STEP = 30;
  const TILE_SCALE = 4;
  const MONO_FONT = '"JetBrains Mono Variable", "SF Mono", ui-monospace, monospace';
  let dotTile: { colour: string; pattern: CanvasPattern } | undefined;

  let { model, palette, viewportTransform }: {
    model: TopologyGraphModel;
    palette: TopologyCanvasPalette;
    viewportTransform: ViewportTransform;
  } = $props();

  const align = (v: number) => Math.floor((v - 15) / GRID_STEP) * GRID_STEP + 15;

  function dotPattern(ctx: CanvasRenderingContext2D, colour: string): CanvasPattern | null {
    if (dotTile?.colour === colour) return dotTile.pattern;
    const tile = document.createElement("canvas");
    tile.width = tile.height = GRID_STEP * TILE_SCALE;
    const tc = tile.getContext("2d");
    if (!tc) return null;
    tc.fillStyle = colour;
    tc.beginPath();
    tc.arc((GRID_STEP / 2) * TILE_SCALE, (GRID_STEP / 2) * TILE_SCALE, 1.1 * TILE_SCALE, 0, Math.PI * 2);
    tc.fill();
    const pattern = ctx.createPattern(tile, "repeat");
    if (!pattern) return null;
    pattern.setTransform(new DOMMatrix().scale(1 / TILE_SCALE));
    dotTile = { colour, pattern };
    return pattern;
  }

  const render: Render = ({ context: ctx, width, height }) => {
    const { scale, offsetX, offsetY } = viewportTransform;
    const startX = align(-offsetX / scale) - GRID_STEP * 2;
    const startY = align(-offsetY / scale) - GRID_STEP * 2;
    const endX = align((width - offsetX) / scale) + GRID_STEP * 2;
    const endY = align((height - offsetY) / scale) + GRID_STEP * 2;

    ctx.fillStyle = palette.background;
    ctx.fillRect(0, 0, width, height);

    ctx.save();
    ctx.translate(offsetX, offsetY);
    ctx.scale(scale, scale);

    const pattern = dotPattern(ctx, palette.foreground);
    if (pattern) {
      ctx.fillStyle = pattern;
      ctx.globalAlpha = palette.isDark ? 0.14 : 0.45;
      ctx.fillRect(startX - 15, startY - 15, endX - startX + 30, endY - startY + 30);
    }

    ctx.font = `600 15px ${MONO_FONT}`;
    ctx.textAlign = "left";
    ctx.textBaseline = "middle";
    for (const s of model.sections) {
      ctx.globalAlpha = palette.isDark ? 0.16 : 0.22;
      ctx.strokeStyle = palette.foreground;
      ctx.lineWidth = 1.25;
      ctx.beginPath();
      ctx.roundRect(s.x, s.y - 6, s.width, s.height + 6, 14);
      ctx.stroke();
      ctx.globalAlpha = palette.isDark ? 0.75 : 0.85;
      ctx.fillStyle = palette.mutedForeground;
      ctx.fillText(`${s.label.toUpperCase()} · ${s.count}`, s.x + 18, s.y + 16);
    }

    if (!model.hasData) {
      ctx.fillStyle = palette.isDark ? palette.mutedForeground : palette.foreground;
      ctx.globalAlpha = 0.5;
      ctx.font = `11px ${MONO_FONT}`;
      ctx.textAlign = "center";
      ctx.textBaseline = "middle";
      ctx.fillText("No architecture data", model.canvasSize.width / 2, model.canvasSize.height / 2);
    }
    ctx.restore();
  };
</script>

<Layer {render} />
