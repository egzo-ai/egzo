<script lang="ts">
  import Icon from "./Icon.svelte";

  // The one terminal button, the same everywhere: the agent's terminal, shown by clicking it (also when it is already open). Its
  // label never changes and it is never primary; it is icon-only just in an agents table short of room (shell.css). Only its accessible name names the agent in a list of them. A terminal that
  // is open in this tab marks the button, not the row it is on.
  let { agent, open = false, disabled = false, title, testid, onclick }: {
    agent?: string;
    open?: boolean;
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
  title={title ?? (open ? "Terminal open" : agent ? "Terminal" : undefined)}
  data-open={open || undefined}
  data-testid={testid}
  {onclick}
>
  <Icon name="term" size="sm" /><span class="lbl">Terminal</span>
</button>

<style>
  /* an open terminal: the button lights up, with a dot on its corner that takes no room in the row */
  button[data-open] { position: relative; border-color: var(--accent-line); color: var(--accent-text); }
  button[data-open]::after { content: ""; position: absolute; top: -3px; right: -3px; width: 7px; height: 7px; border-radius: 50%;
    background: var(--accent); box-shadow: 0 0 0 2px var(--surface-1); }
</style>
