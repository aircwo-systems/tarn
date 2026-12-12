<script lang="ts">
  import type { Snippet } from "svelte";
  let {
    title,
    description,
    actions,
    children,
  }: {
    title: string;
    description?: string;
    actions?: Snippet;
    children: Snippet;
  } = $props();
</script>

<section class="panel" aria-label={title}>
  <header>
    <div>
      <h2>{title}</h2>
      {#if description}<p>{description}</p>{/if}
    </div>
    {#if actions}<div class="actions">{@render actions()}</div>{/if}
  </header>
  {@render children()}
</section>

<style>
  /* Groups have no card chrome: space and the title separate them. */
  .panel {
    min-width: 0;
    padding: 6px 2px 22px;
  }
  header {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: var(--space-4);
    padding-bottom: var(--space-4);
  }
  p {
    color: var(--ink-tertiary);
    font-size: 12px;
    margin-top: var(--space-1);
  }
  .actions {
    flex-shrink: 0;
  }
</style>
