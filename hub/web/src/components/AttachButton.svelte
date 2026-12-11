<script lang="ts">
  import Icon from "./Icon.svelte";

  // The hub's one Attach button: the agent header's, and what its chat tab offers when there is no chat to show. The keyboard's "a" finds
  // the header's (shortcut), which is always there when one may attach; the other only says the shortcut is there.
  let { open = false, disabled = false, title, shortcut = false, testid, onclick }: {
    open?: boolean;
    disabled?: boolean;
    title?: string;
    shortcut?: boolean;
    testid?: string;
    onclick: () => void;
  } = $props();
</script>

<button
  class="btn"
  data-size="sm"
  data-variant="primary"
  data-key={shortcut ? "a" : undefined}
  aria-label={open ? "Go to terminal" : "Attach"}
  aria-keyshortcuts={shortcut ? "a" : undefined}
  {disabled}
  {title}
  data-testid={testid}
  {onclick}
>
  <Icon name="attach" size="sm" /><span class="lbl">{open ? "Go to terminal" : "Attach"}</span> <span class="kbd">a</span>
</button>
