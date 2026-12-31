<script lang="ts">
  import { api } from "../lib/api";
  import { app, errorText } from "../lib/app.svelte";
  import { autoOpensTerminal, richUIPrechecked } from "../lib/agententry";
  import { featureOff } from "../lib/features";
  import { gitIdentityError, initialGitIdentity, startsGitIdentityEditing } from "../lib/gitident";
  import { poll } from "../lib/live";
  import { suggestName } from "../lib/names";
  import { deleteData, itemText, itemTitle } from "../lib/removed";
  import { href, navigate } from "../lib/router.svelte";
  import { followTask, onScreen } from "../lib/tasks";
  import type { Project, RemovedAgent, Template } from "../lib/types";
  import { openTerm, workspace } from "../lib/workspace.svelte";
  import Actor from "../components/Actor.svelte";
  import Icon from "../components/Icon.svelte";
  import ErrorPage from "./ErrorPage.svelte";

  // A page of its own, not a dialog: on a phone the keyboard covers the bottom of a dialog, and the form grows.
  let { id, template: chosen }: { id: string; template?: string } = $props();

  let project = $state<Project | null>(null);
  let failure = $state<unknown>(null);
  let templates = $state<Template[] | null>(null);
  let form = $state({ template: "", name: "", suggested: "", task: "", unattended: false, richUI: false, gitName: "", gitEmail: "", coAuthor: true });
  let gitEditing = $state(false);
  let spawnError = $state("");
  let submitting = $state(false);
  let started = false; // the form is filled once, when the project is first read: later reads keep what the user typed

  // what removed agents left, by name: a spawn under one of their names re-uses it, or waits until it is deleted. The project refuses
  // what this page has not read, so nothing waits for it.
  let removed = $state<RemovedAgent[]>([]);
  let reuse = $state(""); // the name whose data the user chose to re-use
  let removedError = $state("");
  async function loadRemoved() {
    try {
      removed = await api.removed(id);
      removedError = "";
    } catch (e) {
      removedError = errorText(e);
    }
  }
  const readsRemoved = $derived(!!project?.canSpawn && !project.offlineSince && !featureOff(project, "agent-data"));
  $effect(() => {
    if (readsRemoved) void loadRemoved();
  });
  const left = $derived(removed.find((r) => r.name === form.name.trim()));
  const reusing = $derived(!!left && reuse === left.name);
  const deleting = $derived(left?.task?.state === "running");

  // where the page came from, and where it goes back to: the template's page, or the project's agents
  const back = $derived(chosen ? href.template(id, chosen) : href.project(id));

  function suggest(template: string): string {
    return suggestName(template, [...(project?.agents ?? []), ...removed].map((a) => a.name));
  }

  async function loadProject() {
    try {
      project = await api.project(id);
      failure = null;
    } catch (e) {
      if (!project) failure = e;
      else throw e;
    }
    if (started || !project) return;
    started = true;
    const template = chosen && project.templates.includes(chosen) ? chosen : (project.templates[0] ?? "");
    const suggested = suggest(template);
    const git = initialGitIdentity(app.user);
    gitEditing = startsGitIdentityEditing(git);
    form = { template, name: suggested, suggested, task: "", unattended: false, richUI: richUIPrechecked(!!project.richUI?.[template]), gitName: git.name, gitEmail: git.email, coAuthor: git.coAuthor };
  }
  $effect(() => poll(loadProject));
  $effect(() => {
    if (!project || project.role === "overseer" || project.offlineSince) return;
    api.templates(id).then((t) => (templates = t)).catch(() => {});
  });

  // the Rich UI needs the template's harness to have an AHP mode: the box shows for every template, disabled and cleared where it has none
  const richUIOffered = $derived(!!project?.richUI?.[form.template]);
  // the commit identity is offered only for a template with a git workspace, and only when the link has git-identity
  const takesGit = $derived(!!templates?.find((t) => t.name === form.template)?.gitIdentity);
  const gitIdentityOff = $derived(featureOff(project, "git-identity"));
  const ahpOff = $derived(featureOff(project, "ahp-preview"));
  const gitError = $derived(takesGit && !gitIdentityOff ? gitIdentityError(form.gitName.trim(), form.gitEmail.trim()) : "");
  const gitDefaultsInvalid = $derived(startsGitIdentityEditing(initialGitIdentity(app.user)));
  function cancelGitEdit() {
    const git = initialGitIdentity(app.user);
    form.gitName = git.name;
    form.gitEmail = git.email;
    form.coAuthor = git.coAuthor;
    gitEditing = false;
  }

  // a suggestion follows the template; a name the user typed stays. Rich UI is pre-checked for a template that offers it.
  function pickTemplate() {
    form.richUI = richUIPrechecked(richUIOffered);
    if (form.name !== form.suggested) return;
    form.suggested = form.name = suggest(form.template);
  }
  function anotherName() {
    form.suggested = form.name = suggest(form.template);
  }

  // an agent's name is its container's and its branch's: lowercase letters, digits, - and _ (the suggested name shows the form). The
  // browser's own pattern check only says the format does not match, so the form says what is wrong as the name is typed.
  const namePattern = /^[a-z0-9][a-z0-9_-]*$/;
  const nameError = $derived.by(() => {
    const name = form.name.trim();
    if (!name || namePattern.test(name)) return "";
    if (!/^[a-z0-9]/.test(name)) return "Start with a lowercase letter or a digit.";
    return "Use only lowercase letters, digits, - and _.";
  });

  // The hub answers at once and runs the spawn as a task; the agent is in the project's list from then on, with the steps. It has no id,
  // so no page, until the spawn made it: then its page opens, with its terminal, if the user is still on the list.
  async function spawn(e: Event) {
    e.preventDefault();
    spawnError = "";
    if (nameError || (left && !reusing) || deleting) return;
    submitting = true;
    try {
      let available = templates;
      if (!available) {
        available = await api.templates(id).catch(() => null);
        if (available) templates = available;
      }
      const takesGit = !!available?.find((t) => t.name === form.template)?.gitIdentity;
      const gitName = form.gitName.trim(), gitEmail = form.gitEmail.trim();
      if (takesGit && !gitIdentityOff && gitIdentityError(gitName, gitEmail)) return;
      const unattended = form.unattended; // nobody opens the terminal of an agent that runs alone
      const richUI = form.richUI && richUIOffered;
      const git = takesGit && !gitIdentityOff ? { name: gitName, email: gitEmail, coAuthor: form.coAuthor } : undefined;
      const task = await api.spawn(id, form.template, form.name.trim(), form.task.trim(), unattended, richUI, git, reusing);
      followTask(id, task, (ended) => {
        const made = ended.agent.kind === "agent" ? ended.agent.id : undefined;
        if (ended.state !== "done" || !made || !onScreen(id, made)) return;
        navigate(href.agent(id, made, "overview"));
        if (autoOpensTerminal(unattended, richUI, workspace.phone)) openTerm(id, made);
      });
      // the form is done with: Back does not bring it again
      navigate(back, true);
    } catch (err) {
      spawnError = errorText(err);
    } finally {
      submitting = false;
    }
  }
</script>

{#if failure}
  <ErrorPage error={failure} />
{:else if project}
  <div class="page">
    <nav class="crumbs" aria-label="Breadcrumb"><a href={href.home()}>Projects</a> / <a href={href.project(id)}>{project.name}</a> / <a href={href.project(id)}>Agents</a>{#if chosen} / <a href={href.template(id, chosen)}>{chosen}</a>{/if}</nav>
    <div class="phead"><h1 class="h-page">Spawn agent</h1></div>

    {#if !project.canSpawn}
      <p class="muted">You cannot spawn agents in this project.</p>
    {:else}
      {#if !project.up}
        <div class="banner" data-tone="warn" role="status"><span class="tag">! Project down</span>
          <div class="body">The project's control or proxy sidecar is not running, so agents cannot be spawned. Run <code>egzo project up</code>.</div></div>
      {/if}
      <form class="spawn" onsubmit={spawn} data-testid="spawn-form">
        {#if project.templates.length === 0}
          <p class="muted" style="margin:0">The project has published no template. Run <code>egzo project up</code> on the project.</p>
        {:else}
          <div class="field"><label for="sp-template">Template</label>
            <select id="sp-template" class="select" bind:value={form.template} onchange={pickTemplate}>{#each project.templates as t}<option value={t}>{t}</option>{/each}</select></div>
          <div class="field"><label for="sp-name">Name</label>
            <span style="display:flex;gap:var(--space-2)">
              <input id="sp-name" class="input" style="flex:1" bind:value={form.name} required maxlength="63" autocapitalize="off" autocorrect="off" spellcheck="false" aria-invalid={nameError ? "true" : undefined} aria-describedby={nameError ? "sp-name-error" : undefined} />
              <button type="button" class="btn" data-icon-only aria-label="Another suggestion" title="Another suggestion" onclick={anotherName}><Icon name="refresh" /></button>
            </span>
            {#if nameError}<span class="field-error" id="sp-name-error" role="alert">{nameError}</span>{/if}
            {#if removedError}<span class="help" role="status" data-testid="removed-error">Cannot tell whether a removed agent left data under this name: {removedError}</span>{/if}</div>
          {#if left}
            <div class="left" role="status" data-testid="left-data">
              <strong>The following items are already using this agent name. Re-use them?</strong>
              <ul>{#each left.items as item}<li title={itemTitle(item)}>{itemText(item)}</li>{/each}</ul>
              {#if left.template}<div class="left-owner"><span class="muted">Template</span> <span class="tpl-link"><Icon name="bot" size="sm" />{left.template}</span></div>{/if}
              {#if left.creator}<div class="left-owner"><span class="muted">Owner</span> <Actor actor={left.creator} project={id} operator /></div>{/if}
              {#if left.task && !deleting}<span class="field-error">{left.task.error}</span>{/if}
              <div class="left-actions">
                <label class="check-row"><input type="checkbox" checked={reusing} disabled={deleting} onchange={(e) => (reuse = e.currentTarget.checked ? left.name : "")} data-testid="reuse" /><span class="check-title">Re-use</span></label>
                <button type="button" class="btn" data-variant="danger" data-size="sm" disabled={deleting} aria-busy={deleting} onclick={() => deleteData(id, [left], app.user?.id, () => void loadRemoved())}>{deleting ? "Deleting…" : "Delete them"}</button>
              </div>
            </div>
          {/if}
          <div class="field"><label for="sp-task">Initial task{#if !form.unattended}&nbsp;<span class="muted">(optional)</span>{/if}</label>
            <textarea id="sp-task" class="textarea" bind:value={form.task} required={form.unattended} maxlength="16000" rows="6" data-testid="task"></textarea></div>
          <label class="check-row"><input type="checkbox" bind:checked={form.richUI} disabled={!richUIOffered} data-testid="rich-ui" />
            <span><span class="check-title">Rich UI</span><span class="help">Control the agent without opening its terminal.</span>
              {#if ahpOff}<span class="help" data-testid="ahp-off">{ahpOff}</span>{:else if !richUIOffered}<span class="help">Agent Host Protocol is required for this feature. Currently unsupported for {templates?.find((t) => t.name === form.template)?.harness || "this template"}.</span>{/if}</span></label>
          <label class="check-row"><input type="checkbox" bind:checked={form.unattended} data-testid="unattended" />
            <span><span class="check-title">Unattended</span><span class="help">Instruct the agent that you will not watch the chat.</span></span></label>
          {#if takesGit}
            {#if gitIdentityOff}
              <div class="git-block" data-testid="git-identity">
                <div class="git-head"><h3 class="git-heading">Git author</h3></div>
                <div class="git-rows">
                  <label for="sp-git-author">Name:</label>
                  <input id="sp-git-author" class="input" bind:value={form.gitName} maxlength="100" disabled title={gitIdentityOff} data-testid="git-author" />
                  <label for="sp-git-email">Email:</label>
                  <input id="sp-git-email" class="input" type="email" bind:value={form.gitEmail} maxlength="254" disabled title={gitIdentityOff} data-testid="git-email" />
                </div>
                <label class="check-row"><input type="checkbox" bind:checked={form.coAuthor} disabled data-testid="co-author" />
                  <span>Accept agent's Co-Authored-By</span></label>
                <span class="help">{gitIdentityOff}</span>
              </div>
            {:else if gitEditing}
              <div class="git-block" data-testid="git-identity-edit">
                <div class="git-head">
                  <h3 class="git-heading">Git author</h3>
                  {#if !gitDefaultsInvalid}
                    <button type="button" class="btn" data-variant="link" data-testid="git-cancel" onclick={cancelGitEdit}>Cancel</button>
                  {/if}
                </div>
                <div class="git-rows">
                  <label for="sp-git-author">Name:</label>
                  <input id="sp-git-author" class="input" bind:value={form.gitName} maxlength="100" title="Commit identity, fixed at spawn" data-testid="git-author" aria-invalid={gitError ? "true" : undefined} aria-describedby={gitError ? "sp-git-error" : undefined} />
                  <label for="sp-git-email">Email:</label>
                  <input id="sp-git-email" class="input" type="email" bind:value={form.gitEmail} maxlength="254" data-testid="git-email" />
                </div>
                {#if gitError}<span class="field-error" id="sp-git-error" role="alert">{gitError}</span>{/if}
                <label class="check-row"><input type="checkbox" bind:checked={form.coAuthor} data-testid="co-author" />
                  <span>Accept agent's Co-Authored-By</span></label>
              </div>
            {:else}
              <div class="git-block" data-testid="git-identity-summary">
                <div class="git-head">
                  <h3 class="git-heading">Git author</h3>
                  <button type="button" class="btn" data-variant="link" data-testid="git-edit" onclick={() => (gitEditing = true)}>Edit</button>
                </div>
                <div class="git-value" data-testid="git-author" title="Commit identity, fixed at spawn">{form.gitName.trim() || form.gitEmail.trim() ? `${form.gitName.trim()} <${form.gitEmail.trim()}>` : "none"}</div>
                <div class="git-coauthor" class:git-off={!form.coAuthor} data-testid="co-author" title="Whether its instructions allow a Co-authored-by: trailer">{form.coAuthor ? "✓" : "✗"} Accept agent's Co-Authored-By</div>
              </div>
            {/if}
          {/if}
        {/if}
        {#if spawnError}<div class="field-error" role="alert">{spawnError}</div>{/if}
        <div class="actions">
          <a class="btn" href={back}>Cancel</a>
          <button class="btn" data-variant="primary" type="submit" disabled={!project.templates.length || !project.up || submitting || deleting || (!!left && !reusing)} aria-busy={submitting}>Spawn</button>
        </div>
      </form>
    {/if}
  </div>
{:else}
  <div class="page"><p class="muted">Loading…</p></div>
{/if}

<style>
  .spawn { display: grid; gap: var(--space-4); max-width: 560px; }
  .left { display: grid; gap: var(--space-2); padding: var(--space-3); border: 1px solid var(--status-warn); border-radius: var(--radius-2); font-size: var(--text-sm); }
  .left ul { margin: 0; padding-left: var(--space-4); }
  .left-owner, .left-actions { display: flex; align-items: center; gap: var(--space-3); }
  .actions { display: flex; justify-content: flex-end; gap: var(--space-2); padding-top: var(--space-3); border-top: 1px solid var(--border); }
  .git-block { display: grid; gap: var(--space-1); min-width: 0; }
  .git-head { display: flex; align-items: center; gap: var(--space-2); }
  .git-heading { margin: 0; font-size: var(--text-xs); font-weight: var(--weight-medium); color: var(--text-2); }
  .git-rows { display: grid; grid-template-columns: max-content minmax(0, 1fr); align-items: center; gap: var(--space-2) var(--space-3); }
  .git-rows > label { font-size: var(--text-xs); color: var(--text-2); }
  .git-value { font-size: var(--text-sm); overflow-wrap: anywhere; }
  .git-coauthor { font-size: var(--text-sm); }
  .git-coauthor.git-off { color: var(--text-3); }
</style>
