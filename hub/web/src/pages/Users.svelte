<script lang="ts">
  import { api } from "../lib/api";
  import { errorText, refreshProjects, refreshSession, toast } from "../lib/app.svelte";
  import { ask } from "../lib/confirm.svelte";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import { matchesUser, pushSummary } from "../lib/users";
  import type { Identity, UserRow } from "../lib/types";
  import PersonCell from "../components/PersonCell.svelte";
  import ErrorPage from "./ErrorPage.svelte";

  let users = $state<UserRow[] | null>(null);
  let me = $state("");
  let failure = $state<unknown>(null);
  let busy = $state("");
  let showDisabled = $state(false);
  let query = $state("");
  /** What is being typed in a quota box, by user: it stays while the page polls. */
  let quotas = $state<Record<string, number>>({});

  const operators = $derived((users ?? []).filter((u) => u.isOperator).length);
  const disabled = $derived((users ?? []).filter((u) => u.disabled).length);
  const shown = $derived((users ?? []).filter((u) => (showDisabled || !u.disabled) && matchesUser(u, query)));

  async function load() {
    try {
      const answer = await api.users();
      users = answer.users;
      me = answer.me;
    } catch (e) {
      failure = e;
    }
  }

  $effect(() => poll(load));

  const day = (iso: string) => new Date(iso).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
  const where = (i: Identity) => (i.current ? "" : " (not the current provider)");

  async function run(u: UserRow, action: () => Promise<unknown>, done: string) {
    busy = u.id;
    try {
      await action();
      toast(done);
      await load();
      // the person may be the one signed in: what they may see changes with it
      await Promise.all([refreshSession(), refreshProjects()]);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = "";
    }
  }

  async function setOperator(u: UserRow, on: boolean) {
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
    if (ok) await run(u, () => api.setOperator(u.id, on), on ? `${u.username} is an operator` : `${u.username} is no longer an operator`);
  }

  async function saveQuota(u: UserRow, e: Event) {
    e.preventDefault();
    const quota = quotas[u.id];
    if (quota === undefined || quota === u.projectQuota) return;
    await run(u, () => api.setProjectQuota(u.id, quota), `${u.username} may connect ${quota} ${quota === 1 ? "project" : "projects"}`);
    delete quotas[u.id];
  }

  async function setDisabled(u: UserRow, on: boolean) {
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
    if (ok) await run(u, () => api.setDisabled(u.id, on), on ? `${u.username} is disabled` : `${u.username} is enabled`);
  }

  async function removeIdentity(u: UserRow, i: Identity) {
    const ok = await ask({
      title: `Remove ${i.email || i.issuer} from ${u.username}?`,
      lines: ["The account at the provider is freed: somebody who signs in with it can then link it to their own user."],
      confirm: "Remove account",
    });
    if (ok) await run(u, () => api.removeIdentity(u.id, i.id), "Account removed");
  }
</script>

{#if failure}
  <ErrorPage error={failure} />
{:else}
  <div style="display:grid;gap:var(--space-4)">
    <p class="dim" style="margin:0">Everyone with an account on this hub. <b>Access</b> is what each person can see: the role they hold on each project. <b>Projects</b> is how many projects each person may connect: 0 means none. Operators have no limit.</p>
    <div class="btn-group">
      <input class="input" type="search" placeholder="Search by username or name" aria-label="Search users" bind:value={query} data-testid="user-search" />
      {#if disabled}
        <label class="check"><input type="checkbox" bind:checked={showDisabled} /> Show disabled users ({disabled})</label>
      {/if}
    </div>
    <div class="table-wrap">
      <table class="table" data-testid="users">
        <thead><tr><th>Person</th><th>Accounts</th><th>Last signed in</th><th>Access</th><th>Notifications</th><th>Projects</th><th></th></tr></thead>
        <tbody>
          {#each shown as u (u.id)}
            <tr data-user={u.id} data-dim={u.disabled ? "" : undefined}>
              <td><PersonCell user={u} me={u.id === me} />{#if u.id === me}&nbsp;<span class="muted">you</span>{/if}</td>
              <td>
                {#if u.hasPassword}<div>password</div>{/if}
                {#each u.identities as i (i.id)}
                  <div class={i.current ? "" : "muted"}>{i.email || i.name || "an account"} at {i.issuer}{where(i)}
                    {#if u.disabled}<button class="btn" data-size="sm" aria-label="Remove {i.email || i.issuer} from {u.username}" disabled={busy === u.id} onclick={() => removeIdentity(u, i)}>Remove</button>{/if}
                  </div>
                {/each}
                {#each u.chatAccounts as c (c.bridge + c.account)}
                  <div data-testid="chat-account" title="Linked {day(c.linked)}, to chat with their agents">{c.name} on {c.bridge}</div>
                {/each}
              </td>
              <td class="muted">{u.lastLoginAt ? day(u.lastLoginAt) : "never"}</td>
              <td data-testid="access">
                {#if u.isOperator}<div><span class="badge" data-testid="operator-badge">operator</span> <span class="muted">oversees every project</span></div>{/if}
                {#each u.roles as h (h.project)}
                  <div data-testid="held-role" title="{h.name} on {h.host}"><a href={href.project(h.project, "members")}>{h.name}</a> <span class="muted">{h.role}</span></div>
                {:else}
                  {#if !u.isOperator}<span class="muted">no role on a project</span>{/if}
                {/each}
              </td>
              <td class="muted" data-testid="push-status">{pushSummary(u.pushDevices)}</td>
              <td>
                <form class="btn-group" onsubmit={(e) => saveQuota(u, e)}>
                  <span class="muted" data-testid="connected">{u.projects} of</span>
                  <input class="input" style="width:8ch" type="number" min="0" aria-label="Project quota of {u.username}" value={quotas[u.id] ?? u.projectQuota} oninput={(e) => (quotas[u.id] = e.currentTarget.valueAsNumber)} />
                  {#if quotas[u.id] !== undefined && quotas[u.id] !== u.projectQuota}<button class="btn" data-size="sm" type="submit" disabled={busy === u.id}>Save</button>{/if}
                </form>
              </td>
              <td class="actions">
                {#if u.isOperator}
                  <button class="btn" data-variant="danger" data-size="sm" aria-label="Remove operator from {u.username}" disabled={busy === u.id || operators < 2}
                    title={operators < 2 ? "The last operator cannot be removed" : ""} onclick={() => setOperator(u, false)}>Remove operator</button>
                {:else if u.disabled}
                  <button class="btn" data-size="sm" aria-label="Enable {u.username}" disabled={busy === u.id} onclick={() => setDisabled(u, false)}>Enable</button>
                {:else}
                  <span class="btn-group">
                    <button class="btn" data-size="sm" aria-label="Make {u.username} an operator" disabled={busy === u.id} onclick={() => setOperator(u, true)}>Make operator</button>
                    <button class="btn" data-variant="danger" data-size="sm" aria-label="Disable {u.username}" disabled={busy === u.id} onclick={() => setDisabled(u, true)}>Disable</button>
                  </span>
                {/if}
              </td>
            </tr>
          {/each}
          {#if users && users.length && !shown.length}
            <tr><td colspan="7" class="muted">{query.trim() ? `Nobody matches “${query.trim()}”.` : "Nobody to show."}</td></tr>
          {/if}
        </tbody>
      </table>
    </div>
    {#if users && operators < 2}<p class="help" style="margin:0">This hub needs at least one operator. Make someone else an operator before removing this one.</p>{/if}
  </div>
{/if}
