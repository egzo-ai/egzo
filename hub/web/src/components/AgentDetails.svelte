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
  import { openTerm, roomMade, workspace } from "../lib/workspace.svelte";
  import TerminalButton from "./TerminalButton.svelte";
  import Icon from "./Icon.svelte";
  import Previews from "./Previews.svelte";
  import StartButton from "./StartButton.svelte";

  // The agent's details: a column of the app beside the page, as the left nav is one, opened from the page's header. It reads what the
  // agent's page polled (lib/agentview), so the two always say the same thing.
  let { project, agent }: { project: string; agent: string } = $props();

  const mine = $derived(agentView.project === project && agentView.agent === agent);
  const data = $derived(mine ? agentView.data : null);
  const resources = $derived(mine ? agentView.resources : null);
  const loading = $derived(mine && agentView.resourcesLoading);
  const memoryPct = $derived(resources ? usagePercent(resources.usage?.memory, resources.memory) : null);
  const cpuPct = $derived(resources ? usagePercent(resources.usage?.cpus, resources.cpus) : null);
  const a = $derived(data?.agent);
  const made = $derived(!!a?.state);
  // the project says what its agents may use: the rows are there before their values, so nothing moves when these come
  const reported = $derived(made && !a?.removedAt && !featureOff(data?.project, "resources"));
  const running = $derived(!!a?.running);
  const busy = $derived(a?.task?.state === "running");
  const offline = $derived(!!data?.project.offlineSince);
  const terminalOff = $derived(data ? featureOff(data.project, "terminal") : false);

  function openTerminal() {
    roomMade(openTerm(project, agent));
  }

  async function act(verb: "start" | "stop" | "rm") {
    if (!(await operate(project, agent, verb, { keepOff: featureOff(data?.project, "agent-data") }))) return;
    if (verb === "rm") {
      navigate(href.project(project));
      return;
    }
    agentView.data = await api.agent(project, agent);
  }
</script>

{#snippet noValue()}<span class="v muted">{#if loading}<i class="blank" data-loading></i>{:else}—{/if}</span>{/snippet}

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
        <TerminalButton open={workspace.terms.some((t) => t.project === project && t.agent === agent)} disabled={busy || !!terminalOff} title={terminalOff || undefined} testid="panel-terminal" onclick={openTerminal} />
        <button class="btn" data-size="sm" data-testid="panel-stop" disabled={busy} onclick={() => act("stop")}>
          <Icon name="stop" size="sm" /><span class="lbl">Stop</span>
        </button>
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
      <!-- the facts in groups: what it does now, where it comes from, how it commits; then what it serves, what it uses, and its background tasks -->
      <div class="groups" data-testid="details">
        <section class="group" aria-labelledby="dg-state">
          <h3 class="h-section" id="dg-state">Status</h3>
          <div class="metaline">
            <!-- the agent's own status line: the group's heading names it, so it has the whole width and no label -->
            {#if a.status}<p class="status-line" data-testid="status" class:q={a.waiting}>{a.status}</p>{:else}<p class="status-line muted" data-testid="status">no status</p>{/if}
            {#if a.task?.state === "running" && a.task.step}
              <span><span class="k">doing</span> <span class="v" data-testid="task-step">{a.task.step}</span></span>
            {/if}
          </div>
        </section>
        <section class="group" aria-labelledby="dg-origin">
          <h3 class="h-section" id="dg-origin">Origin</h3>
          <div class="metaline">
            <span><span class="k">template</span> <span class="v">{#if a.template}<a class="tpl-link" href={href.template(project, a.template)} title="Template details: what {a.template} gives an agent"><Icon name="bot" size="sm" />{a.template}</a>{:else}<span class="muted">none</span>{/if}</span></span>
            <span data-testid="owner"><span class="k">owner</span> <span class="v"><Actor actor={a.creator} {project} /></span></span>
            <span title={stamp(a.createdAt)}><span class="k">created</span> <span class="v">{ago(a.createdAt)}</span></span>
            {#if a.removedAt}<span title={stamp(a.removedAt)} data-testid="removed-at"><span class="k">removed</span> <span class="v">{ago(a.removedAt)}</span></span>{/if}
          </div>
        </section>
        {#if a.gitIdentity}
          <section class="group" aria-labelledby="dg-git">
            <h3 class="h-section" id="dg-git">Git</h3>
            <div class="metaline" data-testid="git-identity" title="Commit identity fixed at spawn">
              <span><span class="k">author</span> <span class="v">{a.gitIdentity.name}</span></span>
              <span><span class="k">email</span> <span class="v">{a.gitIdentity.email}</span></span>
              <span data-testid="co-author"><span class="k">co-authored-by</span> <span class="v">{a.gitIdentity.coAuthor ? "allowed" : "not allowed"}</span></span>
            </div>
          </section>
        {/if}
      </div>
      {#if a.previews?.length}<Previews agent={a.name} previews={a.previews} off={featureOff(data.project, "previews")} />{/if}
      {#if resources || a.holder || running || reported}
        <section class="group" aria-labelledby="dg-res">
          <h3 class="h-section" id="dg-res">Resources</h3>
          <div class="metaline">
            {#if a.holder}<span class="presence" data-live data-testid="presence"><span class="k">terminal</span> <span class="v"><Actor actor={a.holder} you /></span></span>
            {:else if running}<span data-testid="presence"><span class="k">terminal</span> <span class="v muted">free</span></span>{/if}
            {#if resources}
              <span data-testid="runtime" title={resources.runtime}><span class="k">runtime</span> <span class="v">{runtimeLabel(resources.runtime)}</span></span>
              <span class="usage" data-testid="memory" title={share(resources.usage?.memory, resources.memory) || undefined}><span class="k">memory</span> <span class="v">{memoryText(resources)}</span>{#if memoryPct !== null}<span class="gauge" role="progressbar" aria-label="memory" aria-valuemin="0" aria-valuemax="100" aria-valuenow={memoryPct} data-tone={usageTone(memoryPct)}><i style:width={`${memoryPct}%`}></i></span>{/if}</span>
              <span class="usage" data-testid="cpu" title={share(resources.usage?.cpus, resources.cpus) || undefined}><span class="k">CPU</span> <span class="v">{cpuText(resources)}</span>{#if cpuPct !== null}<span class="gauge" role="progressbar" aria-label="CPU" aria-valuemin="0" aria-valuemax="100" aria-valuenow={cpuPct} data-tone={usageTone(cpuPct)}><i style:width={`${cpuPct}%`}></i></span>{/if}</span>
            {:else if reported}
              <!-- the same rows, empty until the link answers; a dash when it has nothing on this agent -->
              <span aria-busy={loading || undefined}><span class="k">runtime</span> {@render noValue()}</span>
              {#each ["memory", "CPU"] as label (label)}
                <span class="usage" aria-busy={loading || undefined}><span class="k">{label}</span> {@render noValue()}{#if loading && running}<span class="gauge" data-loading></span>{/if}</span>
              {/each}
            {/if}
          </div>
        </section>
      {/if}
      <!-- last: tasks come and go, and must not move the rest -->
      {#if a.backgroundTasks?.length}
        <section class="group" aria-labelledby="dg-tasks">
          <h3 class="h-section" id="dg-tasks">Background tasks</h3>
          <ul class="bg-tasks">
            {#each a.backgroundTasks as t}<li data-testid="background-task"><span class="k">{t.type}</span><span class="t">{t.text}</span></li>{/each}
          </ul>
        </section>
      {/if}
    {:else}
      <p class="muted">Loading…</p>
    {/if}
  </div>
</aside>
