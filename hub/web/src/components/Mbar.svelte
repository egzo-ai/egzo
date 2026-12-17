<script lang="ts">
  import { app, projectName } from "../lib/app.svelte";
  import { agentStatus } from "../lib/agentstatus";
  import { agentView } from "../lib/agentview.svelte";
  import { href, nav } from "../lib/router.svelte";
  import { showPage, termById, workspace } from "../lib/workspace.svelte";
  import DetailsToggle from "./DetailsToggle.svelte";
  import Icon from "./Icon.svelte";
  import StatusDot from "./StatusDot.svelte";

  const term = $derived(termById(workspace.active));
  const status = $derived.by(() => {
    const r = nav.route;
    if (r.name !== "agent" || workspace.active !== null) return null;
    // the agent's page polls its own full record (including a spawn or failed task the projects list may not have yet); use it when it is this agent
    const a = (agentView.project === r.project && agentView.agent === r.agent ? agentView.data?.agent : null) ?? app.projects.find((p) => p.id === r.project)?.agents.find((a) => a.name === r.agent);
    return a ? agentStatus(a) : null;
  });
  const title = $derived.by(() => {
    const r = nav.route;
    switch (r.name) {
      case "home": return "Projects";
      case "settings": return "Settings";
      case "project": return projectName(r.project);
      case "agent": return `${projectName(r.project)} / ${r.agent}`;
      case "job": return `${projectName(r.project)} / job approval`;
      default: return "egzo hub";
    }
  });
</script>

<header class="mbar">
  <button class="btn" data-variant="quiet" data-icon-only aria-label="Open menu" onclick={() => (workspace.navOpen = true)}><Icon name="list" /></button>
  <span class="t">
    <span class="txt">{#if term}<b>{term.agent}</b> <span class="muted">{projectName(term.project)}</span>{:else}{title}{/if}</span>
    {#if status}<span class="ast" data-testid="mbar-agent-status" data-s={status.kind} title={status.title || status.label} role="status" aria-live="polite"><StatusDot kind={status.kind} /><span class="sr-only">{status.label}</span></span>{/if}
  </span>
  <a class="btn inbox-btn" data-variant="quiet" data-icon-only href={href.inbox()} title="Inbox: what agents ask you, in every project"
    aria-label={app.inboxOpen ? `Inbox, ${app.inboxOpen} open` : "Inbox"} aria-current={nav.route.name === "inbox" ? "page" : undefined} onclick={showPage}>
    <Icon name="mail" size="sm" />
    {#if app.inboxOpen}<span class="badge" data-tone="accent" data-testid="inbox-count" aria-hidden="true">{app.inboxOpen}</span>{/if}
  </a>
  <button class="btn" data-variant="quiet" data-icon-only aria-label="Go to" onclick={() => (app.palette = true)}><Icon name="search" /></button>
  {#if workspace.phone && nav.route.name === "agent" && workspace.active === null}<DetailsToggle />{/if}

</header>
