<script lang="ts">
  import { onMount } from "svelte";
  import sprite from "./lib/icons.svg?raw";
  import { agentName, app, boot, projectName, signOut } from "./lib/app.svelte";
  import { keys, startKeyboard } from "./lib/keyboard.svelte";
  import { href, nav, navigate, startRouter } from "./lib/router.svelte";
  import { reset, restore, showPage, termById, workspace } from "./lib/workspace.svelte";
  import { startKeyboardViewport } from "./lib/viewport";
  import ConfirmHost from "./components/ConfirmHost.svelte";
  import KeyRef from "./components/KeyRef.svelte";
  import LeaderHud from "./components/LeaderHud.svelte";
  import Palette from "./components/Palette.svelte";
  import Sidebar from "./components/Sidebar.svelte";
  import TopBar from "./components/TopBar.svelte";
  import TermView from "./components/TermView.svelte";
  import Toasts from "./components/Toasts.svelte";
  import AgentDetails from "./components/AgentDetails.svelte";
  import AgentPage from "./pages/AgentPage.svelte";
  import JobPage from "./pages/JobPage.svelte";
  import SpawnPage from "./pages/SpawnPage.svelte";
  import ErrorPage from "./pages/ErrorPage.svelte";
  import Home from "./pages/Home.svelte";
  import Inbox from "./pages/Inbox.svelte";
  import Invite from "./pages/Invite.svelte";
  import NewProject from "./pages/NewProject.svelte";
  import Profile from "./pages/Profile.svelte";
  import Project from "./pages/Project.svelte";
  import Settings from "./pages/Settings.svelte";
  import SignIn from "./pages/SignIn.svelte";

  onMount(() => {
    startRouter();
    const stopKeys = startKeyboard();
    const stopViewport = startKeyboardViewport();
    // anything that navigates shows the page; the terminals stay open and mounted. Going back to the project list keeps the phone menu open on its top level
    const onNavigate = () => {
      const keepNav = workspace.navOpen && nav.route.name === "home";
      showPage();
      if (keepNav) workspace.navOpen = true;
    };
    window.addEventListener("egzo:navigate", onNavigate);
    void boot().then(() => {
      if (app.user) restore();
    });
    return () => {
      stopKeys();
      stopViewport();
      window.removeEventListener("egzo:navigate", onNavigate);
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

  // /settings/account is your own profile: the address carries on (with what the provider said, ?linked=1 or ?error=)
  $effect(() => {
    if (app.ready && app.user && nav.route.name === "account") navigate(href.user(app.user.id) + location.search, true);
  });

  $effect(() => {
    const r = nav.route;
    document.title =
      (r.name === "project" ? projectName(r.project) + " · " : r.name === "agent" ? agentName(r.project, r.agent) + " · " : r.name === "job" ? "Job approval · " : r.name === "spawn" ? "Spawn agent · " + projectName(r.project) + " · " : r.name === "settings" ? ({ users: "Users", links: "Links", invites: "Invites", audit: "Audit log"})[r.tab] + " · settings · " : r.name === "new" ? "New project · " : r.name === "inbox" ? "Inbox · " : r.name === "user" ? "Profile · " : r.name === "login" ? "Sign in · " : r.name === "invite" ? "Invite · " : "") + "egzo hub";
  });

  // the project the left nav is dedicated to; hub pages (projects, settings) have none and no left nav
  $effect(() => {
    const r = nav.route;
    // a project the user does not see (none such, or not theirs) has no left nav: there is nothing of it to show
    const inProject = (r.name === "project" || r.name === "agent" || r.name === "job" || r.name === "spawn") && app.projects.some((p) => p.id === r.project);
    workspace.scope = termById(workspace.active)?.project ?? (inProject ? r.project : null);
  });

  // the agent's details are a column of the app, beside the page, where there is room for one; a drawer over it where there is not
  const panelOpen = $derived(nav.route.name === "agent" && workspace.panel && workspace.active === null);

  const routeKey = $derived.by(() => {
    const r = nav.route;
    return r.name === "project" ? `p:${r.project}` : r.name === "agent" ? `a:${r.project}/${r.agent}` : r.name === "job" ? `j:${r.project}/${r.job}` : r.name === "spawn" ? `s:${r.project}/${r.template ?? ""}` : r.name === "user" ? `u:${r.user}` : r.name;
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
{:else if app.ready && app.user}
  <div class="app" data-hub={workspace.scope === null ? "" : undefined} data-fullscreen={workspace.fullscreen && workspace.active ? "" : undefined}
       data-nav-open={workspace.navOpen ? "" : undefined} data-details={panelOpen ? "" : undefined}>
    <TopBar onsignout={leave} />
    {#if workspace.scope !== null || workspace.phone}<Sidebar onsignout={leave} />{/if}
    <main class="stage">
      <div class="viewport">
        <div class="hubview" hidden={workspace.active !== null}>
          {#if app.offline}
            <div class="page" style="padding-bottom:0"><div class="banner" role="alert"><span class="tag">✕ Offline</span><div class="body">The hub cannot be reached. This page updates when it answers again.</div></div></div>
          {/if}
          {#key routeKey}
            {@const r = nav.route}
            {#if r.name === "home"}<Home />
            {:else if r.name === "new"}<NewProject />
            {:else if r.name === "inbox"}<Inbox archived={r.archived} />
            {:else if r.name === "user"}<Profile id={r.user} />
            {:else if r.name === "account"}<!-- on its way to your profile -->
            {:else if r.name === "settings"}<Settings tab={r.tab} />
            {:else if r.name === "project"}<Project id={r.project} tab={r.tab} template={r.template} />
            {:else if r.name === "agent"}<AgentPage project={r.project} agent={r.agent} tab={r.tab} />
            {:else if r.name === "job"}<JobPage project={r.project} job={r.job} />
            {:else if r.name === "spawn"}<SpawnPage id={r.project} template={r.template} />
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
