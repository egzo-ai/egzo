<script lang="ts">
  // A person's page: what the signed-in user may see of them, nothing they do not see elsewhere (docs/hub-access.md, "Profiles"). An
  // operator manages the person here: the Users list links to it.
  import { api, ApiError } from "../lib/api";
  import { app, errorText, refreshProjects, refreshSession, toast } from "../lib/app.svelte";
  import { ask } from "../lib/confirm.svelte";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import { pushSummary } from "../lib/users";
  import type { Identity, Profile } from "../lib/types";
  import AccountSettings from "../components/AccountSettings.svelte";
  import AuditTable from "../components/AuditTable.svelte";
  import Avatar from "../components/Avatar.svelte";
  import When from "../components/When.svelte";
  import ErrorPage from "./ErrorPage.svelte";

  let { id }: { id: string } = $props();

  let profile = $state<Profile | null>(null);
  let failure = $state<unknown>(null);
  let busy = $state(false);
  /** What is typed in the quota box: it stays while the page polls. */
  let quota = $state<number | undefined>(undefined);

  async function load() {
    try {
      profile = await api.profile(id);
      failure = null;
    } catch (e) {
      failure = e;
    }
  }
  $effect(() => poll(load));

  const u = $derived(profile?.user);
  const manages = $derived(!!app.user?.isOperator && !!profile?.full);
  const operators = $derived(profile?.account?.operators ?? 0);
  const roleText: Record<string, string> = { viewer: "viewer", user: "user", admin: "admin", owner: "owner" };
  const notFound = $derived(failure instanceof ApiError && failure.status === 404);

  async function run(action: () => Promise<unknown>, done: string) {
    busy = true;
    try {
      await action();
      toast(done);
      await load();
      // the person may be the one signed in: what they may see changes with it
      await Promise.all([refreshSession(), refreshProjects()]);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = false;
    }
  }

  async function setOperator(on: boolean) {
    if (!u) return;
    const ok = await ask(
      on
        ? {
            title: `Make ${u.username} an operator?`,
            lines: [
              `${u.username} will manage the links, the invites and the users, and oversee every project.`,
              "A terminal, logs or a project's network still take a role on it, which they can give themselves, on the record.",
            ],
            confirm: "Make operator", tone: "normal",
          }
        : {
            title: `Remove operator from ${u.username}?`,
            lines: [`${u.username} stops managing the links, the invites and the users, and stops overseeing the projects.`, "They keep any role they hold on a project."],
            confirm: "Remove operator",
          },
    );
    if (ok) await run(() => api.setOperator(u.id, on), on ? `${u.username} is an operator` : `${u.username} is no longer an operator`);
  }

  async function setDisabled(on: boolean) {
    if (!u) return;
    const ok = await ask(
      on
        ? {
            title: `Disable ${u.username}?`,
            lines: [
              `${u.username} is signed out, their open terminals close, and they cannot sign in again.`,
              "Their roles stay, unused, and come back if they are enabled. Their agents keep running.",
            ],
            confirm: "Disable",
          }
        : { title: `Enable ${u.username}?`, lines: [`${u.username} can sign in again, with the roles they had.`], confirm: "Enable", tone: "normal" },
    );
    if (ok) await run(() => api.setDisabled(u.id, on), on ? `${u.username} is disabled` : `${u.username} is enabled`);
  }

  async function saveQuota(e: Event) {
    e.preventDefault();
    if (!u || quota === undefined || quota === u.projectQuota) return;
    const value = quota;
    await run(() => api.setProjectQuota(u.id, value), `${u.username} may connect ${value} ${value === 1 ? "project" : "projects"}`);
    quota = undefined;
  }

  async function removeIdentity(i: Identity) {
    if (!u) return;
    const ok = await ask({
      title: `Remove ${i.email || i.issuer} from ${u.username}?`,
      lines: ["The account at the provider is freed: somebody who signs in with it can then link it to their own user."],
      confirm: "Remove account",
    });
    if (ok) await run(() => api.removeIdentity(u.id, i.id), "Account removed");
  }
</script>

{#if notFound}
  <ErrorPage error={new ApiError(404, "not_found", "There is nobody to show here: you share no project with this person, or there is no such person.")} />
{:else if failure && !profile}
  <ErrorPage error={failure} />
{:else if profile && u}
  <div class="page" data-testid="profile" data-user={u.id}>
    <div class="phead profile-head">
      <span class="profile-avatar"><Avatar user={u} me={profile.self} /></span>
      <div>
        <h1 class="h-page">{u.username}{#if profile.self} <span class="muted">(you)</span>{/if}</h1>
        <div class="dim profile-sub">
          {#if u.name && u.name !== u.username}<span>{u.name}</span>{/if}
          {#if u.email}<span data-testid="profile-email" title={u.emailVerified ? "" : "The provider does not say this address is verified"}>{u.email}{u.emailVerified ? "" : " (unverified)"}</span>{/if}
          {#if u.isOperator}<span class="badge" data-testid="operator-badge">operator</span>{/if}
          {#if u.disabled}<span class="badge" data-testid="disabled-badge">disabled</span>{/if}
        </div>
      </div>
    </div>

    <div style="display:grid;gap:var(--space-4)">
      {#if manages && profile.account}
        <section class="panel" aria-labelledby="manage" data-testid="manage">
          <header><h2 class="h-section" id="manage">Manage</h2></header>
          <div class="pad">
            <dl class="facts">
              <dt>Operator</dt>
              <dd class="row">
                <span>{u.isOperator ? "Yes: manages the hub and oversees every project" : "No"}</span>
                {#if u.isOperator}
                  <button class="btn" data-size="sm" data-variant="danger" disabled={busy || operators < 2} title={operators < 2 ? "The last operator cannot be removed" : ""} onclick={() => setOperator(false)}>Remove operator</button>
                  {#if operators < 2}<span class="muted">This hub needs at least one operator: make someone else one first.</span>{/if}
                {:else if !u.disabled}
                  <button class="btn" data-size="sm" disabled={busy} onclick={() => setOperator(true)}>Make operator</button>
                {/if}
              </dd>
              <dt>Sign-in</dt>
              <dd class="row">
                <span>{u.disabled ? "Disabled: they cannot sign in" : "Enabled"}</span>
                {#if u.disabled}
                  <button class="btn" data-size="sm" disabled={busy} onclick={() => setDisabled(false)}>Enable</button>
                {:else if u.isOperator}
                  <span class="muted">Remove the operator first to disable them.</span>
                {:else}
                  <button class="btn" data-size="sm" data-variant="danger" disabled={busy} onclick={() => setDisabled(true)}>Disable</button>
                {/if}
              </dd>
              <dt><label for="quota">Project quota</label></dt>
              <dd>
                <form class="row" onsubmit={saveQuota}>
                  <input id="quota" class="input" style="width:8ch" type="number" min="0" aria-label="Project quota of {u.username}" value={quota ?? u.projectQuota} oninput={(e) => (quota = e.currentTarget.valueAsNumber)} />
                  {#if quota !== undefined && quota !== u.projectQuota}<button class="btn" data-size="sm" type="submit" disabled={busy}>Save</button>{/if}
                  <span class="muted" data-testid="connected">{profile.account.projects} connected{u.isOperator ? "; an operator has no limit" : ""}</span>
                </form>
              </dd>
            </dl>
          </div>
        </section>
      {/if}

      {#if profile.account}
        <section class="panel" aria-labelledby="acct" data-testid="profile-account">
          <header><h2 class="h-section" id="acct">Account</h2></header>
          <div class="pad">
            <dl class="facts">
              <dt>Joined</dt><dd><When at={profile.account.createdAt} /></dd>
              <dt>Last signed in</dt><dd><When at={profile.account.lastLoginAt} /></dd>
              {#if !manages}<dt>Projects</dt><dd>{profile.account.projects} connected{u.isOperator ? "" : `, of ${u.projectQuota} allowed`}</dd>{/if}
              {#if !profile.self}
              <dt>Signs in with</dt>
              <dd>
                {#if profile.account.hasPassword}<div>a password</div>{/if}
                {#each profile.account.identities as i (i.id)}
                  <div class={i.current ? "" : "muted"}>{i.email || i.name || "an account"} at {i.issuer}{i.current ? "" : " (not the current provider)"}
                    {#if manages && u.disabled}<button class="btn" data-size="sm" aria-label="Remove {i.email || i.issuer} from {u.username}" disabled={busy} onclick={() => removeIdentity(i)}>Remove</button>{/if}
                  </div>
                {/each}
                {#if !profile.account.hasPassword && !profile.account.identities.length}<span class="muted">nothing: they cannot sign in</span>{/if}
              </dd>
              <dt>Notifications</dt><dd data-testid="push-status">{pushSummary(profile.account.pushDevices)}</dd>
              {/if}
            </dl>
          </div>
        </section>
      {/if}

      {#if profile.self}<AccountSettings />{/if}

      <section class="panel" aria-labelledby="projects">
        <header><h2 class="h-section" id="projects">Projects</h2></header>
        <div class="table-wrap">
          <table class="table" data-testid="profile-projects">
            <thead><tr><th>Project</th><th>Role</th></tr></thead>
            <tbody>
              {#each profile.projects as p (p.id)}
                <tr data-project={p.id}>
                  <td><a href={href.project(p.id)}>{p.name}</a> <span class="muted">{p.host}</span></td>
                  <td data-testid="profile-role">{#if p.role}{roleText[p.role] ?? p.role}{:else}<span class="muted" title="Only the project's owners see who holds what">-</span>{/if}</td>
                </tr>
              {:else}
                <tr><td colspan="2" class="muted">No project you can see.</td></tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>

      {#if profile.activity}
        <section class="panel" aria-labelledby="activity" data-testid="profile-activity">
          <header><h2 class="h-section" id="activity">Recent activity</h2></header>
          <div class="pad" style="padding-bottom:0"><p class="dim" style="margin:0">{profile.full ? "The latest 50 things they did, or were refused, on the whole hub." : "The latest things they did on the projects whose audit log you read."}</p></div>
          <AuditTable entries={profile.activity} hub />
        </section>
      {/if}
    </div>
  </div>
{:else}
  <div class="page"><p class="muted">Loading…</p></div>
{/if}

<style>
  .profile-head { display: flex; align-items: center; gap: var(--space-3); flex-wrap: wrap; }
  .profile-head > div { flex: 1; min-width: 0; }
  .profile-avatar :global(.avatar) { width: 48px; height: 48px; font-size: var(--text-lg); border-radius: var(--radius-2); }
  .profile-sub { display: flex; gap: var(--space-2); flex-wrap: wrap; align-items: center; }
  .facts { display: grid; grid-template-columns: max-content 1fr; gap: var(--space-3) var(--space-4); margin: 0; align-items: baseline; }
  .facts dt { color: var(--text-2); }
  .facts dd { margin: 0; }
  .row { display: flex; align-items: center; gap: var(--space-2); flex-wrap: wrap; margin: 0; }
</style>
