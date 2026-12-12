<script lang="ts">
  import { workspace } from "../lib/workspace.svelte";
  import Icon from "./Icon.svelte";

  // What opens the agent's details: in its header on a wide screen, and in a phone's top bar (next to the search).
  // size is the header's compact button; the top bar leaves it out so the icon matches the menu and the search beside it.
  let { size }: { size?: "sm" } = $props();
  const open = $derived(workspace.panel);
</script>

<button class="btn" data-variant="quiet" data-size={size} data-icon-only data-testid="details-toggle" aria-expanded={open}
        aria-controls={open ? "agent-details" : undefined}
        aria-label={open ? "Hide details" : "Details"}
        title={open ? "Hide its details" : "Its details: template, runtime, memory, CPU, previews"}
        onclick={() => (workspace.panel = !workspace.panel)}>
  <Icon name="sidebar" {size} />
</button>
