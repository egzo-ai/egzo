<script lang="ts">
  // What a template gives each agent made from it, as cards that wrap to the width there is: its harness, its workspaces, its network
  // and its ports; then the services it reaches, as the project's Services page shows them.
  import type { CredentialService, Template, TemplateServices } from "../lib/types";
  import { templateRuntimeLabel } from "../lib/resources";
  import { settingKeys, settingLines } from "../lib/settings";
  import ServicesTable from "./ServicesTable.svelte";

  let { project, detail, release = "", services, catalog = [], signInError = "" }: {
    project: string;
    detail: Template;
    /** The egzo the project runs: the stock harness images are tagged with it. */
    release?: string;
    /** What the template reaches services with, once read. */
    services?: TemplateServices;
    /** The project's services, with their state. */
    catalog?: CredentialService[];
    signInError?: string;
  } = $props();

  const d = $derived(detail);
  // the stock image of a harness, as `egzo project up` pulls it unless EGZO_HARNESS_PREFIX moves it (docs/images.md)
  const stock = $derived(`ghcr.io/egzo-ai/egzo-harness-${d.harness}:${release && release !== "dev" ? release : "latest"}`);
  // the template's settings: block, one line a value: what the harness gets on top of its own defaults
  const settings = $derived(settingLines(d.settings ?? {}));
  const settingCount = $derived(settingKeys(d.settings ?? {}));
  // the services the profile names, and the model credential, in the project's order
  const names = $derived(new Set(services ? [...services.services, ...services.model] : d.egress.services));
  const own = $derived(catalog.filter((s) => names.has(s.name)));
  const defaultMount = (name: string, mount: string) => mount === `/workspace/${name}`;
  const repoName = (url: string) => url.replace(/^[a-z+]+:\/\//, "").replace(/\.git$/, "");
</script>

<div class="tcards-wrap"><div class="tcards" data-testid="template-facts">
  <section class="tcard" aria-labelledby="tc-harness">
    <h3 id="tc-harness">Harness</h3>
    <dl>
      <dt>harness</dt><dd>{d.harness}</dd>
      <dt>model</dt><dd>{d.model || "default"}</dd>
      <dt>image</dt>
      <dd data-testid="template-image">
        {#if d.image}<span class="mono">{d.image}</span>
        {:else if d.built}custom project image <span class="muted">(built by <code>egzo project up</code>)</span>
        {:else}<span class="mono" title="the stock image of the harness">{stock}</span>{/if}
      </dd>
      <dt>runtime</dt>
      <dd data-testid="template-runtime" title={d.runtime ? `runtime: ${d.runtime}` : "the engine's default runtime"}>{templateRuntimeLabel(d.runtime)}</dd>
      <dt>settings</dt>
      <dd data-testid="template-settings" title={settings.length ? settings.join("\n") : "the harness's own defaults"}>
        {settingCount ? `${settingCount} ${settingCount === 1 ? "key" : "keys"}` : "default"}
      </dd>
    </dl>
  </section>

  <section class="tcard" aria-labelledby="tc-net">
    <h3 id="tc-net">Network</h3>
    <p>egress profile <span class="chip">{d.egress.profile}</span></p>
    {#if d.egress.allow.length}
      <ul class="hosts" aria-label="Allowed hosts">{#each d.egress.allow as h}<li class="mono">{h}</li>{/each}</ul>
    {:else}<p class="muted">no host</p>{/if}
    {#if d.egress.ssh.length}<p>ssh to {#each d.egress.ssh as s, i}{i ? ", " : ""}<span class="mono">{s}</span>{/each}</p>{/if}
    <h4>ports</h4>
    {#if d.ports.length}
      <ul>{#each d.ports as p}<li><b>{p.name}</b> <span class="muted">{p.port}/{p.protocol}</span></li>{/each}</ul>
    {:else}<p class="muted">none</p>{/if}
  </section>

  <section class="tcard wide" aria-labelledby="tc-ws">
    <h3 id="tc-ws">Workspaces</h3>
    {#if d.workspaces.length}
      <ul>
        {#each d.workspaces as w}
          <li data-workspace={w.name}>
            <b>{w.name}</b>{#if w.mode === "ro"}<span class="chip tag">read-only</span>{/if}
            {#if w.git}
              <div title={w.git.url}>{#if /^https:\/\//.test(w.git.url)}<a href={w.git.url} target="_blank" rel="noreferrer" data-external>{repoName(w.git.url)}</a>{:else}{repoName(w.git.url)}{/if}</div>
              <div class="small facts-line"><span><span class="muted">branch:</span> {w.git.branch || "default"}</span><span title={w.git.layout === "clone" ? "each agent gets a clone of its own" : "each agent gets a worktree of one clone, on a branch of its own"}><span class="muted">git worktrees:</span> {w.git.layout === "clone" ? "off" : "on"}</span></div>
            {:else}
              <div class="muted small">directory</div>
            {/if}
            {#if !defaultMount(w.name, w.mount)}<div class="muted small mono">at {w.mount}</div>{/if}
          </li>
        {/each}
      </ul>
    {:else}<p class="muted">None.</p>{/if}
  </section>
</div></div>

<section class="tsvc" aria-labelledby="tc-svc">
  <h2 class="h-section" id="tc-svc">Services</h2>
  {#if own.length}
    <ServicesTable {project} services={own} template={d.name} model={services?.model ?? []} {signInError} testid="template-services" />
  {:else if names.size}
    <p class="muted">{[...names].join(", ")}</p>
  {:else}
    <p class="muted">none</p>
  {/if}
</section>

<style>
  /* Harness and Network a quarter each, Workspaces the last half, for long repository addresses; two columns where there is no room for
     four (Workspaces under them, the whole width), one on a phone */
  .tcards-wrap { container-type: inline-size; }
  .tcards { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--space-3); }
  @container (min-width: 540px) { .tcards { grid-template-columns: repeat(2, minmax(0, 1fr)); } .tcard.wide { grid-column: span 2; } }
  @container (min-width: 1080px) { .tcards { grid-template-columns: repeat(4, minmax(0, 1fr)); } }
  .tcard { border: 1px solid var(--border); border-radius: var(--radius-3); background: var(--surface-1); padding: var(--space-3) var(--space-4); display: grid; gap: var(--space-2); align-content: start; min-width: 0; }
  .tcard h3 { margin: 0; font-size: var(--text-2xs); color: var(--text-3); text-transform: uppercase; letter-spacing: var(--tracking-label); }
  .tcard p { margin: 0; }
  .tcard ul { margin: 0; padding: 0; list-style: none; display: grid; gap: var(--space-2); }
  .tcard li { min-width: 0; overflow-wrap: anywhere; }
  /* a label over its value: a card is too narrow for both on one line */
  .tcard dl { margin: 0; display: grid; gap: 2px; }
  .tcard dt { color: var(--text-3); font-size: var(--text-xs); }
  .tcard dt:not(:first-child) { margin-top: var(--space-2); }
  .tcard dd { margin: 0; min-width: 0; overflow-wrap: anywhere; }
  .tag { margin-left: var(--space-2); }
  .small { font-size: var(--text-xs); }
  .facts-line { display: flex; flex-wrap: wrap; gap: 0 var(--space-4); }
  .tcard h4 { margin: var(--space-2) 0 0; font-size: var(--text-xs); font-weight: normal; color: var(--text-3); }
  .hosts { gap: 2px !important; font-size: var(--text-xs); }
  .tsvc { display: grid; gap: var(--space-2); min-width: 0; }
  .tsvc p { margin: 0; }
</style>
