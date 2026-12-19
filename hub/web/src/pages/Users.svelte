<script lang="ts">
  import { api } from "../lib/api";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import { matchesUser, pushSummary } from "../lib/users";
  import type { Identity, UserRow } from "../lib/types";
  import PersonCell from "../components/PersonCell.svelte";
  import ErrorPage from "./ErrorPage.svelte";

  let users = $state<UserRow[] | null>(null);
  let me = $state("");
  let failure = $state<unknown>(null);
  let showDisabled = $state(false);
  let query = $state("");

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
</script>

{#if failure}
  <ErrorPage error={failure} />
{:else}
  <div style="display:grid;gap:var(--space-4)">
    <p class="dim" style="margin:0">Everyone with an account on this hub. <b>Access</b> is what each person can see: the role they hold on each project. <b>Projects</b> is how many projects each person connected, of how many they may: 0 means none. Operators have no limit. Open a person to manage them.</p>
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
                  <div class={i.current ? "" : "muted"}>{i.email || i.name || "an account"} at {i.issuer}{where(i)}</div>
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
              <td class="muted" data-testid="connected">{u.projects} of {u.isOperator ? "any" : u.projectQuota}</td>
              <td class="actions"><a class="btn" data-size="sm" href={href.user(u.id)} aria-label="Manage {u.username}">Manage</a></td>
            </tr>
          {/each}
          {#if users && users.length && !shown.length}
            <tr><td colspan="7" class="muted">{query.trim() ? `Nobody matches “${query.trim()}”.` : "Nobody to show."}</td></tr>
          {/if}
        </tbody>
      </table>
    </div>
  </div>
{/if}
