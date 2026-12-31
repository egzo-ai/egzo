<script lang="ts">
  // What agents of every project asked the user and still needs an answer, one card each; the archive is what was resolved or archived.
  // An agent's reply or update on the user's own request is a new message card too, until the user archives it. An agent that waits on
  // the user in its chat (blocked on its harness's question or permission) is a card too, until it is unblocked.
  // ?project= and &agent= filter it to a project's messages, or to one agent's (the Graph's envelope links there).
  import Actor from "../components/Actor.svelte";
  import { api } from "../lib/api";
  import { agentName, errorText, refreshSession, toast } from "../lib/app.svelte";
  import { ago, stamp } from "../lib/format";
  import { jobStateKind, jobStateLabel } from "../lib/jobs";
  import { agentStatus } from "../lib/agentstatus";
  import { poll } from "../lib/live";
  import { href, nav, navigate } from "../lib/router.svelte";
  import type { InboxItem } from "../lib/types";
  import Pill from "../components/Pill.svelte";
  import Markdown from "../components/chat/Markdown.svelte";

  let { archived }: { archived: boolean } = $props();

  let items = $state<InboxItem[] | null>(null);
  let failure = $state("");
  // increments on a tab change or an action so a list request that started earlier cannot put back an item already handled
  let generation = 0;
  const params = $derived(new URLSearchParams(nav.path.split("?")[1] ?? ""));
  const project = $derived(params.get("project") ?? "");
  // agent: an agent's id; its name is on its items
  const agent = $derived(project ? (params.get("agent") ?? "") : "");
  let expanded = $state<Record<string, boolean>>({});
  // the card whose free answer is open, and whether it declines
  let writing = $state<{ id: string; outcome: "done" | "declined"; text: string } | null>(null);
  let busy = $state("");

  async function load() {
    const mine = ++generation;
    try {
      const list = await api.inbox(archived);
      if (mine !== generation) return;
      items = list;
      failure = "";
    } catch (e) {
      if (mine !== generation) return;
      if (items === null) failure = errorText(e);
      else throw e;
    }
  }
  // what arrives while the page is open: the list follows the hub even when a reply replaces an update and the count stays the same
  $effect(() => {
    void archived;
    generation++;
    items = null;
    failure = "";
    return poll(load);
  });

  const projects = $derived([...new Map((items ?? []).map((i) => [i.project, i.projectName])).entries()]);
  const shown = $derived((items ?? []).filter((i) => (!project || i.project === project) && (!agent || i.agent === agent)));
  const long = (i: InboxItem) => i.text.length > 600 || i.text.split("\n").length > 10;

  async function send(i: InboxItem, body: { text?: string; outcome?: string; choice?: string }) {
    busy = i.id;
    try {
      await api.answer(i.project, i.id, body);
      generation++;
      writing = null;
      items = (items ?? []).filter((x) => x.id !== i.id);
      void refreshSession();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = "";
    }
  }

  async function archive(i: InboxItem) {
    busy = i.id;
    try {
      await api.archiveInbox(i.project, i.id);
      generation++;
      items = (items ?? []).filter((x) => x.id !== i.id);
      void refreshSession();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = "";
    }
  }

  const isAgentMessage = (i: InboxItem) => i.kind === "reply" || i.kind === "update";

  function submit(e: SubmitEvent, i: InboxItem) {
    e.preventDefault();
    if (!writing) return;
    const text = writing.text.trim() || (writing.outcome === "declined" ? "Declined" : "");
    if (text) void send(i, { text, outcome: writing.outcome });
  }

  const outcomeKind = (o = "") => (o === "done" ? "done" : o === "declined" ? "warn" : "error");
  const shownStatus = (i: InboxItem) => agentStatus({ running: true, activity: i.kind === "chat" ? "blocked" : (i.activity ?? ""), waiting: false, status: i.status });
</script>

<div class="page">
  <div class="phead"><h1 class="h-page">Inbox</h1>{#if !archived && items}<span class="muted">{items.length}</span>{/if}</div>
  <div class="tabs" role="tablist" aria-label="Inbox sections">
    <a class="tab" role="tab" href={href.inbox(false, { project, agent })} aria-selected={!archived}>Waiting for you</a>
    <a class="tab" role="tab" href={href.inbox(true, { project, agent })} aria-selected={archived}>Archive</a>
  </div>

  {#if projects.length > 1 || agent}
    <div class="chips" role="group" aria-label="Filter">
      <button type="button" class="chip" aria-pressed={!project} onclick={() => navigate(href.inbox(archived))}>All</button>
      {#each projects as [id, name] (id)}
        <button type="button" class="chip" aria-pressed={project === id && !agent} onclick={() => navigate(href.inbox(archived, { project: project === id && !agent ? "" : id }))}>{name}</button>
      {/each}
      {#if agent}<button type="button" class="chip" aria-pressed="true" data-testid="inbox-agent" onclick={() => navigate(href.inbox(archived, { project }))}>{(items ?? []).find((i) => i.agent === agent)?.agentName ?? agentName(project, agent)} <span aria-hidden="true">×</span><span class="sr-only">: show every agent</span></button>{/if}
    </div>
  {/if}

  {#if items === null}
    {#if failure}
      <div class="banner" data-tone="error" role="alert"><span class="tag">! Inbox</span><div class="body">{failure}</div></div>
    {:else}
      <p class="muted">Loading…</p>
    {/if}
  {:else if shown.length === 0}
    <div class="empty">
      <h2>{archived ? "Nothing archived yet" : "Nothing waits for you"}</h2>
      <p class="muted">{archived ? "What agents asked you, and what you archived, lands here." : "When an agent asks you something or replies to your request, in any of your projects, it shows here."}</p>
    </div>
  {:else}
    <div class="cards" data-testid="inbox">
      {#each shown as i (i.id)}
        <article class="card" data-testid="inbox-item" data-message={i.id}>
          <header>
            <a href={href.project(i.project)}>{i.projectName}</a><span class="muted" aria-hidden="true">›</span><b><Actor actor={{ kind: "agent", id: i.agent, name: i.agentName }} project={i.project} /></b>
            {#if i.kind === "reply"}
              <Pill kind="neutral" label="agent reply" testid="agent-reply" />
              {#if i.outcome && i.outcome !== "done"}<Pill kind={outcomeKind(i.outcome)} label={i.outcome} testid="agent-reply-outcome" />{/if}
            {/if}
            {#if i.kind === "update"}<Pill kind="neutral" label="agent update" testid="agent-update" />{/if}
            {#if i.activity || i.kind === "chat"}{@const st = shownStatus(i)}<Pill kind={st.kind} label={st.label} title={st.title} />{/if}
            {#if i.status}<span class="status muted">{i.status}</span>{/if}
            {#if i.kind === "job" && i.job}<Pill kind={jobStateKind(i.job.state)} label={jobStateLabel(i.job.state)} />{/if}
            <span class="grow"></span>
            <time class="muted" title={stamp(i.time)}>{i.kind === "chat" ? "blocked" : i.kind === "job" ? "requested" : i.kind === "question" ? "asked" : i.kind === "reply" ? "replied" : i.kind === "update" ? "updated" : "sent"} {ago(i.time)}</time>
          </header>
          {#if i.kind === "job" && i.job}
            <h2 class="subject">{i.job.template}</h2>
            <p class="text">asks to run <code>{i.job.command.join(" ")}</code></p>
            {#if i.job.description}<p class="text job-description" data-testid="job-description">{i.job.description}</p>{/if}
            <p class="muted job-meta">
              {i.job.files.length} {i.job.files.length === 1 ? "file" : "files"}
              {#if i.job.secrets?.length} · {i.job.secrets.length} {i.job.secrets.length === 1 ? "secret" : "secrets"}{/if}
              {#if i.job.services?.length} · {i.job.services.length} {i.job.services.length === 1 ? "service" : "services"}{/if}
              {#if i.job.egress} · egress {i.job.egress}{/if}
            </p>
            <footer class="actions">
              <a class="btn" data-size="sm" data-variant="primary" href={href.job(i.project, i.job.id)} data-testid="review-job">Review job</a>
              <span class="grow"></span>
              <a class="btn" data-size="sm" data-variant="quiet" href={href.agent(i.project, i.agent)}>Open agent</a>
            </footer>
          {:else if i.kind === "chat"}
            <p class="text">Needs you in its chat.</p>
            <footer class="actions"><a class="btn" data-size="sm" data-variant="primary" href={href.agent(i.project, i.agent)}>Open chat</a></footer>
          {:else}
            {#if i.re && !isAgentMessage(i)}<div class="re muted">Re: {i.re}</div>{/if}
            <h2 class="subject">{i.subject}</h2>
            <div class="text" data-collapsed={long(i) && !expanded[i.id] ? "" : undefined}><Markdown source={i.text} /></div>
            {#if long(i)}<button type="button" class="more" onclick={() => (expanded[i.id] = !expanded[i.id])}>{expanded[i.id] ? "Show less" : "Show all"}</button>{/if}

            {#if archived}
              {#if !i.resolved && i.archived}
                <footer class="answer" data-testid="inbox-answer">
                  <span class="muted">archived</span>
                  <span class="grow"></span>
                  <time class="muted" title={stamp(i.archived)}>{ago(i.archived)}</time>
                </footer>
              {:else}
                <footer class="answer" data-testid="inbox-answer">
                  <Pill kind={outcomeKind(i.outcome)} label={i.outcome || "resolved"} />
                  {#if i.answeredBy}<span><b><Actor actor={i.answeredBy} project={i.project} operator /></b>{#if i.answer}:{/if}</span>{/if}
                  {#if i.answer}<span class="said"><Markdown source={i.answer} inline /></span>{/if}
                  <span class="grow"></span>
                  {#if i.resolved}<time class="muted" title={stamp(i.resolved)}>{ago(i.resolved)}</time>{/if}
                </footer>
              {/if}
            {:else if isAgentMessage(i)}
              <footer class="actions">
                <button type="button" class="btn" data-size="sm" disabled={busy === i.id} onclick={() => archive(i)}>Archive</button>
              </footer>
            {:else}
              <footer class="actions">
                {#each i.choices ?? [] as c, n (c)}
                  <button type="button" class="btn" data-size="sm" data-variant={n === 0 ? "primary" : undefined} title={n === 0 ? "the agent recommends it" : undefined} disabled={busy === i.id} onclick={() => send(i, { choice: c })}>{c}</button>
                {/each}
                <button type="button" class="btn" data-size="sm" disabled={busy === i.id} onclick={() => (writing = { id: i.id, outcome: "done", text: "" })}>Other answer…</button>
                <button type="button" class="btn" data-size="sm" disabled={busy === i.id} onclick={() => (writing = { id: i.id, outcome: "declined", text: "" })}>Decline</button>
                <button type="button" class="btn" data-size="sm" data-variant="quiet" title="Takes it out of the inbox without answering the agent" disabled={busy === i.id} onclick={() => archive(i)}>Archive</button>
                <span class="grow"></span>
                <a class="btn" data-size="sm" data-variant="quiet" href={href.agent(i.project, i.agent)}>Open chat</a>
              </footer>
              {#if writing?.id === i.id}
                <form class="write" onsubmit={(e) => submit(e, i)}>
                  <label class="sr-only" for="answer-{i.id}">{writing.outcome === "declined" ? "Why you decline" : "Your answer"}</label>
                  <!-- svelte-ignore a11y_autofocus -->
                  <textarea id="answer-{i.id}" class="textarea" autofocus placeholder={writing.outcome === "declined" ? "Why, if you want to say (optional)" : "Your answer"} bind:value={writing.text}></textarea>
                  <div class="row">
                    <button type="submit" class="btn" data-size="sm" data-variant="primary" disabled={busy === i.id || (writing.outcome === "done" && !writing.text.trim())}>{writing.outcome === "declined" ? "Decline" : "Send"}</button>
                    <button type="button" class="btn" data-size="sm" data-variant="quiet" onclick={() => (writing = null)}>Cancel</button>
                  </div>
                </form>
              {/if}
            {/if}
          {/if}
        </article>
      {/each}
    </div>
  {/if}
</div>

<style>
  .chips { display: flex; flex-wrap: wrap; gap: var(--space-2); margin-bottom: var(--space-1); }
  .chip { cursor: pointer; font: inherit; font-size: var(--text-xs); color: var(--text-2); }
  .chips .chip { height: 30px; padding: 0 var(--space-3); }
  .chip[aria-pressed="true"] { color: var(--accent-text); border-color: var(--accent-line); background: var(--accent-soft); }
  .cards { display: grid; gap: var(--space-4); max-width: 920px; }
  .card { display: grid; gap: var(--space-3); padding: var(--space-4) var(--space-5); background: var(--surface-1); border: 1px solid var(--border); border-radius: var(--radius-3); min-width: 0;
    box-shadow: 0 1px 2px rgb(0 0 0 / 0.04); }
  .card header, .card footer { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2); font-size: var(--text-xs); }
  .card header { color: var(--text-2); }
  .card header > time { color: var(--text-3); }
  .grow { flex: 1; }
  .status { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 40ch; }
  .re { font-size: var(--text-xs); }
  .subject { margin: 0; font-size: var(--text-md); font-weight: var(--weight-bold); letter-spacing: -0.01em; line-height: 1.4; overflow-wrap: anywhere; }
  .text { margin: 0; font-size: var(--text-sm); line-height: 1.6; overflow-wrap: anywhere; }
  .text[data-collapsed] { max-height: 12em; overflow: hidden; mask-image: linear-gradient(to bottom, #000 70%, transparent); }
  .more { justify-self: start; font: inherit; font-size: var(--text-xs); color: var(--text-2); background: none; border: 0; padding: 0; cursor: pointer; text-decoration: underline; }
  .answer .said { min-width: 0; overflow-wrap: anywhere; }
  .card .actions { gap: var(--space-2); align-items: center; margin-top: var(--space-1); }
  .card .actions .btn, .card .write .btn { height: auto; min-height: 32px; max-width: 100%; padding: 6px var(--space-3); font-size: var(--text-xs); line-height: 1.35; border-radius: var(--radius-2); }
  /* a choice can be a whole sentence: let it wrap inside the card instead of running off the screen */
  .card .actions .btn { white-space: normal; text-align: left; overflow-wrap: anywhere; }
  .card .actions .btn[data-variant="primary"] { text-align: left; }
  .write { display: grid; gap: var(--space-2); }
  .write .row { display: flex; gap: var(--space-2); }
  .job-meta { margin: 0; font-size: var(--text-xs); }
</style>
