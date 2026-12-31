<script lang="ts">
  import { onDestroy } from "svelte";
  import { api } from "../lib/api";
  import { errorText, toast } from "../lib/app.svelte";
  import { operate } from "../lib/agentops";
  import { taskDoing, taskFailedLabel } from "../lib/format";
  import { agentStatus, tasksRunning } from "../lib/agentstatus";
  import StatusDot from "../components/StatusDot.svelte";
  import { poll, type Poll } from "../lib/live";
  import { href, navigate, type AgentTab } from "../lib/router.svelte";
  import type { AgentAnswer, AgentResources, ChatMessage, Task } from "../lib/types";
  import { openTerm, roomMade, workspace } from "../lib/workspace.svelte";
  import { agentView } from "../lib/agentview.svelte";
  import TerminalButton from "../components/TerminalButton.svelte";
  import StartButton from "../components/StartButton.svelte";
  import DetailsToggle from "../components/DetailsToggle.svelte";
  import NetworkView from "../components/NetworkView.svelte";
  import Pill from "../components/Pill.svelte";
  import TaskTable from "../components/TaskTable.svelte";
  import MessageTable from "../components/MessageTable.svelte";
  import When from "../components/When.svelte";
  // the chat (AHP's reducers, Markdown) is a chunk of its own, loaded when an agent's chat is first shown. Its font comes here too: what
  // the chat tab says when there is no chat to show is written in it, and ChatView may never be loaded.
  import "@fontsource-variable/inter/wght.css";
  const chatView = () => import("../components/ChatView.svelte");
  import ErrorPage from "./ErrorPage.svelte";
  import { featureOff } from "../lib/features";
  import { resourcesEvery } from "../lib/resources";

  let { project, agent, tab }: { project: string; agent: string; tab: AgentTab } = $props();

  let data = $state<AgentAnswer | null>(null);
  // the agent's first section is its chat when it was spawned with the Rich UI, else its activity: the address without a section shows it.
  // A removed agent's first section is its activity: its history is what is left of it.
  const shown = $derived(tab === "overview" ? (data?.agent.richUI && !data.agent.removedAt ? "chat" : "activity") : tab);

  let failure = $state<unknown>(null);
  let logs = $state<string | null>(null);
  let activity = $state<Task[] | null>(null);
  let sent = $state<ChatMessage[] | null>(null);

  const a = $derived(data?.agent);
  const status = $derived(a ? agentStatus(a) : null);
  const tasks = $derived(tasksRunning(a?.backgroundTasks));
  // the project does not have the agent while it is being made, or once a spawn failed: it has a task and no state
  const made = $derived(!!a?.state);
  // the project removed it: its page keeps its history, and another agent may have its name since
  const removed = $derived(!!a?.removedAt);
  const busy = $derived(a?.task?.state === "running");
  const offline = $derived(!!data?.project.offlineSince);

  // The agent itself comes from what the hub already holds, so it is read often.
  $effect(() => poll(async () => {
    try {
      data = await api.agent(project, agent);
      failure = null;
    } catch (e) {
      if (!data) failure = e;
      else throw e;
    }
  }));
  // an operator with no role on the project sees the agent and its state, and no further
  const overseeing = $derived(data?.project.role === "overseer");
  // its runtime, limits and usage (docs/hub.md, "Resources"), read again every minute while the page is visible, and when it starts or stops
  let resources = $state<AgentResources | null>(null);
  let resourcesAnswered = $state(false); // a read ended, well or not: without resources then, none are on their way
  const readsResources = $derived(made && !removed && !offline && !featureOff(data?.project, "resources"));
  let resourcesPoll: Poll | null = null; // not state: the effects below do not follow it
  $effect(() => {
    if (!readsResources) return;
    const p = (resourcesPoll = poll(async () => {
      try {
        resources = (await api.resources(project)).find((r) => r.agent === agent) ?? null;
      } finally {
        resourcesAnswered = true;
      }
    }, resourcesEvery));
    return () => { p(); resourcesPoll = null; };
  });
  const running = $derived(!!a?.running);
  let lastRunning: boolean | null = null;
  $effect(() => {
    if (lastRunning !== null && running !== lastRunning) resourcesPoll?.soon();
    lastRunning = running;
  });
  // the terminal needs the hub and the project's link both to have it
  const terminalOff = $derived(featureOff(data?.project, "terminal"));
  $effect(() => {
    if (shown !== "activity") return;
    return poll(async () => {
      [activity, sent] = await Promise.all([api.tasks(project, agent), api.agentMessages(project, agent)]);
    }, 5000);
  });
  $effect(() => {
    if (tab === "logs" && made && !removed) void api.logs(project, agent).then((t) => (logs = t)).catch((e) => toast(errorText(e), "error"));
  });

  // a removal goes on in the project's list, where the agent says it is being removed until it is gone
  async function act(verb: "start" | "stop" | "rm") {
    if (!(await operate(project, agent, verb, { keepOff: featureOff(data?.project, "agent-data") }))) return;
    if (verb === "rm") navigate(href.project(project));
    else data = await api.agent(project, agent);
  }

  async function dismiss() {
    if (!a?.task) return;
    try {
      await api.dismissTask(project, a.task.id);
      if (made) data = await api.agent(project, agent);
      else navigate(href.project(project));
    } catch (e) {
      toast(errorText(e), "error");
    }
  }

  // whether the template's harness can serve the Rich UI at all: the project lists those templates (docs/hub.md, "Rich UI"), so an agent
  // without a chat can be told apart from one whose harness has none.
  const richOffered = $derived(!!a && !!data?.project.richUI?.[a.template]);
  // the chat fills the page under the agent's header, as a chat does: also when there is no chat to show, which says why in that space
  const chatMode = $derived(shown === "chat" && !overseeing);

  // the agent its details panel shows is this page's: it is a column of the app, not of the page, and must not poll it twice
  $effect(() => {
    agentView.project = project;
    agentView.agent = agent;
    agentView.data = data;
    agentView.resources = resources;
    agentView.resourcesLoading = readsResources && !resourcesAnswered;
  });
  onDestroy(() => {
    if (agentView.project === project && agentView.agent === agent) {
      agentView.data = null;
      agentView.resources = null;
      agentView.resourcesLoading = false;
    }
  });

  function openTerminal() {
    roomMade(openTerm(project, agent));
  }
</script>

{#if failure}
  <ErrorPage error={failure} />
{:else if data && a}
  <!-- what a phone's top bar leaves out: the warnings that have no banner of their own -->
  {#snippet warnings()}
    {#if a.stale}<span class="pill" data-s="warn" data-testid="stale" title="its template changed in a way the running container cannot follow (an egress change only reloads the proxy): egzo project up recreates it on its data, with --force while it runs">stale</span>{/if}
    {#if a.denied}<a class="pill" data-s="error" href={href.agent(project, agent, "network")} title="hosts the proxy refused this agent in the last hour">{a.denied} denied</a>{/if}
  {/snippet}
  <div class="page agent" data-chat={chatMode || undefined}>
    <!-- one dense header for every section: where it is, the agent and its state; its details and what can be done to it are elsewhere.
         On a phone the top bar is that header, and the details icon is beside its search. -->
    {#if !workspace.phone}
    <header class="ahead">
      <div class="arow">
        <div class="who">
          <nav class="crumbs" aria-label="Breadcrumb"><a href={href.project(project)}>{data.project.name}</a> / <a href={href.project(project)}>Agents</a> /</nav>
          <h1 class="h-page agent-h">{#if status}<StatusDot kind={status.kind} title={status.label} />{/if}{a.name}</h1>
          {#if status && (made || a.task)}<Pill kind={status.kind} label={status.label} title={status.title} testid={a.task ? "task" : "activity"} />{/if}
          {#if tasks}<span class="muted" data-testid="background-tasks" title={tasks.title}>{tasks.label}</span>{/if}
          {@render warnings()}
        </div>
        <!-- its details are a panel of their own: a column where there is room, a drawer over the page where there is not -->
        <DetailsToggle size="sm" />
      </div>
    </header>
    {/if}

    {#if workspace.phone && (a.stale || a.denied)}
      <div class="alerts" data-testid="alerts">{@render warnings()}</div>
    {/if}

    {#if a.removedAt}
      <div class="banner" data-tone="info" role="status" data-testid="removed"><div class="body">Removed <When at={a.removedAt} />.</div></div>
    {/if}
    {#if a.task && !busy}
      <div class="banner" role="alert"><span class="tag">! {taskFailedLabel(a.task.verb, a.task.state)}</span>
        <div class="body" data-testid="task-error">{a.task.error}</div>
        {#if a.task.canDismiss}<button class="btn" data-size="sm" onclick={dismiss}>Dismiss</button>{/if}</div>
    {/if}
    {#if a.waiting}
      <div class="banner" data-tone="waiting" role="status"><span class="tag">? Waiting for an answer</span><div class="body">The agent asked a question and nobody has answered it. Answer it in the terminal, or from a messaging client.</div></div>
    {/if}

    {#if overseeing}
      <p class="muted" data-testid="overseeing">Its activity, logs and network take a role on the project: give yourself one on its <a href={href.project(project, "members")}>Members</a> tab.</p>
    {:else if !workspace.phone}
      <!-- on a phone the tabs are in the top bar's title -->
      <div class="tabs" role="tablist">
        <a class="tab" role="tab" href={href.agent(project, agent, "chat")} aria-selected={shown === "chat"} data-testid="chat-tab">Chat</a>
        <a class="tab" role="tab" href={href.agent(project, agent, a.richUI ? "activity" : "overview")} aria-selected={shown === "activity"}>Activity</a>
        <a class="tab" role="tab" href={href.agent(project, agent, "network")} aria-selected={tab === "network"}>Network{#if a.denied} <span class="count">{a.denied}</span>{/if}</a>
        {#if !removed}<a class="tab" role="tab" href={href.agent(project, agent, "logs")} aria-selected={tab === "logs"}>Logs</a>{/if}
      </div>
    {/if}

    {#if shown === "chat" && !overseeing}
      {#if a.richUI && a.running && !offline}
        <div class="chat-host">{#await chatView() then m}<m.default {project} {agent} name={a.name} />{/await}</div>
      {:else if busy && a.task}
        <!-- a spawn that runs, or a start or stop of one that does not: what it is doing, and where -->
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>This agent is {taskDoing(a.task.verb)}…</h2>
          {#if a.task.step}<p>{a.task.step}</p>{/if}
        </div></div>
      {:else if removed}
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>This agent was removed.</h2>
          <p>Only the activity and network history remains available here.</p>
        </div></div>
      {:else if !made}
        <!-- no state at all: a spawn failed, and its banner is above -->
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>This agent was not created.</h2>
          <p>The task above says why.</p>
        </div></div>
      {:else if !a.richUI}
        <!-- the tab is here for everyone, so that a missing chat is explained rather than guessed at -->
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>{richOffered ? "This agent was created without enabling the rich chat interface." : "This agent does not support a rich chat interface."}</h2>
          {#if richOffered}<p class="muted" data-testid="rich-hint" title="Spawn a new agent with Rich UI checked: this one was created without it.">Rich UI: chosen at spawn</p>{/if}
          <p>Use <b>Terminal</b> to interact directly.</p>
          {#if a.canOperate}
            {#if a.running}
              <TerminalButton open={workspace.terms.some((t) => t.project === project && t.agent === agent)} disabled={offline || busy || !!terminalOff} testid="chat-terminal"
                              title={offline ? "The project is offline" : terminalOff || undefined} onclick={openTerminal} />
            {:else}
              <!-- the terminal is what is left, and it takes the agent to run: the action that gets there, not a dead button -->
              <StartButton testid="chat-start" disabled={busy} onclick={() => act("start")} />
            {/if}
          {/if}
        </div></div>
      {:else if offline}
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>This project is offline.</h2>
          <p>Its chat opens again when the project's link connects.</p>
        </div></div>
      {:else}
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>This agent is not currently running.</h2>
          <p>Its chat opens when it runs.</p>
          {#if a.canOperate}
            <StartButton testid="chat-start" disabled={busy} onclick={() => act("start")} />
          {/if}
        </div></div>
      {/if}
    {:else if shown === "activity" && !overseeing}
      {#if activity && sent}
        <section class="activity" aria-label="Messages"><h2 class="h-section">Messages</h2><MessageTable {agent} {project} messages={sent} /></section>
        <section class="activity" aria-label="Tasks"><h2 class="h-section">Tasks from the hub</h2><TaskTable {project} tasks={activity} agentColumn={false} /></section>
      {:else}<p class="muted">Loading…</p>{/if}
    {:else if tab === "network" && !overseeing}
      <NetworkView {project} {agent} />
    {:else if overseeing}
      <!-- said above the tabs -->
    {:else if removed}
      <p class="muted">A removed agent has no logs: its container is gone.</p>
    {:else if logs === null}
      <p class="muted">Loading…</p>
    {:else}
      <pre class="log" data-testid="text">{logs}</pre>
    {/if}
  </div>
{:else}
  <div class="page"><p class="muted">Loading…</p></div>
{/if}
