<script lang="ts">
  // An agent's runtime, and what it uses, as cells of the agents table (docs/hub.md, "Resources"); a dash until the link said.
  import { resourcesText, resourcesTip } from "../lib/resources";
  import type { AgentResources } from "../lib/types";

  let { r }: { r: AgentResources | undefined } = $props();
</script>

{#if r}
  <td class="res" data-testid="runtime" title={r.runtime}>{r.runtime}</td>
  <td class="res" class:muted={!r.usage} data-testid="resources" title={resourcesTip(r)}>{resourcesText(r)}</td>
{:else}
  <td class="muted">—</td><td class="muted">—</td>
{/if}
