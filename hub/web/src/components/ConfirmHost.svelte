<script lang="ts">
  import { answer, confirmation } from "../lib/confirm.svelte";
  import { nav } from "../lib/router.svelte";
  import Actor from "./Actor.svelte";
  import Modal from "./Modal.svelte";

  let typed = $state("");
  let ticked = $state(false);
  const req = $derived(confirmation.request);
  $effect(() => {
    if (req) {
      typed = "";
      ticked = false;
    }
  });
  // a link in the dialog leaves the page it asks about
  let asked: unknown = null;
  $effect(() => {
    const route = nav.route;
    if (!req) asked = null;
    else if (asked === null) asked = route;
    else if (asked !== route) answer(false);
  });
  const ready = $derived(!req?.typed || typed === req.typed);
</script>

{#if req}
  <Modal title={req.title} tone={req.tone === "normal" ? undefined : "danger"} onclose={() => answer(false)}>
    <ul class="consequence">
      {#each ticked && req.option ? req.option.lines : req.lines as line}<li>{#if typeof line === "string"}{line}{:else}{#each line as part}{#if typeof part === "string"}{part}{:else}<Actor actor={part} />{/if}{/each}{/if}</li>{/each}
    </ul>
    {#if req.option}
      <label class="check-row"><input type="checkbox" bind:checked={ticked} disabled={!!req.option.off} onchange={() => req.option?.set(ticked)} />
        <span><span class="check-title">{req.option.label}</span>{#if req.option.off}<span class="help">{req.option.off}</span>{/if}</span></label>
    {/if}
    {#if req.typed}
      <div class="field">
        <label for="confirm-typed">Type <code>{req.typed}</code> to confirm</label>
        <input id="confirm-typed" class="input" bind:value={typed} autocomplete="off" />
      </div>
    {/if}
    {#snippet footer()}
      <button class="btn" data-autofocus onclick={() => answer(false)}>Cancel</button>
      <button class="btn" data-variant={req.tone === "normal" ? "primary" : "danger-solid"} disabled={!ready} onclick={() => answer(true)}>{req.confirm}</button>
    {/snippet}
  </Modal>
{/if}
