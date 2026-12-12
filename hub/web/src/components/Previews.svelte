<script lang="ts">
  import { copyText } from "../lib/clipboard";
  import { toast } from "../lib/app.svelte";
  import type { Preview } from "../lib/types";
  import Icon from "./Icon.svelte";

  // off is why the hub serves no preview (the previews feature is off): a port open for the hub is shown, with the reason, and no link.
  let { agent, previews = [], heading = true, off = "" }: { agent: string; previews?: Preview[]; heading?: boolean; off?: string } = $props();

  async function copy(text: string) {
    toast((await copyText(text)) ? "Copied" : "Copy it by hand: the browser refused", "ok");
  }
</script>

{#snippet one(p: Preview)}
  <li class="preview" data-port={p.port} data-where={p.where}>
    <div class="p-head">
      <b title={p.name || String(p.port)}>{p.name || p.port}</b>
      <span class="muted">{p.port}/{p.protocol}</span>
      <span class="grow"></span>
      {#if p.where === "local"}
        <!-- Text and never a link: it only works on that machine or its network, and a link says what the agent's project told the hub. -->
        <button class="btn" data-size="sm" data-icon-only aria-label="Copy the address" title="Copy the address"
                onclick={() => copy(p.address)}><Icon name="copy" size="sm" /></button>
      {:else if !off && p.address}
        <a class="btn" data-size="sm" data-external target="_blank" rel="noopener noreferrer" href={p.address}>Open</a>
        <button class="btn" data-size="sm" data-icon-only aria-label="Copy link" title="Copy link"
                onclick={() => copy(p.address)}><Icon name="copy" size="sm" /></button>
      {/if}
    </div>
    {#if p.where === "local"}
      <code title={p.address}>{p.address}</code>
      <span class="note">on the project's machine</span>
    {:else if off}
      <span class="muted" data-testid="previews-off" title={off}>{off}</span>
    {:else if p.address}
      <code title={p.address}>{p.address}</code>
    {/if}
  </li>
{/snippet}

{#if previews.length}
  <section class="panel" data-testid="previews" data-agent={agent} aria-label="Previews of {agent}">
    {#if heading}<header><h2 class="h-section">Previews</h2></header>{/if}
    <div class="pad">
      <ul class="previews">
        {#each previews as p (`${p.where}/${p.port}/${p.protocol}`)}{@render one(p)}{/each}
      </ul>
    </div>
  </section>
{/if}
