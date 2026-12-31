<script lang="ts">
  import Actor from "../components/Actor.svelte";
  import { app, seesLinks } from "../lib/app.svelte";
  import { ago, stamp } from "../lib/format";
  import { href, nav, navigate } from "../lib/router.svelte";
  import { inviteFailedText } from "../lib/signin";
  import { workspace } from "../lib/workspace.svelte";
  import Icon from "../components/Icon.svelte";
  import AboutLine from "../components/AboutLine.svelte";
  import ReleaseTag from "../components/ReleaseTag.svelte";
  import StatusDot from "../components/StatusDot.svelte";

  let text = $state("");
  let view = $state<"tiles" | "list">((() => { try { return localStorage.getItem("egzo.projectView") === "list" ? "list" : "tiles"; } catch { return "tiles"; } })());
  $effect(() => { try { localStorage.setItem("egzo.projectView", view); } catch { /* ignore */ } });
  // the tile is a link to the project: its denied mark, inside it, goes to the project's Network page instead
  function toNetwork(e: MouseEvent, id: string) {
    e.preventDefault();
    e.stopPropagation();
    navigate(href.project(id, "network"));
  }
  const openIn = (id: string) => workspace.terms.filter((t) => t.project === id).length;

  // the sign-in worked, and the invite it came with did not
  const inviteFailed = $derived(new URLSearchParams(nav.path.split("?")[1] ?? "").has("invite"));
  const ownerless = $derived(app.projects.filter((p) => p.ownerless));

  const rows = $derived(
    app.projects
      .filter((p) => (p.name + " " + p.host).toLowerCase().includes(text.trim().toLowerCase()))
      .map((p) => {
        const running = p.agents.filter((a) => a.running).length;
        return { p, running, stopped: p.agents.length - running };
      }),
  );
</script>

<div class="page">
  <div class="phead">
    <h1 class="h-page">Projects</h1><span class="muted">{app.projects.length}</span><span class="grow"></span>
    {#if app.projects.length}
      <div class="seg" role="group" aria-label="View">
        <button aria-pressed={view === "tiles"} onclick={() => (view = "tiles")} title="Tiles"><Icon name="grid" size="sm" /></button>
        <button aria-pressed={view === "list"} onclick={() => (view = "list")} title="List"><Icon name="list" size="sm" /></button>
      </div>
      <div class="search">
        <label class="sr-only" for="q">Filter projects</label><Icon name="search" />
        <input id="q" class="input" placeholder="Filter projects" bind:value={text} data-filter-input /><span class="kbd">/</span>
      </div>
    {/if}
  </div>

  {#if inviteFailed}<div class="banner" role="alert"><span class="tag">✕ Invite</span><div class="body">{inviteFailedText}</div></div>{/if}
  {#if ownerless.length}
    <div class="banner" data-tone="warn" role="status" data-testid="ownerless"><span class="tag">! No owner</span>
      <div class="body">{ownerless.map((p) => p.name).join(", ")} {ownerless.length === 1 ? "has" : "have"} nobody who can sign in as owner. Give {ownerless.length === 1 ? "it" : "them"} one on the Members tab, or revoke under <a href={href.links()}>Links</a>.</div></div>
  {/if}

  {#if app.projects.length === 0 && app.projectsLoaded}
    <div class="empty">
      <pre class="art" aria-hidden="true">┌──────────────┐
│  0 projects  │
└──────────────┘</pre>
      {#if seesLinks()}
        <h2>No projects</h2>
        <p>A project runs on your machine and links to this hub.</p>
        <p><a class="btn" data-variant="primary" href={href.newProject()}>Set up your first project</a></p>
        <p><a href={href.links()}>Link an existing project</a></p>
      {:else}
        <h2>Nothing here yet</h2>
        <p>You don't have a role on any project. Projects appear here when one of their owners invites you. Tell them your username: {#if app.user}<Actor actor={{ kind: "user", id: app.user.id, name: app.user.username }} />{/if}.</p>
      {/if}
    </div>
  {:else if rows.length === 0 && app.projects.length}
    <p class="muted">No project matches. <a href={href.home()}>Show all</a></p>
  {:else if rows.length && view === "tiles"}
    <div class="tiles" data-testid="projects">
      {#each rows as { p, running, stopped } (p.id)}
        {@const n = openIn(p.id)}
        <a class="tile" href={href.project(p.id)} data-project={p.name} aria-label="{p.name} on {p.host}">
          <header>
            <span class="ini" aria-hidden="true">{p.name.slice(0, 2)}</span>
            <span class="who"><b>{p.name}</b><small>{p.host}</small></span>
          </header>
          <div class="stats">
            <span class="muted">{p.templates.length} template{p.templates.length === 1 ? "" : "s"} ·</span>
            <span class="counts">{#if running}<span><StatusDot kind="running" />{running} running</span>{/if}{#if stopped}<span><StatusDot kind="stopped" />{stopped} stopped</span>{/if}{#if !p.agents.length}<span class="muted">no agents</span>{/if}</span>
            {#if p.offlineSince}<span class="pill" data-s="unreachable" data-testid="offline" title="offline since {stamp(p.offlineSince)}">offline {ago(p.offlineSince)}</span>{:else if !p.up}<span class="pill" data-s="warn" title="the project's sidecars are not running">down</span>{/if}
            {#if p.ownerless}<span class="pill" data-s="warn" title="nobody who can sign in owns it">no owner</span>{/if}
            {#if p.denied}<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions --><span class="pill" data-s="error" data-testid="denied" title="hosts the proxy refused its agents in the last hour: open its Network page" onclick={(e) => toNetwork(e, p.id)}>{p.denied} denied</span>{/if}
          </div>
          <div class="stats" data-testid="tile-release"><ReleaseTag release={p.release} refused={p.refused} /></div>
          <footer>
            <span>{#if p.role === "overseer"}operator{:else}{p.role}{/if}</span><span class="grow"></span>
            {#if n}<span title="open terminals"><Icon name="term" size="sm" /> {n} open</span>{/if}
          </footer>
        </a>
      {/each}
    </div>
  {:else if rows.length}
    <div class="table-wrap">
      <table class="table" data-testid="projects">
        <thead><tr><th>Project</th><th>Host</th><th>egzo</th><th>Templates</th><th>Agents</th><th>Your role</th></tr></thead>
        <tbody>
          {#each rows as { p, running, stopped } (p.id)}
            <tr data-row tabindex="-1" data-project={p.name}>
              <td><span class="mini-ini" aria-hidden="true">{p.name.slice(0, 2)}</span><a class="name" href={href.project(p.id)}>{p.name}</a>{#if p.offlineSince} <span class="pill" data-s="unreachable" data-testid="offline" title="offline since {stamp(p.offlineSince)}">offline {ago(p.offlineSince)}</span>{:else if !p.up} <span class="pill" data-s="warn" title="the project's sidecars are not running">down</span>{/if}{#if p.ownerless} <span class="pill" data-s="warn" title="nobody who can sign in owns it">no owner</span>{/if}{#if p.denied} <a class="pill" data-s="error" data-testid="denied" href={href.project(p.id, "network")} title="hosts the proxy refused its agents in the last hour">{p.denied} denied</a>{/if}</td>
              <td class="muted">{p.host}</td>
              <td class="muted"><ReleaseTag release={p.release} refused={p.refused} /></td>
              <td class="muted">{p.templates.join(", ") || "–"}</td>
              <td><span class="counts">{#if running}<span><StatusDot kind="running" />{running} running</span>{/if}{#if stopped}<span><StatusDot kind="stopped" />{stopped} stopped</span>{/if}{#if !p.agents.length}<span class="muted">no agents</span>{/if}</span></td>
              <td>{#if p.role === "overseer"}<span class="badge" title="You oversee it as an operator, with no role on it">operator</span>{:else}{p.role}{/if}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
  <AboutLine class="home-about" />
</div>
