<script lang="ts">
  import Actor from "./Actor.svelte";
  import { api } from "../lib/api";
  import { errorText } from "../lib/app.svelte";
  import { ago, stamp } from "../lib/format";
  import { jobStateKind, jobStateLabel } from "../lib/jobs";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import type { JobView } from "../lib/types";
  import Pill from "./Pill.svelte";

  // The project's job requests (#367): what agents asked to run, and how people decided it. Lists for admins and owners.
  let { project }: { project: string } = $props();
  let jobs = $state<JobView[] | null>(null);
  let failure = $state("");

  $effect(() =>
    poll(async () => {
      try {
        jobs = await api.jobs(project);
        failure = "";
      } catch (e) {
        failure = errorText(e);
        throw e;
      }
    }),
  );
</script>

{#if failure && jobs === null}
  <div class="banner" data-tone="error" role="alert"><span class="tag">! Jobs</span><div class="body">{failure}</div></div>
{:else if jobs === null}
  <p class="muted">Loading…</p>
{:else if jobs.length === 0}
  <div class="empty">
    <h2>No job requests</h2>
    <p class="muted">When an agent asks to run a privileged job, it waits here and in the inbox of the project's admins and owners.</p>
  </div>
{:else}
  <p class="muted" style="margin:0">Every job an agent asked to run: the ones waiting for approval, and the approved, denied and cancelled ones with how each ran. Open one for its files, its decision and its output.</p>
  <div class="table-wrap">
    <table class="table" data-testid="jobs">
      <thead><tr><th>Job</th><th>Agent</th><th>State</th><th>Command</th><th>Files</th><th>Requested</th></tr></thead>
      <tbody>
        {#each jobs as j (j.id)}
          <tr data-job={j.id} data-state={j.state}>
            <td><a class="name" href={href.job(project, j.id)}>{j.template}</a></td>
            <td><Actor actor={{ kind: "agent", id: j.agent, name: j.agentName }} {project} /></td>
            <td><Pill kind={jobStateKind(j.state)} label={jobStateLabel(j.state)} /></td>
            <td class="wrap"><code>{j.command.join(" ")}</code></td>
            <td>{j.files.length}</td>
            <td><time class="muted" title={stamp(j.created)}>{ago(j.created)}</time></td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}
