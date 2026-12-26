<script lang="ts">
  // What an agent uses, as two cells of the agents table, memory then CPU (docs/hub.md, "Resources"). A running
  // agent's use is a gauge of its limit, as on its page; one that does not run has its limit. Its runtime is its template's: the
  // template's page and the agent's details say it.
  import { cpuText, memoryAmount, memoryText, share, usagePercent, usageTone } from "../lib/resources";
  import type { AgentResources } from "../lib/types";

  // tag: td in the table, span on a phone's card, where no column header names them. loading: the link has not answered yet, so each gauge
  // is an empty one of the same size; without it, no r is a dash: nothing is on its way
  let { r, tag = "td", loading = false }: { r: AgentResources | undefined; tag?: "td" | "span"; loading?: boolean } = $props();
  const labelled = $derived(tag === "span");
  const memoryPct = $derived(r ? usagePercent(r.usage?.memory, r.memory) : null);
  // CPU as a share of what it may use, 100% its whole allocation; with no limit, of one CPU, as docker stats says it
  const cpuShare = (used: number, limit: number) => Math.round((used / (limit || 1)) * 100);
  const cpuLimit = (n: number) => `${+n.toFixed(n < 0.1 ? 2 : 1)} CPU${n === 1 ? "" : "s"}`;
</script>

<!-- a gauge with its value on it: the bar is how full the limit is, the text what is used -->
{#snippet meter(label: string, value: string, pct: number | null)}
  <span class="vmeter">{#if labelled}<span class="k">{label}</span>{/if}<span class="vgauge" role={pct === null ? undefined : "progressbar"} aria-label={label} aria-valuemin="0" aria-valuemax="100" aria-valuenow={pct ?? undefined} data-tone={pct === null ? undefined : usageTone(pct)}>{#if pct !== null}<i style:width={`${pct}%`}></i>{/if}<span class="v">{value}</span></span></span>
{/snippet}

{#if r}
  <svelte:element this={tag} class="res c-res" class:muted={!r.usage} data-testid="memory" title="memory {memoryText(r)}{share(r.usage?.memory, r.memory) ? ` (${share(r.usage?.memory, r.memory)})` : ''}">
    {#if r.usage}{@render meter("mem", memoryAmount(r.usage.memory), memoryPct)}
    {:else}{labelled ? "mem " : ""}{r.memory ? `limit ${memoryAmount(r.memory)}` : "no limit"}{/if}
  </svelte:element>
  <svelte:element this={tag} class="res c-res" class:muted={r.usage?.cpus == null} data-testid="cpu" title="CPU {cpuText(r)}{share(r.usage?.cpus, r.cpus) ? ` (${share(r.usage?.cpus, r.cpus)})` : ''}">
    {#if r.usage?.cpus != null}{@render meter("cpu", `${cpuShare(r.usage.cpus, r.cpus)}%`, Math.min(100, cpuShare(r.usage.cpus, r.cpus)))}
    {:else}{labelled ? "cpu " : ""}{r.cpus ? `limit ${cpuLimit(r.cpus)}` : "no limit"}{/if}
  </svelte:element>
{:else}
  {#each ["mem", "cpu"] as label (label)}
    <svelte:element this={tag} class="muted res c-res" aria-busy={loading || undefined}>
      <span class="vmeter">{#if labelled}<span class="k">{label}</span>{/if}{#if loading}<span class="vgauge" data-loading></span>{:else}—{/if}</span>
    </svelte:element>
  {/each}
{/if}
