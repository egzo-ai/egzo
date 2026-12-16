<script lang="ts">
  import { onMount } from "svelte";
  import sprite from "./lib/icons.svg?raw";
  import { app, boot, projectName, signOut } from "./lib/app.svelte";
  import { hasDraft } from "./lib/drafts";
  import { keys, startKeyboard } from "./lib/keyboard.svelte";
  import { nav, navigate, startRouter } from "./lib/router.svelte";
  import { reset, restore, showPage, termById, workspace } from "./lib/workspace.svelte";
  import { startKeyboardViewport } from "./lib/viewport";
  import HubBar from "./components/HubBar.svelte";
  import ConfirmHost from "./components/ConfirmHost.svelte";
  import KeyRef from "./components/KeyRef.svelte";
  import LeaderHud from "./components/LeaderHud.svelte";
  import Mbar from "./components/Mbar.svelte";
  import Palette from "./components/Palette.svelte";
  import Sidebar from "./components/Sidebar.svelte";
  import TermView from "./components/TermView.svelte";
  import Toasts from "./components/Toasts.svelte";
  import AgentDetails from "./components/AgentDetails.svelte";
  import AgentPage from "./pages/AgentPage.svelte";
  import JobPage from "./pages/JobPage.svelte";
  import ErrorPage from "./pages/ErrorPage.svelte";
  import Home from "./pages/Home.svelte";
  import Inbox from "./pages/Inbox.svelte";
  import Invite from "./pages/Invite.svelte";
  import ChatLink from "./pages/ChatLink.svelte";
  import Project from "./pages/Project.svelte";
  import Settings from "./pages/Settings.svelte";
  import SignIn from "./pages/SignIn.svelte";

  onMount(() => {
    startRouter();
    const stopKeys = startKeyboard();
    const stopViewport = startKeyboardViewport();
    // anything that navigates shows the page; the terminals stay open and mounted
    const onNavigate = () => { workspace.navOpen = false; showPage(); };
    window.addEventListener("egzo:navigate", onNavigate);
    // a full-page navigation or reload loses any unsent draft kept in memory: let the browser ask first
    const guard = (e: BeforeUnloadEvent) => {
      if (!hasDraft()) return;
      e.preventDefault();
      e.returnValue = "";
    };
    window.addEventListener("beforeunload", guard);
    void boot().then(() => {
      if (app.user) restore();
    });
    return () => {
      stopKeys();
      stopViewport();
      window.removeEventListener("egzo:navigate", onNavigate);
      window.removeEventListener("beforeunload", guard);
    };
  });

  // a signed-in person who lands on the sign-in screen goes where they were going
  $effect(() => {
    if (app.ready && app.user && nav.route.name === "login") {
      const next = new URLSearchParams(nav.path.split("?")[1] ?? "").get("next") ?? "/";
      navigate(next.startsWith("/") && !next.startsWith("//") ? next : "/", true);
      restore();
    }
  });

  $effect(() => {
    const r = nav.route;
    document.title =
      (r.name === "project" ? projectName(r.project) + " · " : r.name === "agent" ? r.agent + " · " : r.name === "job" ? "Job approval · " : r.name === "settings" ? ({ users: "Users", links: "Links", invites: "Invites", audit: "Audit log", account: "Account" })[r.tab] + " · settings · " : r.name === "inbox" ? "Inbox · " : r.name === "login" ? "Sign in · " : r.name === "invite" ? "Invite · " : r.name === "chat-link" ? "Link a chat account · " : "") + "egzo hub";
  });

  // the project the left nav is dedicated to; hub pages (projects, settings) have none and no left nav
  $effect(() => {
    const r = nav.route;
    workspace.scope = termById(workspace.active)?.project ?? (r.name === "project" || r.name === "agent" || r.name === "job" ? r.project : null);
  });

  // the agent's details are a column of the app, beside the page, where there is room for one; a drawer over it where there is not
  const panelOpen = $derived(nav.route.name === "agent" && workspace.panel && workspace.active === null);

  const routeKey = $derived.by(() => {
    const r = nav.route;
    return r.name === "project" ? `p:${r.project}` : r.name === "agent" ? `a:${r.project}/${r.agent}` : r.name === "job" ? `j:${r.project}/${r.job}` : r.name;
  });

  async function leave() {
    await signOut();
    reset();
    try {
      sessionStorage.removeItem("egzo.terminals");
    } catch {
      /* ignore */
    }
  }
</script>

<div style="display:none" aria-hidden="true">{@html sprite}</div>

{#if nav.route.name === "login"}
  <SignIn />
{:else if nav.route.name === "invite"}
  {#if app.ready}<Invite />{/if}
{:else if nav.route.name === "chat-link"}
  {#if app.ready}<ChatLink />{/if}
{:else if app.ready && app.user}
  <div class="app" data-hub={workspace.scope === null ? "" : undefined} data-fullscreen={workspace.fullscreen && workspace.active ? "" : undefined}
       data-nav-open={workspace.navOpen ? "" : undefined} data-details={panelOpen ? "" : undefined}>
    {#if workspace.scope !== null}<Sidebar onsignout={leave} />{/if}
    <main class="stage">
      {#if workspace.scope === null}<HubBar onsignout={leave} />{:else}<Mbar />{/if}
      <div class="viewport">
        <div class="hubview" hidden={workspace.active !== null}>
          {#if app.offline}
            <div class="page" style="padding-bottom:0"><div class="banner" role="alert"><span class="tag">✕ Offline</span><div class="body">The hub cannot be reached. This page updates when it answers again.</div></div></div>
          {/if}
          {#key routeKey}
            {@const r = nav.route}
            {#if r.name === "home"}<Home />
            {:else if r.name === "inbox"}<Inbox archived={r.archived} />
            {:else if r.name === "settings"}<Settings tab={r.tab} />
            {:else if r.name === "project"}<Project id={r.project} tab={r.tab} />
            {:else if r.name === "agent"}<AgentPage project={r.project} agent={r.agent} tab={r.tab} />
            {:else if r.name === "job"}<JobPage project={r.project} job={r.job} />
            {:else}<ErrorPage error={new Error("There is no such page.")} />{/if}
          {/key}
        </div>
        <TermView hidden={workspace.active === null} />
      </div>
    </main>
    {#if panelOpen}
      {@const r = nav.route}
      {#if r.name === "agent"}<AgentDetails project={r.project} agent={r.agent} />{/if}
    {/if}
  </div>
{/if}

{#if app.palette}<Palette />{/if}
{#if app.keyref}<KeyRef />{/if}
{#if keys.armed}<LeaderHud />{/if}
<ConfirmHost />
<Toasts />
