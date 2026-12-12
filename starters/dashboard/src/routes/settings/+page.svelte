<script lang="ts">
  import { resolve } from "$app/paths";
  import PageHeader from "$lib/components/PageHeader.svelte";
  import SettingsLayout, {
    type SettingsSection,
  } from "$lib/components/SettingsLayout.svelte";
  import Button from "$lib/components/Button.svelte";
  import HoldToDelete from "$lib/components/HoldToDelete.svelte";
  import {
    ArchiveIcon,
    ArrowCounterClockwiseIcon,
    TrashIcon,
  } from "phosphor-svelte";
  import { tick } from "svelte";
  import { getDemo } from "$lib/demo/store.svelte";
  import { getShell } from "$lib/shell.svelte";
  import { product } from "$lib/config";
  const shell = getShell();
  const demo = getDemo();
  let confirmDelete = $state("");
  const activeWorkspaces = $derived(
    demo.data.workspaces.filter((item) => !item.archivedAt),
  );
  const archivedWorkspaces = $derived(
    demo.data.workspaces.filter((item) => item.archivedAt),
  );
  let showArchived = $state(false);

  async function cancelDelete() {
    const id = confirmDelete;
    confirmDelete = "";
    await tick();
    document.getElementById(`delete-workspace-${id}`)?.focus();
  }
  function removeWorkspace(id: string) {
    demo.deleteWorkspace(id);
    confirmDelete = "";
  }
  const sections: SettingsSection[] = [
    { id: "workspaces", label: "Workspaces" },
    { id: "appearance", label: "Appearance" },
    { id: "navigation", label: "Navigation" },
    { id: "examples", label: "Layout examples" },
    { id: "keyboard", label: "Keyboard" },
    { id: "about", label: "About" },
  ];
</script>

<svelte:head
  ><title>Settings | {product.name}</title><meta
    name="description"
    content="Browser preferences and reusable dashboard settings patterns."
  /></svelte:head
>
<PageHeader
  title="Settings"
  description="Preferences for this dashboard and examples for the next one."
  dataLabel="Browser preferences"
/>

<SettingsLayout {sections}>
  {#snippet section(item: SettingsSection)}
    {#if item.id === "workspaces"}
      <header>
        <h2>Workspaces</h2>
        <p>
          Switch between isolated environments. Archive one to keep its data
          while it is out of use.
        </p>
      </header>
      <ul class="rows">
        {#each activeWorkspaces as workspace (workspace.id)}
          {@const isActive = demo.data.activeWorkspace === workspace.id}
          <li class="row" class:active={isActive}>
            <span class="row-main">
              <span class="row-title">{workspace.name}</span>
              <span class="row-sub"
                >{workspace.id} · {workspace.resources} resources</span
              >
            </span>
            {#if isActive}
              <span class="setting-value">Active</span>
            {:else}
              <Button onclick={() => (demo.data.activeWorkspace = workspace.id)}
                >Switch</Button
              >
            {/if}
            {#if workspace.id === "default"}
              <span class="icon-spacer"></span><span class="icon-spacer"></span>
            {:else}
              <button
                type="button"
                class="icon-btn"
                title="Archive: keep its data, stop using it"
                aria-label="Archive {workspace.name}"
                onclick={() => demo.archiveWorkspace(workspace.id, true)}
                ><ArchiveIcon size={12} /></button
              >
              <button
                type="button"
                id="delete-workspace-{workspace.id}"
                class="icon-btn danger"
                class:show={confirmDelete === workspace.id}
                aria-expanded={confirmDelete === workspace.id}
                aria-controls="delete-confirmation-{workspace.id}"
                title="Delete this workspace and all of its data"
                aria-label="Delete {workspace.name}"
                onclick={() => (confirmDelete = workspace.id)}
                ><TrashIcon size={12} /></button
              >
            {/if}
            {#if confirmDelete === workspace.id}
              <div class="row-confirmation">
                <HoldToDelete
                  id={workspace.id}
                  name={workspace.name}
                  description="Permanently removes its workers, queues and stored data. Shared activity stays."
                  onconfirm={() => removeWorkspace(workspace.id)}
                  oncancel={cancelDelete}
                />
              </div>
            {/if}
          </li>
        {/each}
      </ul>
      {#if archivedWorkspaces.length}
        <button
          type="button"
          class="archived-toggle"
          aria-expanded={showArchived}
          onclick={() => (showArchived = !showArchived)}
          >{showArchived ? "Hide" : "Show"} archived ({archivedWorkspaces.length})</button
        >
        {#if showArchived}
          <ul class="rows">
            {#each archivedWorkspaces as workspace (workspace.id)}
              <li class="row">
                <span class="row-main">
                  <span class="row-title">{workspace.name}</span>
                  <span class="row-sub"
                    >{workspace.id} · {workspace.resources} resources · archived</span
                  >
                </span>
                <Button
                  onclick={() => demo.archiveWorkspace(workspace.id, false)}
                  ><ArrowCounterClockwiseIcon size={10} />Restore</Button
                >
                <button
                  type="button"
                  id="delete-workspace-{workspace.id}"
                  class="icon-btn danger"
                  class:show={confirmDelete === workspace.id}
                  aria-expanded={confirmDelete === workspace.id}
                  aria-controls="delete-confirmation-{workspace.id}"
                  title="Delete this workspace and all of its data"
                  aria-label="Delete {workspace.name}"
                  onclick={() => (confirmDelete = workspace.id)}
                  ><TrashIcon size={12} /></button
                >
                {#if confirmDelete === workspace.id}
                  <div class="row-confirmation">
                    <HoldToDelete
                      id={workspace.id}
                      name={workspace.name}
                      description="Permanently removes its workers, queues and stored data. Shared activity stays."
                      onconfirm={() => removeWorkspace(workspace.id)}
                      oncancel={cancelDelete}
                    />
                  </div>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      {/if}
      <p class="note">
        Workspace changes apply to this browser session. Reloading restores the
        sample workspaces.
      </p>
    {:else if item.id === "appearance"}
      <header>
        <h2>Appearance</h2>
        <p>Choose a theme and how events read.</p>
      </header>
      <div class="setting">
        <div class="setting-label">
          <span>Theme</span><small
            >Saved in this browser. Applies across every section.</small
          >
        </div>
        <div class="controls" role="group" aria-label="Theme">
          <Button
            aria-pressed={shell.state.theme === "dark"}
            onclick={() => shell.setTheme("dark")}>Dark</Button
          ><Button
            aria-pressed={shell.state.theme === "light"}
            onclick={() => shell.setTheme("light")}>Light</Button
          >
        </div>
      </div>
      <div class="setting">
        <div class="setting-label">
          <span>Motion</span><small
            >Sidebar and submenu transitions follow your device’s reduced motion
            preference.</small
          >
        </div>
        <span class="setting-value">System preference</span>
      </div>
      <div class="setting">
        <div class="setting-label">
          <span>Event detail</span><small
            >Show a readable message, or the full event record as JSON.</small
          >
        </div>
        <div class="controls" role="group" aria-label="Event detail">
          <Button
            aria-pressed={shell.state.eventFormat === "formatted"}
            onclick={() => shell.setEventFormat("formatted")}>Formatted</Button
          ><Button
            aria-pressed={shell.state.eventFormat === "raw"}
            onclick={() => shell.setEventFormat("raw")}>Raw</Button
          >
        </div>
      </div>
      <div class="preview">
        <span class="preview-outer"
          ><span class="preview-inner"
            ><span></span><span></span><span></span></span
          ></span
        >
        <p>
          The outer canvas frames a rounded inset workspace. Thin separators and
          neutral surfaces carry the structure.
        </p>
      </div>
    {:else if item.id === "navigation"}
      <header>
        <h2>Navigation</h2>
        <p>
          A compact rail when you need space, a wider column when you need
          context.
        </p>
      </header>
      <div class="setting">
        <div class="setting-label">
          <span>Desktop sidebar</span><small
            >Both views keep every section accessible.</small
          >
        </div>
        <div class="controls" role="group" aria-label="Desktop sidebar">
          <Button
            aria-pressed={shell.state.collapsed}
            onclick={() => (shell.state.collapsed = true)}>Compact</Button
          ><Button
            aria-pressed={!shell.state.collapsed}
            onclick={() => (shell.state.collapsed = false)}>Expanded</Button
          >
        </div>
      </div>
      <div class="setting">
        <div class="setting-label">
          <span>Section information</span><small
            >Drag the sidebar above 296px to reveal summaries and supporting
            information. Narrower widths retain simple labels.</small
          >
        </div>
        <span class="setting-value">Adapts to width</span>
      </div>
      <div class="setting">
        <div class="setting-label">
          <span>Width</span><small
            >The last expanded width is saved in this browser. Double click the
            edge to restore 320px.</small
          >
        </div>
        <span class="setting-value">180–520px</span>
      </div>
      <p class="note">
        On phones, the header control opens navigation inline. The compact rail
        is a desktop layout.
      </p>
    {:else if item.id === "examples"}
      <header>
        <h2>Layout examples</h2>
        <p>Starting points for a future product’s screens.</p>
      </header>
      <a class="example-link" href={resolve("/section-template")}
        ><div>
          <span>Resource browser</span><small
            >A working resource list and detail pane. Collapse the list into
            horizontal pills while keeping the selected worker.</small
          >
        </div>
        <span aria-hidden="true">↗</span></a
      >
      <a
        class="example-link"
        href="{resolve('/section-template')}?example=skeleton"
        ><div>
          <span>Section skeleton</span><small
            >A static skeleton with a toolbar, summary, main content and
            details. A recommendation to adapt, with no final fields or actions.</small
          >
        </div>
        <span aria-hidden="true">↗</span></a
      >
      <a class="example-link" href={resolve("/foundation")}
        ><div>
          <span>UI foundation</span><small
            >Working controls, status treatments, typography and loading, empty
            and error states.</small
          >
        </div>
        <span aria-hidden="true">↗</span></a
      >
      <p class="note">
        Keep the shell and its interaction rules. Choose content, fields and
        actions around the job your next dashboard needs to do.
      </p>
    {:else if item.id === "keyboard"}
      <header>
        <h2>Keyboard</h2>
        <p>Every pointer gesture has a keyboard alternative.</p>
      </header>
      <dl class="shortcuts">
        <div>
          <dt>Toggle sidebar</dt>
          <dd><kbd>⌘ / Ctrl</kbd> <kbd>B</kbd></dd>
        </div>
        <div>
          <dt>Resize focused sidebar edge</dt>
          <dd><kbd>←</kbd> <kbd>→</kbd></dd>
        </div>
        <div>
          <dt>Reset focused sidebar edge</dt>
          <dd><kbd>Enter</kbd> or <kbd>Space</kbd></dd>
        </div>
        <div>
          <dt>Move focused canvas node</dt>
          <dd><kbd>Alt</kbd> + arrow key</dd>
        </div>
        <div>
          <dt>Close mobile navigation</dt>
          <dd><kbd>Esc</kbd></dd>
        </div>
      </dl>
      <p class="note">
        The sidebar shortcut leaves text fields alone. Nonessential animation
        stops when reduced motion is enabled.
      </p>
    {:else if item.id === "about"}
      <header>
        <h2>About this starter</h2>
        <p>A Svelte dashboard foundation drawn from Tarn’s interface.</p>
      </header>
      <div class="setting">
        <div class="setting-label">
          <span>Workspace</span><small>{product.subtitle}</small>
        </div>
        <span class="setting-value">{product.environment}</span>
      </div>
      <div class="setting">
        <div class="setting-label">
          <span>Interface</span><small
            >Svelte 5, locally bundled Geist fonts and a static SvelteKit build.</small
          >
        </div>
        <span class="setting-value">Reusable starter</span>
      </div>
      <div class="setting">
        <div class="setting-label">
          <span>Example data</span><small
            >Worker actions update sample data in this session. Reloading
            restores the fixtures.</small
          >
        </div>
        <span class="setting-value">Sample only</span>
      </div>
      <p class="note">
        These browser preferences work now. Add product settings here when your
        application has a real data layer and a persistence policy.
      </p>
    {/if}
  {/snippet}
</SettingsLayout>

<style>
  header {
    margin-bottom: 12px;
  }
  header p {
    font-size: 11.5px;
    color: var(--ink-tertiary);
    margin-top: 4px;
  }
  .setting {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    padding: 12px 0;
    border-top: 1px solid var(--line);
  }
  .setting-label {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }
  .setting-label > span,
  .example-link div > span {
    font-size: 12.5px;
    font-weight: 500;
  }
  small {
    display: block;
    color: var(--ink-tertiary);
    font-size: 11px;
    line-height: 1.6;
  }
  .controls {
    display: flex;
    gap: 6px;
    flex-shrink: 0;
  }
  .controls :global(button[aria-pressed="true"]) {
    border-color: var(--line-strong);
    background: var(--nav-active);
    color: var(--ink);
  }
  .rows {
    display: flex;
    flex-direction: column;
    gap: 2px;
    margin: 0;
    padding: 0;
    list-style: none;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
    padding: 7px 8px 7px 10px;
    border: 1px solid transparent;
    border-radius: var(--radius-control);
    transition:
      background var(--duration-fast),
      padding-left var(--duration-normal) var(--ease-out);
  }
  .row:hover {
    background: var(--hover-fill);
  }
  .row.active {
    padding-left: 18px;
  }
  .row-main {
    display: flex;
    flex: 1;
    flex-direction: column;
    min-width: 0;
  }
  .row-title {
    font-size: 12.5px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .row-sub {
    font: 10.5px var(--font-data);
    color: var(--ink-tertiary);
  }
  .row-confirmation {
    flex-basis: 100%;
    min-width: 0;
  }
  .icon-btn,
  .icon-spacer {
    width: 24px;
    height: 24px;
    flex-shrink: 0;
  }
  .icon-btn {
    display: grid;
    border: 0;
    background: transparent;
    place-items: center;
    border-radius: 6px;
    color: var(--ink-tertiary);
    opacity: 0;
    transition:
      opacity var(--duration-fast),
      color var(--duration-fast),
      background var(--duration-fast);
  }
  .row:hover .icon-btn,
  .icon-btn:focus-visible,
  .icon-btn.show {
    opacity: 1;
  }
  .icon-btn:hover {
    background: var(--hover-fill);
    color: var(--ink);
  }
  .icon-btn.danger:hover,
  .icon-btn.danger.show {
    color: var(--danger);
  }
  .icon-btn:focus-visible,
  .archived-toggle:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 1px;
  }
  .archived-toggle {
    margin-top: 8px;
    border: 0;
    background: transparent;
    padding: 4px 6px;
    border-radius: var(--radius-control);
    font-size: 11px;
    color: var(--ink-tertiary);
  }
  .archived-toggle:hover {
    background: var(--hover-fill);
    color: var(--ink);
  }
  @media (hover: none) {
    .icon-btn {
      opacity: 1;
    }
  }
  .setting-value {
    flex-shrink: 0;
    font: 10.5px var(--font-data);
    color: var(--ink-secondary);
  }
  .note {
    color: var(--ink-secondary);
    font-size: 11.5px;
    line-height: 1.7;
    border-top: 1px solid var(--line);
    padding-top: 12px;
    margin-top: 4px;
  }
  .preview {
    display: flex;
    align-items: center;
    gap: 16px;
    border-top: 1px solid var(--line);
    padding-top: 16px;
    margin-top: 4px;
  }
  .preview p {
    font-size: 11.5px;
    color: var(--ink-secondary);
    line-height: 1.7;
  }
  .preview-outer {
    display: block;
    width: 120px;
    height: 76px;
    padding: 6px 6px 6px 28px;
    border-radius: 8px;
    background: var(--canvas);
    border: 1px solid var(--line);
    flex-shrink: 0;
  }
  .preview-inner {
    display: flex;
    flex-direction: column;
    gap: 8px;
    height: 100%;
    padding: 12px 10px;
    border-radius: 5px;
    background: var(--surface);
    border: 1px solid var(--line);
  }
  .preview-inner span {
    height: 3px;
    background: var(--line-strong);
    border-radius: 2px;
  }
  .preview-inner span:last-child {
    width: 55%;
  }
  .example-link {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 24px;
    border-top: 1px solid var(--line);
    padding: 14px 0;
    text-decoration: none;
  }
  .example-link small {
    margin-top: 5px;
  }
  .example-link:hover div > span {
    color: var(--accent);
  }
  .example-link > span {
    color: var(--ink-tertiary);
  }
  .shortcuts {
    margin: 0;
  }
  .shortcuts div {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    border-top: 1px solid var(--line);
    padding: 12px 0;
    font-size: 11.5px;
  }
  dd {
    margin: 0;
    color: var(--ink-secondary);
  }
  kbd {
    display: inline-block;
    padding: 2px 5px;
    border: 1px solid var(--line-strong);
    border-radius: 4px;
    font: 10.5px var(--font-data);
  }
  @media (max-width: 640px) {
    .setting {
      align-items: flex-start;
      flex-direction: column;
      gap: 10px;
    }
    .controls {
      flex-wrap: wrap;
    }
    .shortcuts div {
      flex-wrap: wrap;
    }
    .preview {
      align-items: flex-start;
    }
  }
</style>
