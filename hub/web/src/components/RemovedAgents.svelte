<script lang="ts">
  // The agents that are gone and left data (docs/hub.md, "Removed agents"), with its deletion. Nothing shows when there is none.
  import { api } from "../lib/api";
  import { app, errorText, toast } from "../lib/app.svelte";
  import { deleteData, itemName, itemText, itemTitle, unpushed } from "../lib/removed";
  import type { Agent, RemovedAgent, Task } from "../lib/types";
  import { workspace } from "../lib/workspace.svelte";
  import Actor from "./Actor.svelte";
  import Icon from "./Icon.svelte";
  import StatusDot from "./StatusDot.svelte";

  let { project, agents }: { project: string; agents: Agent[] } = $props();

  let all = $state<RemovedAgent[]>([]);
  // an agent that is being made takes up what is under its name
  const removed = $derived(all.filter((r) => !agents.some((a) => a.name === r.name)));
  let error = $state("");
  let reads = 0; // the latest read is the one that counts
  async function load() {
    const read = ++reads;
    try {
      const list = await api.removed(project);
      if (read !== reads) return;
      all = list;
      error = "";
    } catch (e) {
      if (read === reads) error = errorText(e);
    }
  }
  // an agent that came or went may have taken up, or left, data
  const names = $derived(agents.filter((a) => a.state).map((a) => a.name).sort().join(" "));
  $effect(() => {
    void names;
    void load();
  });
  // each read asks the project's machine, so it is repeated only while somebody's deletion runs
  const deleting = $derived(removed.some((r) => r.task?.state === "running"));
  $effect(() => {
    if (!deleting) return;
    const timer = window.setInterval(() => void load(), 3000);
    return () => window.clearInterval(timer);
  });
  const idle = $derived(removed.filter((r) => r.task?.state !== "running"));

  async function dismiss(task: Task) {
    try {
      await api.dismissTask(project, task.id);
      await load();
    } catch (e) {
      toast(errorText(e), "error");
    }
  }
  const remove = (these: RemovedAgent[]) => deleteData(project, these, app.user?.id, () => void load());
</script>

{#snippet template(r: RemovedAgent)}{#if r.template}<span class="tpl-link"><Icon name="bot" size="sm" />{r.template}</span>{/if}{/snippet}

{#snippet progress(r: RemovedAgent)}
  {#if r.task?.state === "running"}<div class="muted" data-testid="task-step">{r.task.step || "deleting"}</div>
  {:else if r.task}<div style:color="var(--status-error)" data-testid="task-error">{r.task.error}</div>{/if}
{/snippet}

{#snippet actions(r: RemovedAgent)}
  <span class="row-actions">
    {#if r.task?.canDismiss}<button class="btn" data-size="sm" data-icon-only aria-label="Dismiss the failure on {r.name}" title="Dismiss" onclick={() => dismiss(r.task!)}><Icon name="x" size="sm" /></button>{/if}
    <button class="btn" data-variant="danger" data-size="sm" data-icon-only aria-label="Delete the data of {r.name}" title="Delete data" disabled={r.task?.state === "running"} onclick={() => remove([r])}><Icon name="trash" size="sm" /></button>
  </span>
{/snippet}

{#if removed.length || error}
  <section class="removed" aria-labelledby="removed-h" data-testid="removed-agents">
    <header><h2 class="h-section" id="removed-h" title="Agents that are gone and left data">Removed agents</h2><span class="grow"></span>
      {#if removed.length > 1}<button class="btn" data-variant="danger" data-size="sm" disabled={!idle.length} onclick={() => remove(idle)}>Delete all data</button>{/if}</header>
    {#if error}<p class="muted" style="margin:0">Cannot be read: {error}</p>{/if}
    {#if removed.length}
      {#if workspace.phone}
      <ul class="agent-cards">
        {#each removed as r (r.name)}
          <li class="agent-card" data-removed={r.name} aria-busy={r.task?.state === "running"}>
            <div class="l1"><span class="nm"><StatusDot kind="gone" /><span class="name">{r.name}</span></span>{@render actions(r)}</div>
            <div class="data">{r.items.map(itemText).join(", ")}{@render progress(r)}</div>
            <div class="foot"><span class="grow">{@render template(r)}</span><span>{#if r.creator}<Actor actor={r.creator} {project} />{/if}</span></div>
          </li>
        {/each}
      </ul>
      {:else}
      <div class="table-wrap">
        <table class="table">
          <thead><tr><th>Agent</th><th>Template</th><th>Data</th><th>Unpushed</th><th>Owner</th><th><span class="sr-only">Actions</span></th></tr></thead>
          <tbody>
            {#each removed as r (r.name)}
              <tr data-removed={r.name} aria-busy={r.task?.state === "running"}>
                <td><StatusDot kind="gone" /><span class="name">{r.name}</span></td>
                <td>{@render template(r)}</td>
                <td class="wrap">{#each r.items as item, i}{i ? ", " : ""}<span title={itemTitle(item)}>{itemName(item)}</span>{/each}{@render progress(r)}</td>
                <td title="Commits that were not pushed">{unpushed(r)}</td>
                <td>{#if r.creator}<Actor actor={r.creator} {project} />{/if}</td>
                <td class="actions">{@render actions(r)}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {/if}
    {/if}
  </section>
{/if}

<style>
  .removed { display: grid; gap: var(--space-2); }
  .removed > header { display: flex; align-items: center; gap: var(--space-2); }
  .grow { flex: 1; min-width: 0; }
  .data { font-size: var(--text-sm); color: var(--text-2); overflow-wrap: anywhere; }
</style>
