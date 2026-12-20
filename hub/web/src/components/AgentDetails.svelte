<script lang="ts">
  import Actor from "./Actor.svelte";
  import { api } from "../lib/api";
  import { app } from "../lib/app.svelte";
  import { agentView } from "../lib/agentview.svelte";
  import { operate } from "../lib/agentops";
  import { featureOff } from "../lib/features";
  import { ago, initials, stamp } from "../lib/format";
  import { href, navigate } from "../lib/router.svelte";
  import { cpuText, memoryText, runtimeLabel, share, usagePercent, usageTone } from "../lib/resources";
  import { openTerm, roomMade, termId, workspace } from "../lib/workspace.svelte";
  import AttachButton from "./AttachButton.svelte";
  import Icon from "./Icon.svelte";
  import Previews from "./Previews.svelte";
  import StartButton from "./StartButton.svelte";

  // The agent's details: a column of the app beside the page, as the left nav is one, opened from the page's header. It reads what the
  // agent's page polled (lib/agentview), so the two always say the same thing.
  let { project, agent }: { project: string; agent: string } = $props();

  const mine = $derived(agentView.project === project && agentView.agent === agent);
  const data = $derived(mine ? agentView.data : null);
  const resources = $derived(mine ? agentView.resources : null);
  const memoryPct = $derived(resources ? usagePercent(resources.usage?.memory, resources.memory) : null);
  const cpuPct = $derived(resources ? usagePercent(resources.usage?.cpus, resources.cpus) : null);
  const a = $derived(data?.agent);
  const made = $derived(!!a?.state);
  const running = $derived(!!a?.running);
  const busy = $derived(a?.task?.state === "running");
  const offline = $derived(!!data?.project.offlineSince);
  const terminalOff = $derived(data ? featureOff(data.project, "terminal") : false);
  const isOpen = $derived(workspace.terms.some((t) => t.id === termId(project, agent)));

  function attach() {
    roomMade(openTerm(project, agent));
  }

  async function act(verb: "start" | "stop" | "rm") {
    if (!(await operate(project, agent, verb))) return;
    if (verb === "rm") {
      navigate(href.project(project));
      return;
    }
    agentView.data = await api.agent(project, agent);
  }
</script>

<button class="details-scrim" aria-label="Close the details" onclick={() => (workspace.panel = false)}></button>
<aside class="details" id="agent-details" data-testid="agent-panel" aria-label="Details of {a?.name ?? agent}">
  <header class="details-head">
    <h2 class="h-section">Details</h2>
    <button class="btn" data-variant="quiet" data-size="sm" data-icon-only aria-label="Hide details" title="Hide its details"
            onclick={() => (workspace.panel = false)}><Icon name="x" size="sm" /></button>
  </header>
  {#if a?.canOperate && made && !offline}
    <div class="details-actions" data-testid="panel-actions">
      {#if running}
        {#if !a.richUI}
          <AttachButton open={isOpen} disabled={busy || !!terminalOff} title={terminalOff || undefined} testid="panel-attach" onclick={attach} />
        {/if}
        <button class="btn" data-size="sm" data-testid="panel-stop" disabled={busy} onclick={() => act("stop")}>
          <Icon name="stop" size="sm" /><span class="lbl">Stop</span>
        </button>
        {#if a.richUI}
          <AttachButton open={isOpen} disabled={busy || !!terminalOff} title={terminalOff || undefined} testid="panel-attach" primary={false} onclick={attach} />
        {/if}
      {:else}
        <StartButton testid="panel-start" disabled={busy} onclick={() => act("start")} />
      {/if}
      <span class="grow"></span>
      <button class="btn" data-variant="danger" data-size="sm" data-testid="panel-remove" disabled={busy} onclick={() => act("rm")}>
        <Icon name="trash" size="sm" /><span class="lbl">Remove</span>
      </button>
    </div>
  {/if}
  <div class="details-body">
    {#if data && a}
      <div class="metaline" data-testid="details">
        <span><span class="k">template</span> {#if a.template}<a class="tpl-link" href={href.template(project, a.template)} title="Template details: what {a.template} gives an agent"><Icon name="bot" size="sm" />{a.template}</a>{:else}<span class="muted">none</span>{/if}</span>
        <span data-testid="owner"><span class="k">owner</span> <Actor actor={a.creator} {project} /></span>
        {#if a.gitIdentity}
          <span data-testid="git-identity" title="Commit identity fixed at spawn"><span class="k">git author</span> {a.gitIdentity.name} &lt;{a.gitIdentity.email}&gt;</span>
          <span data-testid="co-author"><span class="k">co-authored-by</span> {a.gitIdentity.coAuthor ? "allowed" : "not allowed"}</span>
        {/if}
        <span title={stamp(a.createdAt)}><span class="k">created</span> {ago(a.createdAt)}</span>
        {#if a.removedAt}<span title={stamp(a.removedAt)} data-testid="removed-at"><span class="k">removed</span> {ago(a.removedAt)}</span>{/if}
        {#if a.status}
          <span><span class="k">status</span> <span class="v" data-testid="status" class:q={a.waiting} title={a.status}>{a.status}</span></span>
        {/if}
        {#if a.task?.state === "running" && a.task.step}
          <span><span class="k">doing</span> <span class="v" data-testid="task-step">{a.task.step}</span></span>
        {/if}
        {#if resources}
          <span data-testid="runtime" title={resources.runtime}><span class="k">runtime</span> {runtimeLabel(resources.runtime)}</span>
          <span class="usage" data-testid="memory" title={share(resources.usage?.memory, resources.memory) || undefined}><span class="k">memory</span> <span class="v">{memoryText(resources)}</span>{#if memoryPct !== null}<span class="gauge" role="progressbar" aria-label="memory" aria-valuemin="0" aria-valuemax="100" aria-valuenow={memoryPct} data-tone={usageTone(memoryPct)}><i style:width={`${memoryPct}%`}></i></span>{/if}</span>
          <span class="usage" data-testid="cpu" title={share(resources.usage?.cpus, resources.cpus) || undefined}><span class="k">CPU</span> <span class="v">{cpuText(resources)}</span>{#if cpuPct !== null}<span class="gauge" role="progressbar" aria-label="CPU" aria-valuemin="0" aria-valuemax="100" aria-valuenow={cpuPct} data-tone={usageTone(cpuPct)}><i style:width={`${cpuPct}%`}></i></span>{/if}</span>
        {/if}
        {#if a.holder}<span class="presence" data-live data-testid="presence"><span class="k">terminal held by</span> <Actor actor={a.holder} you /></span>{/if}
      </div>
      {#if a.previews?.length}<Previews agent={a.name} previews={a.previews} off={featureOff(data.project, "previews")} />{/if}
    {:else}
      <p class="muted">Loading…</p>
    {/if}
  </div>
</aside>
