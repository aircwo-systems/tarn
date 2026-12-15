import { onDestroy } from "svelte";

/** Copies text and tracks which field should display success feedback. */
export function createCopier() {
  let copied = $state<string | null>(null);
  let timer: ReturnType<typeof setTimeout> | undefined;
  let destroyed = false;
  onDestroy(() => {
    destroyed = true;
    clearTimeout(timer);
  });

  return {
    get copied() {
      return copied;
    },
    /** Drops the feedback when the copied content is replaced. */
    reset() {
      clearTimeout(timer);
      copied = null;
    },
    async copy(text: string, field: string) {
      try {
        await navigator.clipboard.writeText(text);
        if (destroyed) return;
        copied = field;
        clearTimeout(timer);
        timer = setTimeout(() => (copied = null), 1600);
      } catch {
        // Clipboard access may be unavailable in this browser context.
      }
    },
  };
}
