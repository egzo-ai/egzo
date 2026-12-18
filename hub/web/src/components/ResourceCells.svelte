<script lang="ts">
  // An agent's runtime, and what it uses, as cells of the agents table (docs/hub.md, "Resources"); a dash until the link said.
  // A running agent's memory and CPU are gauges of their limits, as on its page; one that does not run has its limits.
  import { memoryAmount, resourcesText, resourcesTip, runtimeLabel, usagePercent, usageTone } from "../lib/resources";
  import type { AgentResources } from "../lib/types";

  // tag: td in the table, span on a phone's card
  let { r, tag = "td" }: { r: AgentResources | undefined; tag?: "td" | "span" } = $props();
  const memoryPct = $derived(r ? usagePercent(r.usage?.memory, r.memory) : null);
  const cpuPct = $derived(r ? usagePercent(r.usage?.cpus, r.cpus) : null);
  const cpuUsed = (n: number) => `${+n.toFixed(n < 0.1 ? 2 : 1)}`;
</script>

{#snippet meter(label: string, value: string, pct: number | null)}
  <span class="meter"><span class="k">{label}</span> {#if pct !== null}<span class="gauge" role="progressbar" aria-label={label} aria-valuemin="0" aria-valuemax="100" aria-valuenow={pct} data-tone={usageTone(pct)}><i style:width={`${pct}%`}></i></span>{/if}<span class="v">{value}</span></span>
{/snippet}

{#if r}
  <svelte:element this={tag} class="res c-runtime" data-testid="runtime" title={r.runtime}>{runtimeLabel(r.runtime)}</svelte:element>
  <svelte:element this={tag} class="res c-res" class:muted={!r.usage} data-testid="resources" title={resourcesTip(r)}>
    {#if r.usage}
      <span class="meters">
        {@render meter("mem", memoryAmount(r.usage.memory), memoryPct)}
        {#if r.usage.cpus != null}{@render meter("cpu", cpuUsed(r.usage.cpus), cpuPct)}{/if}
      </span>
    {:else}{resourcesText(r)}{/if}
  </svelte:element>
{:else}
  <svelte:element this={tag} class="muted c-runtime">—</svelte:element><svelte:element this={tag} class="muted c-res">—</svelte:element>
{/if}
