<script lang="ts">
  import { untrack } from "svelte";
  import { PaperPlaneTiltIcon } from "phosphor-svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import { tryOperation, type TryOperationResponse } from "#lib/api";
  import { formatJSONForViewer } from "#lib/json-format";

  type Param = { name: string; in: string; required?: boolean };

  let { apiId, method, path, params = [], hasBody = false, example }: {
    apiId: string; method: string; path: string; params?: Param[]; hasBody?: boolean; example?: unknown;
  } = $props();

  const ANY_METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE"];
  let chosenMethod = $state(untrack(() => (method === "ANY" ? "GET" : method)));
  let values = $state<Record<string, string>>({});
  let body = $state(untrack(() => (example === undefined ? (hasBody ? "{}" : "") : JSON.stringify(example, null, 2))));
  let sending = $state(false), error = $state<string | null>(null), result = $state<TryOperationResponse | null>(null);
  let ctrl: AbortController | undefined;

  const key = (p: Param) => `${p.in}:${p.name}`;
  const sendsBody = $derived(hasBody && !["GET", "HEAD", "DELETE"].includes(chosenMethod));
  const missing = $derived(params.filter((p) => p.required && !values[key(p)]?.trim()));
  const resultView = $derived(result ? formatJSONForViewer(result.body) : null);
  const statusTone = (c: number): Tone => (c >= 500 ? "red" : c >= 400 ? "amber" : "green");
  const collect = (loc: string) => Object.fromEntries(params.filter((p) => p.in === loc && values[key(p)]?.trim()).map((p) => [p.name, values[key(p)]]));

  async function send() {
    ctrl?.abort(); ctrl = new AbortController(); sending = true; error = null;
    try {
      const resolvedPath = path.replace(/\{([A-Za-z0-9_]+)\}/g, (_, n: string) => encodeURIComponent(values[`path:${n}`] ?? ""));
      result = await tryOperation(apiId, { method: chosenMethod, path: resolvedPath, query: collect("query"), headers: collect("header"), body: sendsBody ? body : undefined }, ctrl.signal);
    } catch (err) {
      if (!ctrl.signal.aborted) { result = null; error = err instanceof Error ? err.message : String(err); }
    } finally { sending = false; }
  }
  const fld = "border border-[var(--border-subtle)] rounded-lg bg-[var(--bg-stage)] text-[var(--text-primary)] font-mono text-[11px] outline-none focus:border-[var(--border-focus)]";
</script>

<div class="flex flex-col gap-2 mt-1.5 pt-2.5 border-t border-dashed border-[var(--border-subtle)]">
  <div class="flex items-center gap-2">
    <p class="flex-1 font-mono text-[10px] text-[var(--text-tertiary)]">Try it</p>
    {#if method === "ANY"}
      <select class="{fld} h-[26px] px-1.5" bind:value={chosenMethod} aria-label="Method">{#each ANY_METHODS as m (m)}<option value={m}>{m}</option>{/each}</select>
    {/if}
    <RcButton small variant="primary" onclick={send} disabled={sending || missing.length > 0} title={missing.length ? `Fill in ${missing.map((p) => p.name).join(", ")}` : "Send request"}>
      <PaperPlaneTiltIcon size={12} />{sending ? "Sending…" : "Send"}
    </RcButton>
  </div>

  {#if params.length}
    <div class="flex flex-col gap-1">
      {#each params as p (key(p))}
        <label class="grid grid-cols-[minmax(0,9rem)_3.5rem_minmax(0,1fr)] items-center gap-2">
          <span class="truncate font-mono text-[11px] text-[var(--text-primary)]">{p.name}</span>
          <span class="font-mono text-[10px] text-[var(--text-tertiary)]">{p.in}</span>
          <input class="{fld} h-[26px] px-2 min-w-0" type="text" bind:value={values[key(p)]} placeholder={p.required ? "required" : "optional"} spellcheck="false" autocomplete="off" />
        </label>
      {/each}
    </div>
  {/if}

  {#if sendsBody}<textarea class="{fld} px-2.5 py-2 leading-relaxed resize-y" bind:value={body} rows={Math.min(14, Math.max(4, body.split("\n").length))} spellcheck="false" aria-label="Request body"></textarea>{/if}
  {#if error}<p class="text-[11px] text-[var(--accent-red)]">{error}</p>{/if}

  {#if result}
    <div class="flex flex-col gap-1.5">
      <div class="flex items-center gap-2 min-w-0">
        <RcTonePill tone={statusTone(result.status)}>{result.status}</RcTonePill>
        <span class="shrink-0 font-mono text-[11px] text-[var(--text-secondary)]">{result.durationMs} ms</span>
        <span class="min-w-0 truncate font-mono text-[10.5px] text-[var(--text-tertiary)]" title={result.url}>{result.url}</span>
      </div>
      <p class="font-mono text-[10px] text-[var(--text-tertiary)]">Response body{result.headers["Content-Type"] ? ` · ${result.headers["Content-Type"]}` : ""}</p>
      {#if result.body}
        <pre class="rc-code max-h-[20rem] border border-[var(--border-subtle)] bg-[var(--bg-stage)] text-[var(--text-primary)]">{#if resultView}{@html resultView.formattedHtml}{:else}{result.body}{/if}</pre>
        {#if result.truncated}<p class="text-[11px] text-[var(--text-tertiary)]">Body truncated at 1 MB.</p>{/if}
      {:else}<p class="text-[11px] text-[var(--text-tertiary)]">Empty body.</p>{/if}
      <details>
        <summary class="cursor-pointer font-mono text-[10px] text-[var(--text-tertiary)] hover:text-[var(--text-secondary)]">Response headers · {Object.keys(result.headers).length}</summary>
        <div class="flex flex-col gap-0.5 mt-1.5">
          {#each Object.entries(result.headers).sort(([a], [b]) => a.localeCompare(b)) as [k, v] (k)}<div class="flex gap-2 font-mono text-[11px]"><span class="shrink-0 text-[var(--text-tertiary)]">{k}</span><span class="text-[var(--text-secondary)] break-all">{v}</span></div>{/each}
        </div>
      </details>
    </div>
  {/if}
</div>
