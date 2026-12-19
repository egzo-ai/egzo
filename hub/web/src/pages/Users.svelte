<script lang="ts">
  import { api } from "../lib/api";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import { matchesUser, pushSummary } from "../lib/users";
  import type { Identity, UserRow } from "../lib/types";
  import Icon from "../components/Icon.svelte";
  import PersonCell from "../components/PersonCell.svelte";
  import When from "../components/When.svelte";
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

  const where = (i: Identity) => (i.current ? "" : " (not the current provider)");
</script>

{#if failure}
  <ErrorPage error={failure} />
{:else}
  <div style="display:grid;gap:var(--space-4)">
    <div class="btn-group">
      <input class="input" type="search" placeholder="Search by username or name" aria-label="Search users" bind:value={query} data-testid="user-search" />
      {#if disabled}
        <label class="check"><input type="checkbox" bind:checked={showDisabled} /> Show disabled users ({disabled})</label>
      {/if}
    </div>
    <div class="table-wrap">
      <table class="table" data-testid="users">
        <thead><tr><th>Person</th><th>Accounts</th><th>Last signed in</th><th>Operator</th><th title="projects where they hold a role">Roles</th><th>Notifications</th><th title="projects they linked to this hub">Linked projects</th><th title="how many projects they may link">Max</th><th></th></tr></thead>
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
              <td class="muted"><When at={u.lastLoginAt} /></td>
              <td>{#if u.isOperator}<span data-testid="operator-badge" title="operator: oversees every project" aria-label="operator"><Icon name="check" /></span>{/if}</td>
              <td class="muted" data-testid="held-roles">{u.roles.length || "–"}</td>
              <td class="muted" data-testid="push-status">{pushSummary(u.pushDevices)}</td>
              <td class="muted" data-testid="connected">{u.projects || "–"}</td>
              <td class="muted" data-testid="quota">{u.isOperator ? "no limit" : u.projectQuota || "none"}</td>
              <td class="actions"><a class="btn" data-size="sm" href={href.user(u.id)} aria-label="Manage {u.username}">Manage</a></td>
            </tr>
          {/each}
          {#if users && users.length && !shown.length}
            <tr><td colspan="9" class="muted">{query.trim() ? `Nobody matches “${query.trim()}”.` : "Nobody to show."}</td></tr>
          {/if}
        </tbody>
      </table>
    </div>
  </div>
{/if}
