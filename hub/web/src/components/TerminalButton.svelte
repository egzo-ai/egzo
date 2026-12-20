<script lang="ts">
  import Icon from "./Icon.svelte";

  // The one terminal button, the same everywhere: the agent's terminal, shown by clicking it (also when it is already open). Its
  // label never changes, it is never primary or icon-only; only its accessible name names the agent in a list of them.
  let { agent, disabled = false, title, testid, onclick }: {
    agent?: string;
    disabled?: boolean;
    title?: string;
    testid?: string;
    onclick: () => void;
  } = $props();
</script>

<button
  class="btn"
  data-size="sm"
  aria-label={agent ? `Terminal ${agent}` : "Terminal"}
  {disabled}
  {title}
  data-testid={testid}
  {onclick}
>
  <Icon name="term" size="sm" /><span class="lbl">Terminal</span>
</button>
