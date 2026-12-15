<script lang="ts">
  import { CaretRightIcon, CheckIcon } from "phosphor-svelte";
  import type { ConnectionNode, NodeSide, NodeSize, NodeView } from "../types";

  export interface ContextMenuViewOption {
    id: NodeView;
    label: string;
  }

  let {
    node,
    x,
    y,
    views,
    supportedSizes,
    redisTarget,
    configTab,
    onClose,
    onSetInputSide,
    onSetOutputSide,
    onSetSize,
    onSetView,
    onNavigate,
  }: {
    node: ConnectionNode;
    x: number;
    y: number;
    views: ReadonlyArray<ContextMenuViewOption>;
    supportedSizes: ReadonlyArray<NodeSize>;
    redisTarget: string | null;
    configTab: string | null;
    onClose: () => void;
    onSetInputSide: (side: NodeSide) => void;
    onSetOutputSide: (side: NodeSide) => void;
    onSetSize: (size: NodeSize) => void;
    onSetView: (view: NodeView) => void;
    onNavigate: (tab: string) => void;
  } = $props();

  const SIDES: ReadonlyArray<readonly [NodeSide, string]> = [
    ["left", "← Left"],
    ["right", "→ Right"],
    ["top", "↑ Top"],
    ["bottom", "↓ Bottom"],
  ];
  const SIZES: ReadonlyArray<readonly [NodeSize, string]> = [
    ["small", "Small"],
    ["medium", "Medium"],
    ["large", "Large"],
  ];

  type SubMenuId = "input" | "output" | "size" | "view";
  let menuEl = $state<HTMLDivElement | null>(null);
  let openSub = $state<SubMenuId | null>(null);
  let pos = $state<{ left: number; top: number; flipSub: boolean }>({ left: 0, top: 0, flipSub: false });

  $effect(() => {
    const el = menuEl;
    const vw = typeof window !== "undefined" ? window.innerWidth : 1280;
    const vh = typeof window !== "undefined" ? window.innerHeight : 800;
    const w = el?.offsetWidth ?? 168;
    const h = el?.offsetHeight ?? 240;
    const left = Math.max(8, Math.min(x, vw - w - 8));
    const top = Math.max(8, Math.min(y, vh - h - 8));
    pos = { left, top, flipSub: left + w + 148 > vw };
  });

  $effect(() => {
    if (typeof window === "undefined") return;
    const onPointerDown = (e: PointerEvent) => {
      if (menuEl && !menuEl.contains(e.target as Node)) onClose();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("blur", onClose);
    return () => {
      window.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeyDown, true);
      window.removeEventListener("blur", onClose);
    };
  });

  function choose(fn: () => void) {
    fn();
    onClose();
  }

  const subMenus = $derived([
    {
      id: "input" as const,
      title: "Input port",
      current: node.inputSide ?? "left",
      options: SIDES.map(([val, label]) => ({ val, label, disabled: false })),
      select: (v: string) => onSetInputSide(v as NodeSide),
    },
    {
      id: "output" as const,
      title: "Output port",
      current: node.outputSide ?? "right",
      options: SIDES.map(([val, label]) => ({ val, label, disabled: false })),
      select: (v: string) => onSetOutputSide(v as NodeSide),
    },
    {
      id: "size" as const,
      title: "Size",
      current: node.size ?? "small",
      options: SIZES.map(([val, label]) => ({ val, label, disabled: !supportedSizes.includes(val) })),
      select: (v: string) => onSetSize(v as NodeSize),
      sepBefore: true,
    },
    ...(views.length > 1
      ? [
          {
            id: "view" as const,
            title: "View",
            current: node.view ?? "standard",
            options: views.map((v) => ({ val: v.id, label: v.label, disabled: false })),
            select: (v: string) => onSetView(v as NodeView),
            sepBefore: true,
          },
        ]
      : []),
  ]);
</script>

<div
  bind:this={menuEl}
  role="menu"
  tabindex="-1"
  aria-label="{node.label} options"
  class="fixed z-50 min-w-36 rounded-lg border border-foreground/10 bg-popover/90 p-1 text-popover-foreground shadow-md backdrop-blur-2xl backdrop-saturate-150 select-none dark"
  style:left="{pos.left}px"
  style:top="{pos.top}px"
  oncontextmenu={(e) => e.preventDefault()}
>
  <div class="px-1.5 pb-0.5 pt-1 font-mono text-[10px] font-medium uppercase tracking-wide text-muted-foreground/60">
    {node.label}
  </div>
  <div role="separator" class="-mx-1 my-1 h-px bg-foreground/10"></div>

  {#each subMenus as sub (sub.id)}
    {#if sub.sepBefore}
      <div role="separator" class="-mx-1 my-1 h-px bg-foreground/10"></div>
    {/if}
    <div
      class="relative"
      role="none"
      onpointerenter={() => (openSub = sub.id)}
      onpointerleave={() => { if (openSub === sub.id) openSub = null; }}
    >
      <button
        type="button"
        role="menuitem"
        aria-haspopup="menu"
        aria-expanded={openSub === sub.id}
        class="flex w-full cursor-default items-center gap-1.5 rounded-md px-1.5 py-1 text-left text-sm outline-none hover:bg-foreground/10 focus-visible:bg-foreground/10 {openSub === sub.id ? 'bg-foreground/10' : ''}"
        onclick={() => (openSub = openSub === sub.id ? null : sub.id)}
      >
        <span>{sub.title}</span>
        <CaretRightIcon size={12} class="ml-auto opacity-70" />
      </button>

      {#if openSub === sub.id}
        <div
          role="menu"
          tabindex="-1"
          class="absolute top-0 z-50 min-w-32 rounded-lg border border-foreground/10 bg-popover/95 p-1 text-popover-foreground shadow-lg backdrop-blur-2xl backdrop-saturate-150 {pos.flipSub ? 'right-full mr-1' : 'left-full ml-1'}"
        >
          {#each sub.options as opt (opt.val)}
            <button
              type="button"
              role="menuitemradio"
              aria-checked={sub.current === opt.val}
              disabled={opt.disabled}
              class="relative flex w-full cursor-default items-center rounded-md py-1 pl-1.5 pr-7 text-left text-sm outline-none hover:bg-foreground/10 focus-visible:bg-foreground/10 disabled:pointer-events-none disabled:opacity-40"
              onclick={() => choose(() => sub.select(opt.val))}
            >
              <span>{opt.label}</span>
              {#if sub.current === opt.val}
                <span class="pointer-events-none absolute right-2 flex items-center justify-center">
                  <CheckIcon size={13} />
                </span>
              {/if}
            </button>
          {/each}
        </div>
      {/if}
    </div>
  {/each}

  {#if redisTarget}
    <div role="separator" class="-mx-1 my-1 h-px bg-foreground/10"></div>
    <button
      type="button"
      role="menuitem"
      class="flex w-full cursor-default items-center rounded-md px-1.5 py-1 text-left text-sm outline-none hover:bg-foreground/10 focus-visible:bg-foreground/10"
      onclick={() => choose(() => onNavigate(`redis?target=${encodeURIComponent(redisTarget)}`))}
    >
      Open in Redis Viewer
    </button>
  {/if}

  {#if configTab}
    <div role="separator" class="-mx-1 my-1 h-px bg-foreground/10"></div>
    <button
      type="button"
      role="menuitem"
      class="flex w-full cursor-default items-center rounded-md px-1.5 py-1 text-left text-sm outline-none hover:bg-foreground/10 focus-visible:bg-foreground/10"
      onclick={() => choose(() => onNavigate(configTab))}
    >
      View config
    </button>
  {/if}
</div>
