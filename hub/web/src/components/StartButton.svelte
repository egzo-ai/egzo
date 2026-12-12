<script lang="ts">
  import Icon from "./Icon.svelte";

  // The hub's one Start button: the agent header's, and what its chat tab offers when the agent is not running. Same size and variant as
  // the header's Stop and Remove beside it.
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
