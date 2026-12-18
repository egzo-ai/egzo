<script lang="ts">
  import { agentName, app, projectName, seesLinks, toggleTheme } from "../lib/app.svelte";
  import { agentStatus } from "../lib/agentstatus";
  import { agentView } from "../lib/agentview.svelte";
  import { href, nav } from "../lib/router.svelte";
  import { showPage, termById, workspace } from "../lib/workspace.svelte";
  import Avatar from "./Avatar.svelte";
  import DetailsToggle from "./DetailsToggle.svelte";
  import Icon from "./Icon.svelte";
  import Logo from "./Logo.svelte";
  import StatusDot from "./StatusDot.svelte";

  let { onsignout }: { onsignout: () => void } = $props();

  const route = $derived(nav.route);
  const offline = $derived(app.projects.filter((p) => p.offlineSince).length);
  const term = $derived(termById(workspace.active));
  const status = $derived.by(() => {
    const r = nav.route;
    if (r.name !== "agent" || workspace.active !== null) return null;
    // the agent's page polls its own full record (including a spawn or failed task the projects list may not have yet); use it when it is this agent
    const a = (agentView.project === r.project && agentView.agent === r.agent ? agentView.data?.agent : null) ?? app.projects.find((p) => p.id === r.project)?.agents.find((a) => a.id === r.agent);
    return a ? agentStatus(a) : null;
  });
  // a phone's agent page: its tabs are a menu under its title, so the chat starts right under the bar
  const agentRec = $derived.by(() => {
    const r = nav.route;
    if (r.name !== "agent") return null;
    return agentView.project === r.project && agentView.agent === r.agent ? (agentView.data?.agent ?? null) : null;
  });
  const agentTabs = $derived.by(() => {
    const r = nav.route;
    if (r.name !== "agent" || !workspace.phone || workspace.active !== null) return null;
    const role = (agentView.project === r.project ? agentView.data?.project.role : null) ?? app.projects.find((p) => p.id === r.project)?.role;
    if (role === "overseer") return null;
    const rich = !!agentRec?.richUI && !agentRec.removedAt;
    const shown = r.tab === "overview" ? (rich ? "chat" : "activity") : r.tab;
    const list: { key: string; label: string; icon: string; href: string; count?: number }[] = [
      { key: "chat", label: "Chat", icon: "ask", href: href.agent(r.project, r.agent, "chat") },
      { key: "activity", label: "Activity", icon: "pulse", href: href.agent(r.project, r.agent, rich ? "activity" : "overview") },
      { key: "network", label: "Network", icon: "swap", href: href.agent(r.project, r.agent, "network"), count: agentRec?.denied || undefined },
      ...(agentRec?.removedAt ? [] : [{ key: "logs", label: "Logs", icon: "logs", href: href.agent(r.project, r.agent, "logs") }]),
    ];
    return { agent: agentName(r.project, r.agent), shown, current: list.find((t) => t.key === shown), list };
  });
  let tabsOpen = $state(false);
  $effect(() => { nav.route; tabsOpen = false; });
  function tabsKey(e: KeyboardEvent) { if (tabsOpen && e.key === "Escape") tabsOpen = false; }

  const title = $derived.by(() => {
    const r = nav.route;
    switch (r.name) {
      case "home": return "Projects";
      case "settings": return "Settings";
      case "project": return projectName(r.project);
      case "agent": return `${projectName(r.project)} / ${agentName(r.project, r.agent)}`;
      case "job": return `${projectName(r.project)} / job approval`;
      case "inbox": return "Inbox";
      default: return "egzo hub";
    }
  });
</script>

<svelte:window onkeydown={tabsKey} />
<header class="topbar">
  <button class="btn menu-btn" data-variant="quiet" data-icon-only aria-label="Open menu" onclick={() => (workspace.navOpen = true)}><Icon name="list" /></button>
  <a class="brand" href={href.home()} aria-label="egzo hub, all projects" onclick={showPage}><Logo /><b>egzo<span>/hub</span></b></a>
  <span class="ctx">
    {#if status}<span class="ast" data-testid="mbar-agent-status" data-s={status.kind} title={status.title || status.label} role="status" aria-live="polite"><StatusDot kind={status.kind} /><span class="sr-only">{status.label}</span></span>{/if}
    {#if agentTabs}
      <span class="txt"><b>{agentTabs.agent}</b></span>
    {:else}
    <span class="txt">{#if term}<b>{agentName(term.project, term.agent)}</b> <span class="muted">{projectName(term.project)}</span>{:else}{title}{/if}</span>
    {/if}
  </span>
  {#if agentTabs?.current}
    <button class="sec-btn" aria-haspopup="menu" aria-expanded={tabsOpen} aria-label="Section: {agentTabs.current.label}, switch" onclick={() => (tabsOpen = !tabsOpen)}>
      <span>{agentTabs.current.label}</span><Icon name="chev-d" />
    </button>
  {/if}
  <nav class="hubbar-links" aria-label="Hub">
    <a class="hide-sm" href={href.home()} aria-current={route.name === "home" ? "page" : undefined} onclick={showPage}>
      <Icon name="stack" size="sm" /><span>Projects</span>
    </a>
    <a class="inbox-link" href={href.inbox()} aria-current={route.name === "inbox" ? "page" : undefined}
      aria-label={app.inboxOpen ? `Inbox, ${app.inboxOpen} open` : "Inbox"} title="Inbox: what agents ask you, in every project" onclick={showPage}>
      <Icon name="mail" size="sm" /><span class="hide-sm">Inbox</span>
      {#if app.inboxOpen}<span class="badge" data-tone="accent" data-testid="inbox-count" aria-hidden="true">{app.inboxOpen}</span>{/if}
    </a>
    {#if seesLinks()}
      <a class="hide-sm" href={href.settings()} aria-current={route.name === "settings" && route.tab !== "account" ? "page" : undefined} aria-label={offline ? `Settings: ${offline} of ${app.projects.length} projects offline` : "Settings"} onclick={showPage}>
        <Icon name="gear" size="sm" /><span>Settings</span>{#if offline}<span class="warn">⌁ {offline} offline</span>{/if}
      </a>
    {/if}
  </nav>
  {#if !agentTabs}
  <button class="goto" aria-label="Go to a project or agent" onclick={() => (app.palette = true)}>
    <Icon name="search" size="sm" /><span class="t">Go to…</span><span class="kbd">:</span>
  </button>
  {/if}
  {#if workspace.phone && nav.route.name === "agent" && workspace.active === null}<DetailsToggle />{/if}
  {#if !workspace.phone}
    <span class="grow"></span>
    {#if workspace.terms.length}<span class="muted" title="Open terminals, across all projects">{workspace.terms.length} terminal{workspace.terms.length === 1 ? "" : "s"} open</span>{/if}
    <a class="me" data-testid="signed-in-as" href={href.account()} title="Your account" aria-current={route.name === "settings" && route.tab === "account" ? "page" : undefined} onclick={showPage}>
      {#if app.user}<Avatar user={app.user} me />{/if}<span class="t">{app.user?.username}{#if app.user?.isOperator}&nbsp;· operator{/if}</span>
    </a>
    <button class="btn" data-variant="quiet" data-size="sm" data-icon-only aria-label="Switch theme" onclick={toggleTheme}><Icon name="sun" /></button>
    <button class="btn" data-variant="quiet" data-size="sm" data-icon-only aria-label="Sign out" title="Sign out" onclick={onsignout}><Icon name="signout" /></button>
  {/if}
</header>
{#if agentTabs && tabsOpen}
  <button class="agent-tabs-scrim" aria-label="Close sections" onclick={() => (tabsOpen = false)}></button>
  <nav class="agent-tabs-menu" aria-label="Agent sections">
    {#each agentTabs.list as t (t.key)}
      <a href={t.href} aria-current={t.key === agentTabs.shown ? "page" : undefined} onclick={() => (tabsOpen = false)}>
        <span>{t.label}</span>{#if t.count}<span class="count">{t.count} denied</span>{/if}
      </a>
    {/each}
  </nav>
{/if}
