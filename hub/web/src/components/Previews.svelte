<script lang="ts">
  import { copyText } from "../lib/clipboard";
  import { toast } from "../lib/app.svelte";
  import type { Preview } from "../lib/types";

  // off is why the hub serves no preview (the previews feature is off): a port open for the hub is shown, with the reason, and no link.
  // compact is for a page whose main content wants the height (an agent's chat): the same previews as a row of chips, no panel or heading.
  let { agent, previews = [], heading = true, off = "", compact = false }: {
    agent: string; previews?: Preview[]; heading?: boolean; off?: string; compact?: boolean;
  } = $props();

  async function copy(text: string) {
    toast((await copyText(text)) ? "Copied" : "Copy it by hand: the browser refused", "ok");
  }
</script>

{#snippet one(p: Preview)}
  <li data-port={p.port} data-where={p.where}>
    {#if p.where === "local"}
      <!-- Text and never a link: it only works on that machine or its network, and a link says what the agent's project told the hub. -->
      {#if compact}
        <span class="chip" title="on the project's machine"><b>{p.name || p.port}</b> <code>{p.address}</code>
          <button class="x" aria-label="Copy the address" onclick={() => copy(p.address)}>Copy</button></span>
      {:else}
        <b>{p.name || p.port}</b> <span class="muted">{p.port}/{p.protocol}</span>
        <code>{p.address}</code>
        <button class="btn" data-size="sm" aria-label="Copy the address" onclick={() => copy(p.address)}>Copy</button>
        <span class="muted">on the project's machine</span>
      {/if}
    {:else if off}
      <span class={compact ? "chip" : "muted"} data-testid="previews-off" title={off}>{#if compact}<span class="muted">{off}</span>{:else}{off}{/if}</span>
    {:else if p.address}
      {#if compact}
        <a class="chip" data-external target="_blank" rel="noopener noreferrer" href={p.address} title="Open {p.name || p.port} ({p.port}/{p.protocol})">
          <b>{p.name || p.port}</b> <span class="muted">{p.port}/{p.protocol}</span>
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" /></svg>
        </a>
        <button class="x" aria-label="Copy the link of {p.name || p.port}" onclick={() => copy(p.address)}>Copy</button>
      {:else}
        <b>{p.name || p.port}</b> <span class="muted">{p.port}/{p.protocol}</span>
        <a class="btn" data-size="sm" data-external target="_blank" rel="noopener noreferrer" href={p.address}>Open</a>
        <button class="btn" data-size="sm" onclick={() => copy(p.address)}>Copy link</button>
      {/if}
    {/if}
  </li>
{/snippet}

{#if previews.length}
  {#if compact}
    <div class="previews-line" data-testid="previews" data-agent={agent} role="group" aria-label="Previews of {agent}">
      <span class="lbl" aria-hidden="true">Previews</span>
      <ul class="previews-chips">
        {#each previews as p (`${p.where}/${p.port}/${p.protocol}`)}{@render one(p)}{/each}
      </ul>
    </div>
  {:else}
    <section class="panel" data-testid="previews" data-agent={agent} aria-label="Previews of {agent}">
      {#if heading}<header><h2 class="h-section">Previews</h2></header>{/if}
      <div class="pad">
        <ul class="plain">
          {#each previews as p (`${p.where}/${p.port}/${p.protocol}`)}{@render one(p)}{/each}
        </ul>
      </div>
    </section>
  {/if}
{/if}
