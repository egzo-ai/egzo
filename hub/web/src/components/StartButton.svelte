<script lang="ts">
  import Icon from "./Icon.svelte";

  // The hub's one Start button: what an agent's chat offers when it is not running. The project's list carries the agent's others.
  let { disabled = false, title, testid, onclick }: {
    disabled?: boolean;
    title?: string;
    testid?: string;
    onclick: () => void;
  } = $props();
</script>

<button class="btn" data-size="sm" aria-label="Start" {disabled} {title} data-testid={testid} {onclick}>
  <Icon name="play" size="sm" /><span class="lbl">Start</span>
</button>
