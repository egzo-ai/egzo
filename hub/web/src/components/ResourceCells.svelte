<script lang="ts">
  // An agent's runtime, memory and CPU as cells of the agents table (docs/hub.md, "Resources"); a dash until the link said.
  import { cpuText, memoryText, share } from "../lib/resources";
  import type { AgentResources } from "../lib/types";

  let { r }: { r: AgentResources | undefined } = $props();
  // the cells are narrow: the tooltip says it all, with the share of the limit
  const tip = (text: string, shared: string) => (shared ? `${text}: ${shared}` : text);
</script>

{#if r}
  <td class="res" data-testid="runtime" title={r.runtime}>{r.runtime}</td>
  <td class="res" data-testid="memory" title={tip(memoryText(r), share(r.usage?.memory, r.memory))}>{memoryText(r)}</td>
  <td class="res" data-testid="cpu" title={tip(cpuText(r), share(r.usage?.cpus, r.cpus))}>{cpuText(r, false)}</td>
{:else}
  <td class="muted">—</td><td class="muted">—</td><td class="muted">—</td>
{/if}
