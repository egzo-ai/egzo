<script lang="ts">
  // What a template gives each agent made from it, as cards that wrap to the width there is: its harness, its image, its workspaces, its
  // network, the services it reaches, its ports.
  import { href } from "../lib/router.svelte";
  import { stateDot } from "../lib/services";
  import type { CredentialService, Template, TemplateServices } from "../lib/types";
  import StatusDot from "./StatusDot.svelte";

  let { project, detail, services, catalog = [] }: {
    project: string;
    detail: Template;
    /** What the template reaches services with, once read. */
    services?: TemplateServices;
    /** The project's services, for their state. */
    catalog?: CredentialService[];
  } = $props();

  const d = $derived(detail);
  const serviceNamed = (name: string) => catalog.find((s) => s.name === name);
  const permissionsText = (p: string) => (!p || p === "bypass" ? "acts without asking" : "asks before acting");
  // the services the profile names, and the model credential when the profile does not name it
  const serviceNames = $derived(services ? [...new Set([...services.services, ...services.model])] : d.egress.services);
</script>

<div class="tcards" data-testid="template-facts">
  <section class="tcard" aria-labelledby="tc-harness">
    <h3 id="tc-harness">Harness</h3>
    <dl>
      <dt>harness</dt><dd>{d.harness}</dd>
      <dt>model</dt><dd>{d.model || "the harness's default"}</dd>
      <dt>permissions</dt><dd>{permissionsText(d.permissions)}</dd>
    </dl>
  </section>

  <section class="tcard" aria-labelledby="tc-image">
    <h3 id="tc-image">Image</h3>
    {#if d.image}<p><span class="chip mono">{d.image}</span></p>
    {:else if d.built}<p>Built by <code>egzo project up</code> from the project's spec.</p>
    {:else}<p class="muted">The harness's own image.</p>{/if}
  </section>

  <section class="tcard" aria-labelledby="tc-ws">
    <h3 id="tc-ws">Workspaces</h3>
    {#if d.workspaces.length}
      <ul>
        {#each d.workspaces as w}<li><b>{w.name}</b>{#if w.mode === "ro"}<span class="chip tag">read-only</span>{/if}<div class="muted mono">{w.mount}</div></li>{/each}
      </ul>
    {:else}<p class="muted">None.</p>{/if}
  </section>

  <section class="tcard" aria-labelledby="tc-net">
    <h3 id="tc-net">Network</h3>
    <p>Egress profile <span class="chip">{d.egress.profile}</span></p>
    {#if d.egress.allow.length}
      <ul class="hosts" aria-label="Allowed hosts">{#each d.egress.allow as h}<li class="mono">{h}</li>{/each}</ul>
    {:else}<p class="muted">No host besides its services.</p>{/if}
    {#if d.egress.ssh.length}<p>ssh to {#each d.egress.ssh as s, i}{i ? ", " : ""}<span class="mono">{s}</span>{/each}</p>{/if}
  </section>

  <section class="tcard" aria-labelledby="tc-svc" data-testid="template-services">
    <h3 id="tc-svc">Services</h3>
    {#if serviceNames.length}
      <ul>
        {#each serviceNames as name}
          {@const svc = serviceNamed(name)}
          {@const model = !!services?.model.includes(name)}
          <li data-service={name} data-model={model ? "" : undefined}>
            <a href={href.project(project, "services")}><StatusDot kind={svc ? stateDot(svc.state) : "stopped"} /> {name}</a>{#if model}<span class="chip tag">model</span>{/if}
            {#if svc?.text}<div class="muted">{svc.text}</div>{/if}
          </li>
        {/each}
      </ul>
    {:else}<p class="muted">None.</p>{/if}
  </section>

  <section class="tcard" aria-labelledby="tc-ports">
    <h3 id="tc-ports">Ports</h3>
    {#if d.ports.length}
      <ul>{#each d.ports as p}<li><b>{p.name}</b> <span class="muted">{p.port}/{p.protocol}</span></li>{/each}</ul>
    {:else}<p class="muted">None.</p>{/if}
  </section>
</div>

<style>
  .tcards { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: var(--space-3); }
  .tcard { border: 1px solid var(--border); border-radius: var(--radius-3); background: var(--surface-1); padding: var(--space-3) var(--space-4); display: grid; gap: var(--space-2); align-content: start; min-width: 0; }
  .tcard h3 { margin: 0; font-size: var(--text-2xs); color: var(--text-3); text-transform: uppercase; letter-spacing: var(--tracking-label); }
  .tcard p { margin: 0; }
  .tcard ul { margin: 0; padding: 0; list-style: none; display: grid; gap: var(--space-2); }
  .tcard li { min-width: 0; overflow-wrap: anywhere; }
  .tcard dl { margin: 0; display: grid; grid-template-columns: max-content 1fr; gap: var(--space-1) var(--space-3); }
  .tcard dt { color: var(--text-2); }
  .tcard dd { margin: 0; min-width: 0; overflow-wrap: anywhere; }
  .tag { margin-left: var(--space-2); }
  .hosts { gap: 2px !important; font-size: var(--text-xs); }
  .mono { font-family: var(--font-mono, monospace); }
  .muted.mono, .tcard li .muted { font-size: var(--text-xs); }
</style>
