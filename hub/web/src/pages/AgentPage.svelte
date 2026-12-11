<script lang="ts">
  import { api } from "../lib/api";
  import Previews from "../components/Previews.svelte";
  import { app, errorText, toast } from "../lib/app.svelte";
  import { operate } from "../lib/agentops";
  import { activityKind, activityLabel, ago, initials, stamp, taskDoing, taskFailedLabel } from "../lib/format";
  import { poll, type Poll } from "../lib/live";
  import { href, navigate, type AgentTab } from "../lib/router.svelte";
  import type { AgentAnswer, AgentResources, ChatMessage, Task } from "../lib/types";
  import { openTerm, roomMade, termId, workspace } from "../lib/workspace.svelte";
  import Icon from "../components/Icon.svelte";
  import NetworkView from "../components/NetworkView.svelte";
  import Pill from "../components/Pill.svelte";
  import TaskTable from "../components/TaskTable.svelte";
  import MessageTable from "../components/MessageTable.svelte";
  // the chat (AHP's reducers, Markdown) is a chunk of its own, loaded when an agent's chat is first shown. Its font comes here too: what
  // the chat tab says when there is no chat to show is written in it, and ChatView may never be loaded.
  import "@fontsource-variable/inter/wght.css";
  const chatView = () => import("../components/ChatView.svelte");
  import ErrorPage from "./ErrorPage.svelte";
  import { featureOff } from "../lib/features";
  import { cpuText, memoryText, resourcesEvery, share } from "../lib/resources";

  let { project, agent, tab }: { project: string; agent: string; tab: AgentTab } = $props();

  let data = $state<AgentAnswer | null>(null);
  // the agent's first section is its chat when it was spawned with the Rich UI, else its activity: the address without a section shows it
  const shown = $derived(tab === "overview" ? (data?.agent.richUI ? "chat" : "activity") : tab);

  let failure = $state<unknown>(null);
  let logs = $state<string | null>(null);
  let activity = $state<Task[] | null>(null);
  let sent = $state<ChatMessage[] | null>(null);

  const a = $derived(data?.agent);
  // the project does not have the agent while it is being made, or once a spawn failed: it has a task and no state
  const made = $derived(!!a?.state);
  const busy = $derived(a?.task?.state === "running");
  const offline = $derived(!!data?.project.offlineSince);
  const isOpen = $derived(workspace.terms.some((t) => t.id === termId(project, agent)));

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
  const readsResources = $derived(made && !offline && !featureOff(data?.project, "resources"));
  let resourcesPoll: Poll | null = null; // not state: the effects below do not follow it
  $effect(() => {
    if (!readsResources) return;
    const p = (resourcesPoll = poll(async () => { resources = (await api.resources(project)).find((r) => r.agent === agent) ?? null; }, resourcesEvery));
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
    if (tab === "logs") void api.logs(project, agent).then((t) => (logs = t)).catch((e) => toast(errorText(e), "error"));
  });

  // a removal goes on in the project's list, where the agent says it is being removed until it is gone
  async function act(verb: "start" | "stop" | "rm") {
    if (!(await operate(project, agent, verb))) return;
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

  function attach() {
    roomMade(openTerm(project, agent));
  }
</script>

{#if failure}
  <ErrorPage error={failure} />
{:else if data && a}
  <div class="page agent" data-chat={chatMode || undefined}>
    <!-- one dense header for every section: where it is, the agent and its state, what it is about, and what can be done to it -->
    <header class="ahead">
      <div class="arow">
        <div class="who">
          <nav class="crumbs" aria-label="Breadcrumb"><a href={href.project(project)}>{data.project.name}</a> / <a href={href.project(project)}>Agents</a> /</nav>
          <h1 class="h-page">{a.name}</h1>
          {#if made}<Pill kind={activityKind(a.activity, a.waiting)} label={activityLabel(a.activity, a.waiting)} testid="activity" />{/if}
          {#if a.task}{#if busy}<Pill kind="starting" label={taskDoing(a.task.verb)} testid="task" />{:else}<Pill kind="error" label={taskFailedLabel(a.task.verb, a.task.state)} testid="task" />{/if}{/if}
          {#if a.waiting}<span class="pill" data-s="waiting" data-testid="waiting">waiting for an answer</span>{/if}
          {#if a.stale}<span class="pill" data-s="warn" title="its template changed in a way the running container cannot follow (an egress change only reloads the proxy): remove it and spawn again">stale</span>{/if}
          {#if a.denied}<a class="pill" data-s="error" href={href.agent(project, agent, "network")} title="hosts the proxy refused this agent in the last hour">{a.denied} denied</a>{/if}
        </div>
        <span class="btn-group">
          {#if a.canOperate && a.running && !offline}<button class="btn" data-size="sm" data-variant="primary" data-key="a" aria-label={isOpen ? "Go to terminal" : "Attach"} aria-keyshortcuts="a" disabled={busy || !!terminalOff} title={terminalOff || undefined} onclick={attach}><Icon name="attach" size="sm" /><span class="lbl">{isOpen ? "Go to terminal" : "Attach"}</span> <span class="kbd">a</span></button>{/if}
          {#if a.canOperate && made && !offline}
            {#if a.running}<button class="btn" data-size="sm" aria-label="Stop" disabled={busy} onclick={() => act("stop")}><Icon name="stop" size="sm" /><span class="lbl">Stop</span></button>
            {:else}<button class="btn" data-size="sm" aria-label="Start" disabled={busy} onclick={() => act("start")}><Icon name="play" size="sm" /><span class="lbl">Start</span></button>{/if}
            <button class="btn" data-size="sm" data-variant="danger" aria-label="Remove" disabled={busy} onclick={() => act("rm")}><Icon name="trash" size="sm" /><span class="lbl">Remove</span></button>
          {/if}
        </span>
      </div>
      <div class="sub">
        {#if a.task && busy}
          <span class="now" data-testid="task-step">{a.task.step || "…"}</span><span class="muted">· {a.task.creator}, started {ago(a.task.startedAt)}</span>
        {/if}
        {#if a.status}
          <span class="now" data-testid="status" class:q={a.waiting} title={a.status}>{a.status}</span>
        {/if}
        <span class="metaline" data-testid="details">
          <span><span class="k">template</span> <a href={href.project(project)}>{a.template}</a></span>
          <span><span class="k">by</span> {a.creator}</span>
          <span title={stamp(a.createdAt)}><span class="k">created</span> {ago(a.createdAt)}</span>
          {#if resources}
            <span data-testid="runtime"><span class="k">runtime</span> {resources.runtime}</span>
            <span data-testid="memory" title={share(resources.usage?.memory, resources.memory) || undefined}><span class="k">memory</span> {memoryText(resources)}</span>
            <span data-testid="cpu" title={share(resources.usage?.cpus, resources.cpus) || undefined}><span class="k">CPU</span> {cpuText(resources)}</span>
          {/if}
          {#if a.holder}<span class="presence" data-live data-testid="presence"><span class="k">terminal held by</span> <span class="avatar" data-me={a.holder === app.user?.username ? "" : undefined}>{initials(a.holder)}</span>{a.holder === app.user?.username ? "you" : a.holder}</span>{/if}
        </span>
      </div>
    </header>

    {#if a.task && !busy}
      <div class="banner" role="alert"><span class="tag">! {taskFailedLabel(a.task.verb, a.task.state)}</span>
        <div class="body" data-testid="task-error">{a.task.error}</div>
        {#if a.task.canDismiss}<button class="btn" data-size="sm" onclick={dismiss}>Dismiss</button>{/if}</div>
    {/if}
    {#if a.waiting}
      <div class="banner" data-tone="info" role="status"><span class="tag">? Waiting for an answer</span><div class="body">The agent asked a question and nobody has answered it. Answer it in the terminal, or from a messaging client.</div></div>
    {/if}

    {#if a.previews?.length}<Previews agent={a.name} previews={a.previews} off={featureOff(data.project, "previews")} compact={chatMode} />{/if}

    {#if overseeing}
      <p class="muted" data-testid="overseeing">Its activity, logs and network take a role on the project: give yourself one on its <a href={href.project(project, "members")}>Members</a> tab.</p>
    {:else}
    <div class="tabs" class:slim={chatMode} role="tablist">
      <a class="tab" role="tab" href={href.agent(project, agent, "chat")} aria-selected={shown === "chat"} data-testid="chat-tab">Chat</a>
      <a class="tab" role="tab" href={href.agent(project, agent, a.richUI ? "activity" : "overview")} aria-selected={shown === "activity"}>Activity</a>
      <a class="tab" role="tab" href={href.agent(project, agent, "network")} aria-selected={tab === "network"}>Network{#if a.denied} <span class="count">{a.denied}</span>{/if}</a>
      <a class="tab" role="tab" href={href.agent(project, agent, "logs")} aria-selected={tab === "logs"}>Logs</a>
    </div>
    {/if}

    {#if shown === "chat" && !overseeing}
      {#if a.richUI && a.running && !offline}
        <div class="chat-host">{#await chatView() then m}<m.default {project} {agent} />{/await}</div>
      {:else if busy && a.task}
        <!-- a spawn that runs, or a start or stop of one that does not: what it is doing, and where -->
        <div class="chat-blank" data-testid="chat-blank"><div>
          <h2>This agent is {taskDoing(a.task.verb)}…</h2>
          {#if a.task.step}<p>{a.task.step}</p>{/if}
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
          <p>Attach its terminal to interact directly.</p>
          {#if a.canOperate}
            {#if a.running}
              <button class="btn" data-variant="primary" data-testid="chat-attach" disabled={offline || busy || !!terminalOff}
                      title={offline ? "The project is offline" : terminalOff || undefined}
                      onclick={attach}>{isOpen ? "Go to terminal" : "Attach"}</button>
            {:else}
              <!-- the terminal is what is left, and it takes the agent to run: the action that gets there, not a dead button -->
              <button class="btn" data-variant="primary" data-testid="chat-start" disabled={busy} onclick={() => act("start")}>Start</button>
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
            <button class="btn" data-variant="primary" data-testid="chat-start" disabled={busy} onclick={() => act("start")}>Start</button>
          {/if}
        </div></div>
      {/if}
    {:else if shown === "activity" && !overseeing}
      {#if activity && sent}
        <section class="activity" aria-label="Messages"><h2 class="h-section">Messages</h2><MessageTable {agent} messages={sent} /></section>
        <section class="activity" aria-label="Tasks"><h2 class="h-section">Tasks from the hub</h2><TaskTable {project} tasks={activity} agentColumn={false} /></section>
      {:else}<p class="muted">Loading…</p>{/if}
    {:else if tab === "network" && !overseeing}
      <NetworkView {project} {agent} />
    {:else if overseeing}
      <!-- said above the tabs -->
    {:else if logs === null}
      <p class="muted">Loading…</p>
    {:else}
      <pre class="log" data-testid="text">{logs}</pre>
    {/if}
  </div>
{:else}
  <div class="page"><p class="muted">Loading…</p></div>
{/if}
