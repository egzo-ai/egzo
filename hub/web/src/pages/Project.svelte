<script lang="ts">
  import { actorText } from "../lib/actors";
  import Actor from "../components/Actor.svelte";
  import { api } from "../lib/api";
  import Previews from "../components/Previews.svelte";
  import { app, errorText, refreshProjects, toast } from "../lib/app.svelte";
  import { operate } from "../lib/agentops";
  import { ask } from "../lib/confirm.svelte";
  import { ago, initials, stamp } from "../lib/format";
  import { agentStatus } from "../lib/agentstatus";
  import { attachIconOnly, autoOpensTerminal, chatFirst, richUIPrechecked } from "../lib/agententry";
  import { poll, type Poll } from "../lib/live";
  import { suggestName } from "../lib/names";
  import { templateGroups, templatesKey, type TemplateGroup } from "../lib/templategroups";
  import { href, navigate, type ProjectTab } from "../lib/router.svelte";
  import { followTask, onScreen } from "../lib/tasks";
  import type { Agent, AgentResources, AuditEntry, Invite, Members, Project, Services, Task, Template, TemplateServices } from "../lib/types";
  import { openTerm, roomMade, workspace } from "../lib/workspace.svelte";
  import AuditTable from "../components/AuditTable.svelte";
  import Icon from "../components/Icon.svelte";
  import MembersTable from "../components/MembersTable.svelte";
  import Modal from "../components/Modal.svelte";
  import NetworkView from "../components/NetworkView.svelte";
  import ServicesView from "../components/ServicesView.svelte";
  import Pill from "../components/Pill.svelte";
  import SpecView from "../components/SpecView.svelte";
  import ErrorPage from "./ErrorPage.svelte";
  import FilesView from "../components/FilesView.svelte";
  import GraphView from "../components/GraphView.svelte";
  import ReleaseTag from "../components/ReleaseTag.svelte";
  import { featureOff } from "../lib/features";
  import { gitIdentityError, initialGitIdentity, startsGitIdentityEditing, templateHasGit } from "../lib/gitident";
  import ResourceCells from "../components/ResourceCells.svelte";
  import JobsView from "../components/JobsView.svelte";
  import { resourcesEvery } from "../lib/resources";
  import When from "../components/When.svelte";
  import TemplateDetails from "../components/TemplateDetails.svelte";
  import StatusDot from "../components/StatusDot.svelte";

  let { id, tab, template }: { id: string; tab: ProjectTab; template?: string } = $props();

  let project = $state<Project | null>(null);
  const offline = $derived(!!project?.offlineSince);
  let failure = $state<unknown>(null);
  let spec = $state<string | null>(null);
  let audit = $state<AuditEntry[] | null>(null);
  let members = $state<Members | null>(null);
  let invites = $state<Invite[]>([]);
  let spawning = $state(false);
  let spawnForm = $state({ template: "", name: "", suggested: "", task: "", unattended: false, richUI: false,
    gitName: "", gitEmail: "", coAuthor: true });
  let gitEditing = $state(false);
  let spawnError = $state("");
  let templates = $state<Template[] | null>(null);
  let templatesError = $state("");
  let services = $state<Services | null>(null);
  let submitting = $state(false);

  async function loadProject() {
    try {
      project = await api.project(id);
      failure = null;
    } catch (e) {
      if (!project) failure = e;
      else throw e;
    }
  }
  $effect(() => poll(loadProject));
  const readsSpec = $derived(tab === "spec" && !!project && project.role !== "overseer");
  $effect(() => {
    if (readsSpec) void api.spec(id).then((t) => (spec = t)).catch((e) => toast(errorText(e), "error"));
  });
  // what each template gives an agent comes from the project's spec snapshot: read again when the project publishes other templates, or
  // `egzo project up` stores another snapshot (another harness or model, another allow list: the names stay, the spec hash changes)
  const templateKey = $derived(project && project.role !== "overseer" && !offline ? templatesKey(project.templates, project.specHash) : null);
  $effect(() => {
    if (templateKey === null) return;
    api.templates(id).then((t) => { templates = t; templatesError = ""; }).catch((e) => (templatesError = errorText(e)));
  });
  const readsAudit = $derived(tab === "audit" && !!project?.canAudit);
  // the services of each template's profile, with their state, and its model credential (docs/hub.md, "Services"): a sign-in changes on
  // its own, so it is read again while the page shows
  $effect(() => {
    if (templateKey === null || tab !== "agents") return;
    return poll(async () => { services = await api.services(id).catch(() => null); }, 15000);
  });
  const servicesOf = (template: string) => services?.templates.find((t) => t.name === template);
  async function loadAudit() {
    audit = await api.audit(id);
  }
  async function loadMembers() {
    [members, invites] = await Promise.all([api.members(id), project?.canManage ? api.projectInvites(id) : Promise.resolve([])]);
  }
  $effect(() => {
    if (readsAudit) return poll(loadAudit, 5000);
    if (tab === "members") return poll(loadMembers, 5000);
  });

  // an agent the project does not have (yet, or any more) is in the list while a task runs on it, and a spawn that failed until it is
  // dismissed: such an agent has a task and no state
  const agents = $derived(project?.agents ?? []);
  // the sections are in the left nav; the page only says which one it is
  const tabs = $derived.by(() => {
    const list: [ProjectTab, string, number | null][] = [["agents", "Agents", agents.length]];
    if (project?.role === "admin" || project?.role === "owner") list.push(["jobs", "Jobs", null]);
    if (project?.role !== "overseer") list.push(["graph", "Graph", null], ["files", "Files", null], ["network", "Network", null]);
    if (project?.canMembers) list.push(["members", "Members", null]);
    list.push(["advanced", "Advanced", null]);
    return list;
  });

  // the agents tab is by template: each published one, then the templates agents were made from that the project no longer has
  const groups = $derived(templateGroups(project?.templates ?? [], agents, templates));
  // a template's page: the one group it is
  const page = $derived(template === undefined ? null : groups.find((g) => g.name === template) ?? null);

  function suggest(template: string): string {
    return suggestName(template, agents.map((a) => a.name));
  }

  function openSpawn(chosen?: string) {
    const template = chosen ?? project?.templates[0] ?? "";
    const suggested = suggest(template);
    const git = initialGitIdentity(app.user);
    gitEditing = startsGitIdentityEditing(git);
    spawnForm = { template, name: suggested, suggested, task: "", unattended: false, richUI: richUIPrechecked(!!project?.richUI?.[template]), gitName: git.name, gitEmail: git.email, coAuthor: git.coAuthor };
    spawnError = "";
    spawning = true;
  }

  // the Rich UI needs the template's harness to have an AHP mode: the box shows for every template, disabled and cleared where it has none
  const richUIOffered = $derived(!!project?.richUI?.[spawnForm.template]);
  // the commit identity is offered only for a template with a git workspace, and only when the link has git-identity
  const spawnHasGit = $derived(templateHasGit(templates?.find((t) => t.name === spawnForm.template)));
  const gitIdentityOff = $derived(featureOff(project, "git-identity"));
  const gitError = $derived(spawnHasGit && !gitIdentityOff ? gitIdentityError(spawnForm.gitName.trim(), spawnForm.gitEmail.trim()) : "");
  const gitDefaultsInvalid = $derived(startsGitIdentityEditing(initialGitIdentity(app.user)));
  function cancelGitEdit() {
    const git = initialGitIdentity(app.user);
    spawnForm.gitName = git.name;
    spawnForm.gitEmail = git.email;
    spawnForm.coAuthor = git.coAuthor;
    gitEditing = false;
  }
  // what needs a feature the hub and the project's link do not both have is disabled, and says why
  const ahpOff = $derived(featureOff(project, "ahp-preview"));
  const previewsOff = $derived(featureOff(project, "previews"));
  // what the project turned off is its choice: the banner is for what an upgrade would bring
  const offToUpgrade = $derived((project?.featuresOff ?? []).filter((f) => f.side !== "project"));
  const filesOff = $derived(featureOff(project, "files"));
  // each agent's runtime, limits and usage (docs/hub.md, "Resources"): columns of their own, which a link without them does not have
  const showResources = $derived(!!project && !featureOff(project, "resources"));
  let resources = $state<Record<string, AgentResources>>({});
  const readsResources = $derived(tab === "agents" && showResources && !offline);
  let resourcesPoll: Poll | null = null; // not state: the effects below do not follow it
  $effect(() => {
    if (!readsResources) return;
    const p = (resourcesPoll = poll(async () => { resources = Object.fromEntries((await api.resources(id)).map((r) => [r.agent, r])); }, resourcesEvery));
    return () => { p(); resourcesPoll = null; };
  });
  // an agent that starts or stops is read again shortly after, not at the next minute: one read for a burst of them
  const runningKey = $derived((project?.agents ?? []).filter((a) => a.running).map((a) => a.name).join(" "));
  let lastRunning: string | null = null;
  $effect(() => {
    if (lastRunning !== null && runningKey !== lastRunning) resourcesPoll?.soon();
    lastRunning = runningKey;
  });

  // a suggestion follows the template; a name the user typed stays. Rich UI is pre-checked for a template that offers it.
  function pickTemplate() {
    spawnForm.richUI = richUIPrechecked(richUIOffered);
    if (spawnForm.name !== spawnForm.suggested) return;
    spawnForm.suggested = spawnForm.name = suggest(spawnForm.template);
  }

  // an agent's name is its container's and its branch's: lowercase letters, digits, - and _ (the suggested name shows the form). The
  // browser's own pattern check only says the format does not match, so the dialog says what is wrong as the name is typed.
  const namePattern = /^[a-z0-9][a-z0-9_-]*$/;
  const nameError = $derived.by(() => {
    const name = spawnForm.name.trim();
    if (!name || namePattern.test(name)) return "";
    if (!/^[a-z0-9]/.test(name)) return "Start with a lowercase letter or a digit.";
    return "Use only lowercase letters, digits, - and _.";
  });

  function anotherName() {
    spawnForm.suggested = spawnForm.name = suggest(spawnForm.template);
  }

  // The hub answers at once and runs the spawn as a task; the agent is in the project's list from then on, with the steps. It has no id,
  // so no page, until the spawn made it: then its page opens, with its terminal, if the user is still on the list.
  async function spawn(e: Event) {
    e.preventDefault();
    spawnError = "";
    if (nameError) return;
    submitting = true;
    try {
      let available = templates;
      if (!available) {
        available = await api.templates(id).catch(() => null);
        if (available) templates = available;
      }
      const gitTemplate = templateHasGit(available?.find((t) => t.name === spawnForm.template));
      const gitName = spawnForm.gitName.trim(), gitEmail = spawnForm.gitEmail.trim();
      const identityError = gitTemplate && !gitIdentityOff ? gitIdentityError(gitName, gitEmail) : "";
      if (identityError) return;
      const unattended = spawnForm.unattended; // nobody opens the terminal of an agent that runs alone
      const richUI = spawnForm.richUI && richUIOffered;
      const git = gitTemplate && !gitIdentityOff ? { name: gitName, email: gitEmail, coAuthor: spawnForm.coAuthor } : undefined;
      const task = await api.spawn(id, spawnForm.template, spawnForm.name.trim(), spawnForm.task.trim(), unattended, richUI, git);
      spawning = false;
      followTask(id, task, (ended) => {
        const made = ended.agent.kind === "agent" ? ended.agent.id : undefined;
        if (ended.state !== "done" || !made || !onScreen(id, made)) return;
        navigate(href.agent(id, made, "overview"));
        if (autoOpensTerminal(unattended, richUI, workspace.phone)) openTerm(id, made);
      });
      if (tab !== "agents") navigate(href.project(id, "agents"));
    } catch (err) {
      spawnError = errorText(err);
    } finally {
      submitting = false;
    }
  }

  async function dismiss(task: Task) {
    try {
      await api.dismissTask(id, task.id);
      await loadProject();
    } catch (err) {
      toast(errorText(err), "error");
    }
  }

  async function act(agent: string, verb: "start" | "stop" | "rm") {
    if (await operate(id, agent, verb)) await loadProject();
  }

  async function unlink() {
    if (!project) return;
    const ok = await ask({
      title: `Unlink ${project.name}?`,
      lines: ["The hub forgets it, with everyone's role on it. A new link code brings it back as a new project.", `It keeps running on ${project.host || "its machine"}: only egzo project down, there, stops it.`],
      confirm: "Unlink", typed: project.name,
    });
    if (!ok) return;
    try {
      await api.unlinkProject(id);
      toast(`Unlinked ${project.name}`);
      await refreshProjects();
      navigate(href.home());
    } catch (e) {
      toast(errorText(e), "error");
    }
  }

  function attach(agent: string) {
    roomMade(openTerm(id, agent));
  }
</script>

{#snippet agentCols()}
  <colgroup><col class="c-agent" /><col class="c-activity" />{#if showResources}<col class="c-mem" /><col class="c-cpu" />{/if}<col class="c-by" /><col class="c-actions" /></colgroup>
{/snippet}

{#snippet namePills(a: Agent)}<StatusDot kind={agentStatus(a).kind} title={agentStatus(a).label} />{#if a.id}<a class="name" href={href.agent(id, a.id)}>{a.name}</a>{:else}<span class="name">{a.name}</span>{/if}{#if a.stale} <span class="pill" data-s="warn" title="its template changed in a way the running container cannot follow (an egress change only reloads the proxy): remove it and spawn again">stale</span>{/if}{#if a.imageRelease && project?.release && a.imageRelease !== project?.release} <span class="pill" data-testid="image-release" title="its image was built by egzo {a.imageRelease} and the project runs egzo {project?.release}: a new spawn of a newer image brings it level">image {a.imageRelease}</span>{/if}{#if a.denied} <a class="pill" data-s="error" data-testid="denied" href={href.agent(id, a.id, "network")} title="hosts the proxy refused this agent in the last hour">{a.denied} denied</a>{/if}{/snippet}

{#snippet activity(a: Agent)}
  {@const st = agentStatus(a)}
  {#if a.state !== "" || a.task}<Pill kind={st.kind} label={st.label} title={st.title} testid={a.task ? "task" : undefined} />{/if}
{/snippet}

{#snippet statusLine(a: Agent)}
  {@const busy = a.task?.state === "running"}
                    {#if a.task && busy}<span class="muted" data-testid="task-step">{a.task.step || "…"} · {actorText(a.task.creator)}</span>
                    {:else if a.task}<span class="status" style:color="var(--status-error)" data-testid="task-error">{a.task.error}</span>
                    {:else}<span class="status line" style:color={a.waiting ? "var(--status-waiting)" : undefined} title={a.status || undefined}>{a.status}</span>{/if}
{/snippet}

{#snippet actions(a: Agent)}
  {@const open = workspace.terms.some((t) => t.project === id && t.agent === a.id)}
  {@const busy = a.task?.state === "running"}
  {@const made = a.state !== ""}
  {@const chat = made && chatFirst(a)}
  {@const attachIcon = attachIconOnly(chat, workspace.phone)}
                    <span class="row-actions">
                      {#if a.task?.canDismiss}<button class="btn" data-size="sm" data-icon-only aria-label="Dismiss the failure on {a.name}" title="Dismiss" onclick={() => dismiss(a.task!)}><Icon name="x" size="sm" /></button>{/if}
                      {#if chat}<a class="btn" data-size="sm" href={href.agent(id, a.id, "chat")} aria-label="Chat {a.name}">Chat</a>{/if}
                      {#if made && a.canOperate && !offline}
                        <button class="btn" data-size="sm" data-icon-only={attachIcon ? "" : undefined} aria-label="{open ? 'Open terminal of' : 'Attach'} {a.name}" title={attachIcon ? (open ? "Go to terminal" : "Attach terminal") : undefined} disabled={!a.running || busy} onclick={() => attach(a.id)}><Icon name="attach" size="sm" />{#if !attachIcon}{open ? "Open terminal" : "Attach"}{/if}</button>
                        {#if a.running}<button class="btn" data-size="sm" data-icon-only aria-label="Stop {a.name}" title="Stop" disabled={busy} onclick={() => act(a.id, "stop")}><Icon name="stop" size="sm" /></button>
                        {:else}<button class="btn" data-size="sm" data-icon-only aria-label="Start {a.name}" title="Start" disabled={busy} onclick={() => act(a.id, "start")}><Icon name="play" size="sm" /></button>{/if}
                        <button class="btn" data-variant="danger" data-size="sm" data-icon-only aria-label="Remove {a.name}" title="Remove" disabled={busy} onclick={() => act(a.id, "rm")}><Icon name="trash" size="sm" /></button>
                      {/if}
                    </span>
{/snippet}

{#snippet row(a: Agent)}
  {@const open = workspace.terms.some((t) => t.project === id && t.agent === a.id)}
  {@const busy = a.task?.state === "running"}
  {@const made = a.state !== ""}
                <tr data-agent={a.name} aria-selected={open} aria-busy={busy}>
                  <td class="c-name">{@render namePills(a)}</td>
                  <td class="c-act"><div class="act">{@render activity(a)}{@render statusLine(a)}</div></td>
                  {#if showResources}<ResourceCells r={made ? resources[a.id] : undefined} />{/if}
                  <td class="c-owner" data-testid="owner"><Actor actor={a.creator} project={id} /></td>
                  <td class="actions">{@render actions(a)}</td>
                </tr>
{/snippet}

<!-- a phone: each agent is a card of three lines, not a row of a table too wide for the screen -->
{#snippet card(a: Agent)}
  {@const open = workspace.terms.some((t) => t.project === id && t.agent === a.id)}
  {@const busy = a.task?.state === "running"}
  {@const made = a.state !== ""}
                <li class="agent-card" data-agent={a.name} aria-current={open ? "true" : undefined} aria-busy={busy}>
                  <div class="l1"><span class="nm">{@render namePills(a)}</span>{@render actions(a)}</div>
                  <div class="l2">{@render activity(a)}<span class="st">{@render statusLine(a)}</span><span class="c-owner" data-testid="owner"><Actor actor={a.creator} project={id} /></span></div>
                  {#if showResources && made && resources[a.id]}<div class="l3"><ResourceCells r={resources[a.id]} tag="span" /></div>{/if}
                </li>
{/snippet}

{#snippet templateLine(d: Template)}
  <span title="harness">{d.harness}</span>
  {#if d.model}<span title="model">{d.model}</span>{/if}
  <span title="egress profile">{d.egress.profile}</span>
  {#if d.permissions && d.permissions !== "bypass"}<span title="permissions: default in the project file">approval prompts on</span>{/if}
{/snippet}

{#snippet signInWarning(ts: TemplateServices)}
  <a class="pill" data-s={ts.signIn === "ended" ? "error" : "warn"} data-testid="signin-warning" href={href.project(id, "services")}
    title="{ts.model.join(', ')}: {ts.signIn === 'ended' ? 'the sign-in ended' : 'nobody signed in'}. The first agent to sign in signs in for every agent of the project.">new agents will ask to sign in</a>
{/snippet}

{#snippet agentList(g: TemplateGroup, none = "none made from it yet")}
  {#if g.agents.length}
    {#if workspace.phone}
    <ul class="agent-cards" data-testid="agents">{#each g.agents as a (a.id || "spawn:" + a.name)}{@render card(a)}{/each}</ul>
    {:else}
    <div class="table-wrap">
      <table class="table agentcols" data-testid="agents" data-resources={showResources ? "" : undefined}>
        {@render agentCols()}
        <thead><tr><th>Agent</th><th>Activity</th>{#if showResources}<th>Memory</th><th>CPU</th>{/if}<th>Owner</th><th><span class="sr-only">Actions</span></th></tr></thead>
        <tbody>{#each g.agents as a (a.id || "spawn:" + a.name)}{@render row(a)}{/each}</tbody>
      </table>
    </div>
    {/if}
    {#each g.agents.filter((a) => a.previews?.length) as a (a.id)}
      <h3 class="h-section">Previews of {a.name}</h3>
      <Previews agent={a.name} previews={a.previews} heading={false} off={previewsOff} />
    {/each}
  {:else}
    <p class="muted tg-none">{none}</p>
  {/if}
{/snippet}

{#if failure}
  <ErrorPage error={failure} />
{:else if project}
  <div class="page">
    <nav class="crumbs" aria-label="Breadcrumb"><a href={href.home()}>Projects</a> / <a href={href.project(id)}>{project.name}</a>{#if template !== undefined} / <a href={href.project(id)}>Agent templates</a>{:else} <span class="muted">on <span data-testid="host">{project.host}</span> · <ReleaseTag release={project.release} refused={project.refused} /></span>{/if}</nav>
    <div class="phead">
      <!-- the menu says Agents, for room; the page is the templates, each with its agents -->
      <h1 class="h-page">{#if tab === "agents" && template === undefined}Agent templates{:else if template !== undefined}<span class="tpl-h"><Icon name="bot" />{template}</span>{#if page && !page.published} <span class="pill" data-s="warn" title="the project no longer publishes this template: its agents run on what it was">retired</span>{/if}{:else}{tabs.find(([t]) => t === (tab === "spec" || tab === "audit" ? "advanced" : tab === "services" ? "network" : tab))?.[1] ?? project.name}{/if}</h1>
      {#if project.ownerless}<span class="pill" data-s="warn" title="nobody who can sign in owns it">no owner</span>{/if}
      <span class="grow"></span>
      {#if project.canSpawn && tab === "agents" && (!page || page.published)}<button class="btn" data-variant="primary" onclick={() => openSpawn(page?.name)} disabled={!project.up}>{page ? `Spawn ${page.name}` : "Spawn agent"}</button>{/if}
    </div>

    {#if project.refused}
      <div class="banner" data-tone="error" role="alert" data-testid="refused-banner"><span class="tag">✕ Incompatible egzo</span>
        <div class="body">{project.refused.by === "link" ? "The project's link refused this hub" : "This hub refused the project's link"} <When at={project.refused.at} />: {project.refused.reason}. The project runs egzo {project.release || "of an unknown version"} and this hub {app.account.version || "dev"}; the link tries again every minute.</div></div>
    {/if}
    {#if offToUpgrade.length && !project.offlineSince}
      <div class="banner" data-tone="warn" role="status" data-testid="features-off"><span class="tag">! Features off</span>
        <div class="body">{#each offToUpgrade as f, i}{i ? "; " : ""}<strong>{f.feature}</strong>: {f.reason}{/each}. The rest works.</div></div>
    {/if}
    {#if project.offlineSince}
      <div class="banner" data-tone="unreachable" role="status" data-testid="offline"><span class="tag">⌁ Offline since <span title={stamp(project.offlineSince)}>{ago(project.offlineSince)}</span></span>
        <div class="body">The project's link is not connected, so this is what the hub last heard. Nothing can be done on it from here until <code>egzo project up</code> runs on {project.host || "its machine"}.</div></div>
    {/if}

    {#if tab === "agents" && (project.feed.state === "unavailable" || project.feed.state === "stale") && agents.some((a) => a.running)}
      <div class="banner" data-tone="info" role="status" data-testid="feed-banner" title={project.feed.message}><span class="tag">? Agent status unavailable</span>
        <div class="body">The hub can't see what the agents are doing right now, so the running ones just show as "running".</div></div>
    {/if}

    {#if !project.up && !project.offlineSince}
      <div class="banner" data-tone="warn" role="alert"><span class="tag">! Sidecars down</span>
        <div class="body">The project's control or proxy sidecar is not running, so agents cannot be spawned. Run <code>egzo project up</code>.</div></div>
    {/if}


    {#if tab === "agents" && template !== undefined}
      {#if page}
        {@const ts = page.published ? servicesOf(page.name) : undefined}
        <div class="tpage" data-testid="template-page" data-template={page.name}>
          {#if ts?.signIn}{@render signInWarning(ts)}{/if}
          {#if page.detail}<TemplateDetails project={id} detail={page.detail} release={project.release} services={ts} catalog={services?.services ?? []} signInError={services?.signInError ?? ""} />
          {:else if templatesError}<p class="muted" style="margin:0">What the template gives an agent cannot be read: {templatesError}</p>
          {:else if page.published && project.role !== "overseer" && !offline}<p class="muted" style="margin:0">Reading the template…</p>
          {:else}<p class="muted" style="margin:0">What this template gave its agents is not known any more.</p>{/if}
          <section class="tsec" aria-labelledby="t-agents">
            <h2 class="h-section" id="t-agents">Agents</h2>
            {@render agentList(page, "none")}
          </section>
        </div>
      {:else}
        <div class="empty"><h2>No such template</h2><p>The project publishes no template named “{template}”, and no agent was made from one. <a href={href.project(id)}>See the agents</a>.</p></div>
      {/if}
    {:else if tab === "agents"}
      {#if groups.length}
        {#if templatesError}<p class="muted" style="margin:0">What the templates give an agent cannot be read: {templatesError}</p>{/if}
        <div class="tgroups">
          {#each groups as g (g.name)}
            {@const d = g.detail}
            <section class="tgroup" data-testid="template" data-template={g.name} data-retired={!g.published ? "" : undefined} aria-label={g.name ? `Template ${g.name}` : "No template"}>
              <header class="tg-head">
                <span class="tg-ini" aria-hidden="true" title="a template"><Icon name="bot" /></span>
                <div class="tg-title">
                  <h2>{g.name || "No template"}{#if !g.published && g.name} <span class="pill" data-s="warn" title="the project no longer publishes this template: its agents run on what it was">retired</span>{/if}</h2>
                  {#if d}
                    <div class="tg-sub" data-testid="template-line">{@render templateLine(d)}</div>
                  {:else if g.published && !templates && !templatesError && project.role !== "overseer" && !offline}
                    <div class="tg-sub muted">Reading the template…</div>
                  {/if}
                </div>
                {#if g.published && servicesOf(g.name)?.signIn}{@render signInWarning(servicesOf(g.name)!)}{/if}
                {#if g.name}<a class="btn" data-variant="quiet" data-size="sm" href={href.template(id, g.name)} aria-label="Template details of {g.name}" title="Template details: what {g.name} gives an agent"><Icon name="gear" size="sm" /><span class="hide-sm">Template details</span></a>{/if}
              </header>
              {@render agentList(g)}
            </section>
          {/each}
        </div>
      {:else}
        <div class="empty"><h2>No agent yet</h2><p>An agent is made from one of the project's templates. The project has published no template: run <code>egzo project up</code> on the project.</p></div>
      {/if}
    {:else if tab === "jobs"}
      <JobsView project={id} />
    {:else if tab === "graph"}
      <GraphView project={id} {templates} />
    {:else if tab === "files"}
      {#if filesOff}<div class="empty" data-testid="files-off"><h2>Files are off</h2><p>{filesOff}</p></div>{:else}<FilesView project={id} />{/if}
    {:else if tab === "network" || tab === "services"}
      <div class="tabs" role="tablist" aria-label="Network sections">
        <a class="tab" role="tab" href={href.project(id, "network")} aria-selected={tab === "network"}>Traffic</a>
        <a class="tab" role="tab" href={href.project(id, "services")} aria-selected={tab === "services"}>Services</a>
      </div>
      {#if tab === "services"}<ServicesView project={id} />{:else}<NetworkView project={id} />{/if}
    {:else if tab === "advanced" || tab === "spec" || tab === "audit"}
      <!-- what is rarely needed: the project's health, the spec it runs under, and who did what on it -->
      {#if project.role !== "overseer" || project.canAudit}
        <div class="tabs" role="tablist" aria-label="Advanced sections">
          <a class="tab" role="tab" href={href.project(id, "advanced")} aria-selected={tab === "advanced"}>Health</a>
          {#if project.role !== "overseer"}<a class="tab" role="tab" href={href.project(id, "spec")} aria-selected={tab === "spec"}>Spec</a>{/if}
          {#if project.canAudit}<a class="tab" role="tab" href={href.project(id, "audit")} aria-selected={tab === "audit"}>Audit log</a>{/if}
        </div>
      {/if}
      {#if tab === "audit"}
        {#if !project.canAudit}<p class="muted">The audit log takes the admin role on the project.</p>
        {:else if audit}<AuditTable entries={audit} project={id} />{:else}<p class="muted">Loading…</p>{/if}
      {:else if tab === "spec"}
        {#if project.role === "overseer"}<p class="muted">The spec takes a role on the project.</p>
        {:else if spec === null}<p class="muted">Loading…</p>{:else}<p class="muted" style="margin:0">The project file as the project last applied it, with references to secrets, never their values.</p><SpecView text={spec} />{/if}
      {:else}
      <section class="panel" aria-labelledby="health" data-testid="health">
        <header><h2 class="h-section" id="health">Health</h2></header>
        <div class="table-wrap" style="border:0;border-radius:0">
          <table class="table">
            <thead><tr><th>Part</th><th>State</th><th>Details</th></tr></thead>
            <tbody>
              <tr>
                <td>Link to this hub</td>
                <td>{#if project.offlineSince}<Pill kind="unreachable" label="offline" />{:else}<Pill kind="running" label="connected" />{/if}</td>
                <td class="muted wrap">{#if project.offlineSince}Not connected since <When at={project.offlineSince} />. What the hub shows of the project may be out of date.{:else}The project is connected to the hub.{/if}</td>
              </tr>
              <tr data-testid="release-row">
                <td>egzo on the project</td>
                <td>{#if project.refused}<Pill kind="error" label="refused" />{:else if !project.offlineSince}<Pill kind="running" label="compatible" />{:else}<span class="muted">–</span>{/if}</td>
                <td class="muted wrap"><ReleaseTag release={project.release} />{#if project.refused} · {project.refused.reason}{/if}</td>
              </tr>
              <tr>
                <td>Agent status</td>
                <td>{#if project.feed.state === "live"}<Pill kind="running" label="up to date" />{:else if project.feed.state === "connecting"}<Pill kind="starting" label="connecting" />{:else}<Pill kind="warn" label="unavailable" />{/if}</td>
                <td class="muted wrap">{#if project.feed.state === "live"}The hub knows what each agent is doing.{:else}{project.feed.message || "The hub can't see what the agents are doing right now."}{/if}</td>
              </tr>
              {#each project.services as svc (svc.name)}
                <tr data-testid="service" data-service={svc.name}>
                  <td>{svc.name} <span class="muted">{({ control: "· agent status and messages", proxy: "· what the agents may reach" } as Record<string, string>)[svc.name] ?? "· service"}</span></td>
                  <td><Pill kind={svc.state === "running" ? "running" : "stopped"} label={svc.state} /></td>
                  <td class="muted wrap">{svc.health ? `health check: ${svc.health}` : "–"}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
        {#if !project.up && !project.offlineSince}<p class="muted" style="margin:var(--space-2) var(--space-3)">A part is down: run <code>egzo project up</code> on {project.host || "the project's machine"} to start it again.</p>{/if}
      </section>
      {#if project.canUnlink}
        <section class="panel" aria-labelledby="unlink">
          <header><h2 class="h-section" id="unlink">Unlink this project</h2></header>
          <div class="pad" style="display:grid;gap:var(--space-3)">
            <p class="muted" style="margin:0">Removes the project from this hub: nobody can reach it from here any more, and its open terminals close. The project itself keeps running on {project.host || "its machine"}; to stop it, run <code>egzo project down</code> there.</p>
            <div class="btn-group"><button class="btn" data-variant="danger" onclick={unlink}>Unlink {project.name}</button></div>
          </div>
        </section>
      {/if}
      {/if}
    {:else if tab === "members"}
      {#if members}<MembersTable {project} data={members} invites={invites} reload={loadMembers} />{:else}<p class="muted">Loading…</p>{/if}
    {/if}
  </div>

  {#if spawning}
    <Modal title="Spawn an agent" onclose={() => (spawning = false)}>
      <form id="spawn-form" onsubmit={spawn} style="display:grid;gap:var(--space-3)">
        {#if project.templates.length === 0}
          <p class="muted" style="margin:0">The project has published no template. Run <code>egzo project up</code> on the project.</p>
        {:else}
          <div class="field"><label for="sp-template">Template</label>
            <select id="sp-template" class="select" bind:value={spawnForm.template} onchange={pickTemplate}>{#each project.templates as t}<option value={t}>{t}</option>{/each}</select></div>
          <div class="field"><label for="sp-name">Name</label>
            <span style="display:flex;gap:var(--space-2)">
              <input id="sp-name" class="input" style="flex:1" bind:value={spawnForm.name} required maxlength="63" aria-invalid={nameError ? "true" : undefined} aria-describedby={nameError ? "sp-name-error" : undefined} />
              <button type="button" class="btn" data-icon-only aria-label="Another suggestion" title="Another suggestion" onclick={anotherName}><Icon name="refresh" /></button>
            </span>
            {#if nameError}<span class="field-error" id="sp-name-error" role="alert">{nameError}</span>{/if}</div>
          <div class="field"><label for="sp-task">Initial task{#if !spawnForm.unattended}&nbsp;<span class="muted">(optional)</span>{/if}</label>
            <textarea id="sp-task" class="textarea" bind:value={spawnForm.task} required={spawnForm.unattended} maxlength="16000" rows="3" data-testid="task"></textarea></div>
          <label class="check-row"><input type="checkbox" bind:checked={spawnForm.richUI} disabled={!richUIOffered} data-testid="rich-ui" />
            <span><span class="check-title">Rich UI</span><span class="help">Control the agent without opening its terminal.</span>
              {#if ahpOff}<span class="help" data-testid="ahp-off">{ahpOff}</span>{:else if !richUIOffered}<span class="help">Agent Host Protocol is required for this feature. Currently unsupported for {templates?.find((t) => t.name === spawnForm.template)?.harness || "this template"}.</span>{/if}</span></label>
          <label class="check-row"><input type="checkbox" bind:checked={spawnForm.unattended} data-testid="unattended" />
            <span><span class="check-title">Unattended</span><span class="help">Instruct the agent that you will not watch the chat.</span></span></label>
          {#if spawnHasGit}
            {#if gitIdentityOff}
              <div class="git-block" data-testid="git-identity">
                <div class="git-head"><h3 class="git-heading">Git author</h3></div>
                <div class="git-rows">
                  <label for="sp-git-author">Name:</label>
                  <input id="sp-git-author" class="input" bind:value={spawnForm.gitName} maxlength="100" disabled title={gitIdentityOff} data-testid="git-author" />
                  <label for="sp-git-email">Email:</label>
                  <input id="sp-git-email" class="input" type="email" bind:value={spawnForm.gitEmail} maxlength="254" disabled title={gitIdentityOff} data-testid="git-email" />
                </div>
                <label class="check-row"><input type="checkbox" bind:checked={spawnForm.coAuthor} disabled data-testid="co-author" />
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
                  <input id="sp-git-author" class="input" bind:value={spawnForm.gitName} maxlength="100" title="Commit identity, fixed at spawn" data-testid="git-author" aria-invalid={gitError ? "true" : undefined} aria-describedby={gitError ? "sp-git-error" : undefined} />
                  <label for="sp-git-email">Email:</label>
                  <input id="sp-git-email" class="input" type="email" bind:value={spawnForm.gitEmail} maxlength="254" data-testid="git-email" />
                </div>
                {#if gitError}<span class="field-error" id="sp-git-error" role="alert">{gitError}</span>{/if}
                <label class="check-row"><input type="checkbox" bind:checked={spawnForm.coAuthor} data-testid="co-author" />
                  <span>Accept agent's Co-Authored-By</span></label>
              </div>
            {:else}
              <div class="git-block" data-testid="git-identity-summary">
                <div class="git-head">
                  <h3 class="git-heading">Git author</h3>
                  <button type="button" class="btn" data-variant="link" data-testid="git-edit" onclick={() => (gitEditing = true)}>Edit</button>
                </div>
                <div class="git-value" data-testid="git-author" title="Commit identity, fixed at spawn">{spawnForm.gitName.trim() || spawnForm.gitEmail.trim() ? `${spawnForm.gitName.trim()} <${spawnForm.gitEmail.trim()}>` : "none"}</div>
                <div class="git-coauthor" class:git-off={!spawnForm.coAuthor} data-testid="co-author" title="Whether its instructions allow a Co-authored-by: trailer">{spawnForm.coAuthor ? "✓" : "✗"} Accept agent's Co-Authored-By</div>
              </div>
            {/if}
          {/if}
        {/if}
        {#if spawnError}<div class="field-error" role="alert">{spawnError}</div>{/if}
      </form>
      {#snippet footer()}
        <button class="btn" onclick={() => (spawning = false)}>Cancel</button>
        <button class="btn" data-variant="primary" type="submit" form="spawn-form" disabled={!project?.templates.length || submitting} aria-busy={submitting}>Spawn</button>
      {/snippet}
    </Modal>
  {/if}
{:else}
  <div class="page"><p class="muted">Loading…</p></div>
{/if}

<style>
  .git-block { display: grid; gap: var(--space-1); min-width: 0; }
  .git-head { display: flex; align-items: center; gap: var(--space-2); }
  .git-heading { margin: 0; font-size: var(--text-xs); font-weight: var(--weight-medium); color: var(--text-2); }
  .git-rows { display: grid; grid-template-columns: max-content minmax(0, 1fr); align-items: center; gap: var(--space-2) var(--space-3); }
  .git-rows > label { font-size: var(--text-xs); color: var(--text-2); }
  .git-value { font-size: var(--text-sm); overflow-wrap: anywhere; }
  .git-coauthor { font-size: var(--text-sm); }
  .git-coauthor.git-off { color: var(--text-3); }
</style>
