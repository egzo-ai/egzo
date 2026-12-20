<script lang="ts">
  import Icon from "./Icon.svelte";

  // What an agent's chat tab offers when there is no chat to show: attach its terminal and interact directly. The project's list is
  // where an agent is attached from, each row carrying its own. Primary unless the agent has a Rich UI, whose Chat outranks it.
  let { open = false, disabled = false, title, testid, primary = true, onclick }: {
    open?: boolean;
    disabled?: boolean;
    title?: string;
    testid?: string;
    primary?: boolean;
    onclick: () => void;
  } = $props();
</script>

<button
  class="btn"
  data-size="sm"
  data-variant={primary ? "primary" : undefined}
  aria-label={open ? "Go to terminal" : "Attach"}
  {disabled}
  {title}
  data-testid={testid}
  {onclick}
>
  <Icon name="attach" size="sm" /><span class="lbl">{open ? "Go to terminal" : "Attach"}</span>
</button>
