# Component guide

Reusable components live in `src/lib/components/`. Worker-specific examples live in `src/lib/demo/components/`. The reusable components do not import the worker model or sample store.

## Interfaces

| Component            | Main inputs                                                               | Responsibility                                                 |
| -------------------- | ------------------------------------------------------------------------- | -------------------------------------------------------------- |
| `AppShell`           | `navigation`, `children`, optional `settingsHref`                         | Rounded inset frame and shell keyboard controls                |
| `Sidebar`            | Navigation and bound collapsed/mobile state                               | Resizable detail column, centered icon rail, theme dock        |
| `SettingsLayout`     | `sections`, `section` snippet                                             | Sticky submenu, section jumps and scroll tracking              |
| `ResourceLayout`     | `label`, `items`, `selectedId`, `onselect`, `children`, bound `collapsed` | Vertical resource submenu that collapses into horizontal pills |
| `SectionSkeleton`    | No inputs                                                                 | Static generic layout recommendation                           |
| `PageHeader`         | Title, description, optional `toolbar` and actions/data label             | Compact heading, flexible filter slot and sidebar toggle       |
| `TopologyCanvas`     | Nodes, edges, selection, bound expanded state                             | Dotted connection canvas with draggable nodes                  |
| `Button`             | Native button attributes, `variant`, `children`                           | Consistent action treatment                                    |
| `StatusBadge`        | `label`, `tone`                                                           | A named state with color and a dot                             |
| `MetricStrip`        | `metrics`                                                                 | A divided set of operational measurements                      |
| `Sparkline`          | `values`, `label`                                                         | A small historical line with a text alternative                |
| `Panel`              | `title`, optional description/actions, `children`                         | Borderless section heading and composable content              |
| `ResourceTable<Row>` | Rows, columns, cell snippet, optional selection                           | Semantic inventory table                                       |
| `StateView`          | A loading, empty, or error state                                          | A bounded message with a retry action when needed              |
| `TokenFilter`        | `tokens` (bindable), optional `label`, `placeholder`                      | Token filter for header toolbars                               |
| `ActivityCube`       | `href`, `label`, `values`, optional `severity`, `tone`, `rows`, `onclick` | A 28px bar grid that links to the section it summarizes        |
| `HoldToDelete`       | `id`, `name`, `description`, `onconfirm`, `oncancel`, optional `busy`     | A two-second hold-to-confirm destructive action                |

All components use Svelte 5 runes, callback props, and snippets. Use the native button attribute types rather than introducing a separate event API.

## Compose a section

```svelte
<script lang="ts">
  import Panel from "$lib/components/Panel.svelte";
  import Button from "$lib/components/Button.svelte";
  import StatusBadge from "$lib/components/StatusBadge.svelte";

  let paused = $state(false);
</script>

<Panel title="Scheduler" description="Control the next batch of work">
  {#snippet actions()}
    <StatusBadge
      label={paused ? "Paused" : "Ready"}
      tone={paused ? "warning" : "success"}
    />
  {/snippet}
  <Button onclick={() => (paused = !paused)}
    >{paused ? "Resume" : "Pause"}</Button
  >
</Panel>
```

`Panel` has no border, background, or radius. Its title and the space above it separate it from the next group. Controls inside a panel keep their own borders. There is no `flat` prop.

## Render domain data in a table

Rows need stable string IDs. Columns need stable keys and labels. A cell snippet decides how domain values render.

```svelte
<script lang="ts">
  import ResourceTable, {
    type Column,
  } from "$lib/components/ResourceTable.svelte";

  type Queue = { id: string; name: string; waiting: number };
  const rows: Queue[] = [
    { id: "q_primary", name: "Primary queue", waiting: 12 },
  ];
  const columns: Column[] = [
    { key: "name", label: "Queue" },
    { key: "waiting", label: "Waiting" },
  ];
  let selectedId = $state("");
</script>

<ResourceTable
  label="Queue inventory"
  {rows}
  {columns}
  {selectedId}
  onselect={(queue) => (selectedId = queue.id)}
>
  {#snippet cell(queue: Queue, column: Column)}
    {#if column.key === "name"}{queue.name}
    {:else if column.key === "waiting"}<span class="mono">{queue.waiting}</span
      >{/if}
  {/snippet}
</ResourceTable>
```

When `onselect` is present, the first cell gets a button with `aria-pressed`. Put a clear resource name in that cell. Do not nest a second interactive element inside it. Without `onselect`, all cells render their content directly.

`hideOnMobile` removes a secondary column at 640px. Put its information in the detail view too. Do not hide the resource name or its operational state.

Empty inventory messages belong beside the table. See the workers route for a filtered empty result and a separate unselected detail pane.

## Model data states

`StateView` takes a discriminated union. A loading state cannot accidentally include an error retry action.

```ts
type ViewState =
  | { kind: "loading"; message: string }
  | { kind: "empty"; title: string; description: string }
  | { kind: "error"; title: string; description: string; onretry: () => void };
```

Render a loaded resource list in the route. Use `StateView` for the other branches. Errors use `role="alert"`; loading and empty messages use `role="status"`. The foundation page lets you inspect all three.

## Collapsible resource submenu

`ResourceLayout` adapts Tarn's resource list and horizontal pill switcher. Each `ResourceMenuItem` has a stable `id` and a `label`, with optional `description`, `badge`, and semantic `tone`. The component takes the selected ID and an `onselect(id)` callback; the consuming screen owns filtering and selection. Render the selected resource's detail content through `children`.

```svelte
<ResourceLayout
  label="Queues"
  items={[
    {
      id: "q_primary",
      label: "Primary queue",
      description: "Delivery",
      badge: "ready",
      tone: "success",
    },
  ]}
  selectedId="q_primary"
  onselect={(id) => selectQueue(id)}
>
  <h2>Primary queue</h2>
</ResourceLayout>
```

Import `ResourceLayout` and supply your selection callback in the consuming component. Bind `collapsed` when the surrounding screen needs to track the menu view. The same resource buttons remain mounted when the list collapses, preserving focus and selection. Arrow keys, Home, and End move selection and focus; Tab enters the selected resource and then its detail panel. Pills scroll inside the submenu instead of widening the page. The toggle and pills use 44px targets on phones.

See `src/lib/demo/components/ResourceBrowserExample.svelte` for search, a filtered empty state, worker actions, and details. Its selection falls back to the first search result, and restores the requested worker when the search clears. Menu expansion is local to this example and independent of the main sidebar.

## Metrics and charts

Each metric needs a label, value, and description. Units and a historical trend are optional.

```svelte
<MetricStrip
  metrics={[
    { label: "Waiting tasks", value: 12, description: "Primary queue" },
    {
      label: "Duration",
      value: 142,
      unit: "ms",
      description: "Median of the last 60 seconds",
    },
  ]}
/>
```

Import `MetricStrip` in the consuming component. Describe a real measurement window when connecting telemetry. Avoid percent changes without a baseline.

`Sparkline` scales its values to its own maximum. It is a local trend, not a comparative chart. Give it a label that names the measurement and summarizes the values. Use a larger chart with axes when absolute scale or comparison matters.

## Navigation

`createShell()` in the root layout owns collapsed and mobile navigation state. `AppShell`, `PageHeader` and settings read that context. It also owns the theme and `setTheme()`, so footer and settings controls stay synchronized. The root layout resolves route URLs and passes the shell `NavigationItem[]`. Each item has `href`, `label`, `icon`, and `group`, with an optional numeric count, `description` and `details`. Each detail has a `label` and string or numeric `value`. Descriptions and details appear at sidebar widths of 296px and above. The default expanded width is 320px; collapsing retains a 56px icon rail with accessible links and an underline marker. Keep items from the same group adjacent.

Counts come from the consuming product. The shell has no knowledge of workers. Phosphor icons use the same component interface, so another icon can replace the example's CPU or scroll glyph.

Set `PageHeader.dataLabel` and the header description to describe the actual data connection. Use a live label only when backed by a current source and a stale-data policy.

## Header toolbar and activity cubes

`PageHeader` has a `toolbar` snippet between the heading and the actions. It takes the flexible middle of the header and wraps on narrow screens. Put a filter there, and keep page actions and activity in the `actions` snippet. When `actions` is supplied, it replaces the data label.

```svelte
<PageHeader title="Workers" description="{workers.length} workers">
  {#snippet toolbar()}
    <TokenFilter
      bind:tokens={filterTokens}
      label="Filter workers by name, pool or status"
      placeholder="Filter by name, pool or status"
    />
  {/snippet}
  {#snippet actions()}
    <ActivityCube
      href="/activity"
      label="Events · last hour"
      values={eventCounts}
      severity={eventLevels}
      rows={4}
    />
  {/snippet}
</PageHeader>
```

`TokenFilter` binds a `string[]`. Enter or a comma turns the draft into tokens. Whitespace also separates tokens. Tokens are stored lowercased and deduplicated, so compare them against lowercased values. Blur commits the draft. Backspace with an empty draft removes the last token, and Escape clears the draft and all tokens. Each token is a button with an accessible remove label. The component does not decide what a token matches.

`ActivityCube` is a 28px grid of bars that links to the section it summarizes. `values` fill the grid row by row, newest last, and bar height is relative to the largest value. The default grid is four columns by three rows, so pass 12 values. Set `rows={4}` for four rows and pass 16 values; fewer values leave the final cells empty. `severity` takes one `0`, `1` or `2` per value (ok, warning, error) and colors that cell. `tone` can be `accent` (the default), `neutral` or `danger`. Give each cube a label that names the measurement and time window, since the bars alone carry no text.

## Hold to delete

`HoldToDelete` is an inline confirmation, not a modal. Render it beside the item it affects, and mount it only while the user has chosen to delete. Holding the button for two seconds calls `onconfirm`. Releasing early, moving the pointer off the button, or losing focus cancels the hold. With a keyboard, hold Enter or Space. Escape calls `oncancel` from anywhere on the page. The component focuses its button on mount, so only one should be open at a time.

```svelte
{#if confirmDelete === workspace.id}
  <HoldToDelete
    id={workspace.id}
    name={workspace.name}
    description="Permanently removes its workers, queues and stored data."
    onconfirm={() => removeWorkspace(workspace.id)}
    oncancel={() => (confirmDelete = "")}
  />
{/if}
```

The `id` builds DOM ids, so it must be unique on the page. Set `busy` while the delete request is in flight; the button then reads as deleting and cannot be held. The component renders its own warning copy, so keep `description` specific about what is removed. The settings page is the working example.

## When to add a component

Extract a pattern after two screens need it. A useful component owns layout or behavior that would otherwise drift between screens. A wrapper that merely renames a `div` adds little.

Keep API calls, worker transitions, product nouns, and routing decisions outside the generic table and section components. Add pagination or virtualization when real datasets require them. The six-row example does not pretend to solve large inventories.

## Connection canvas

`TopologyCanvas` accepts `FlowNode[]` and `FlowEdge[]`. A node has an ID, label, detail, semantic tone, and x/y coordinates in a 900 by 460 coordinate space. Edges reference node IDs. The component has no knowledge of workers or APIs.

Nodes can be dragged. Alt+arrow keys move a focused node, and Enter selects it. Reset restores the supplied positions. Expanded mode exposes a bound boolean so the route can hide surrounding content. The overview demonstrates that composition.

On phones, the canvas becomes a readable list of selectable resources. Do not shrink diagram text into an unreadable mobile graph. Connection positions are session-only; add persistence in the consuming project if it is needed.

## Scrolling settings

`SettingsLayout` accepts sections with stable selector-safe IDs and labels, plus a `section` snippet receiving each section. It owns the section containers, sticky index, smooth section jumps and scroll tracking. Render a heading and the product’s setting controls in the snippet. It tracks the nearest `main` scroll container, matching `AppShell`.

See `src/routes/settings/+page.svelte` for the working example. Theme changes persist immediately; navigation mode is session-only. Add a draft/save model only when the product needs one. Reduced motion changes jumps to immediate scrolling. Narrow screens use a horizontal sticky index.

## Suggested section structure

`SectionSkeleton` is a static visual scaffold. It describes toolbar, summary, main content and details without choosing a domain model. Its accessible description identifies it as a recommendation, not a loading state. Keep the recommendation copy when displaying it, and replace the placeholders with real components when adapting a screen.
