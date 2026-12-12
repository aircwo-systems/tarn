<script lang="ts">
  import type { Component } from "svelte";
  import { TrayIcon } from "phosphor-svelte";

  let { icon: Icon = TrayIcon, message = "No items yet." }: { icon?: Component<{ size?: number; strokeWidth?: number }>; message?: string } = $props();
</script>

<div class="flex flex-col items-center justify-center gap-2 py-10 text-muted-foreground/70">
  <Icon size={28} strokeWidth={1} />
  <p class="text-sm">{message}</p>
</div>
