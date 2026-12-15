export function hashParams(): URLSearchParams {
  return new URLSearchParams(window.location.hash.split("?")[1] ?? "");
}

export function replaceHash(tab: string, params?: Record<string, string | null | undefined>) {
  const sp = new URLSearchParams();
  if (params) {
    for (const [k, v] of Object.entries(params)) {
      if (v) sp.set(k, v);
    }
  }
  const qs = sp.toString();
  history.replaceState(null, "", qs ? `#${tab}?${qs}` : `#${tab}`);
}

export function readBoolLS(key: string): boolean {
  try {
    return localStorage.getItem(key) === "true";
  } catch {
    return false;
  }
}

export function writeBoolLS(key: string, value: boolean) {
  try {
    localStorage.setItem(key, String(value));
  } catch {}
}

/** Up/Down move through a list. `horizontal` adds Left/Right for chip rows; lists leave those to the filter input. */
export function handleArrowNav<T>(
  e: KeyboardEvent,
  items: T[],
  currentId: string | null | undefined,
  getId: (item: T) => string,
  onSelect: (id: string, item: T) => void,
  horizontal = false,
) {
  const forward = e.key === "ArrowDown" || (horizontal && e.key === "ArrowRight");
  const back = e.key === "ArrowUp" || (horizontal && e.key === "ArrowLeft");
  if ((!forward && !back) || items.length === 0) return;
  e.preventDefault();
  const idx = items.findIndex((item) => getId(item) === currentId);
  const next = forward ? Math.min(items.length - 1, idx + 1) : Math.max(0, idx - 1);
  onSelect(getId(items[next]), items[next]);
}
