<script lang="ts">
  import { workspace } from "../lib/workspace.svelte";
  import Icon from "./Icon.svelte";

  // What opens the agent's details: in its header on a wide screen, and in a phone's top bar (next to the search).
  const open = $derived(workspace.panel);
</script>

<button class="btn" data-variant="quiet" data-size="sm" data-icon-only data-testid="details-toggle" aria-expanded={open}
        aria-controls={open ? "agent-details" : undefined}
        aria-label={open ? "Hide details" : "Details"}
        title={open ? "Hide its details" : "Its details: template, runtime, memory, CPU, previews"}
        onclick={() => (workspace.panel = !workspace.panel)}>
  <Icon name="sidebar" />
</button>
