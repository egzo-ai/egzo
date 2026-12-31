<script lang="ts">
  import Actor from "./Actor.svelte";
  import { stamp } from "../lib/format";
  import type { AuditEntry, HubAuditEntry } from "../lib/types";

  /** `hub` is the log of the whole hub, which says what project an entry is about. `project`: the project the log is of, where its
   *  agents link to their pages. */
  let { entries, hub = false, project }: { entries: (AuditEntry | HubAuditEntry)[]; hub?: boolean; project?: string } = $props();
  const projectIdOf = (e: AuditEntry | HubAuditEntry) => ("project" in e && e.project) || project;
  const projectOf = (e: AuditEntry | HubAuditEntry) => ("projectName" in e && e.projectName) || ("project" in e && e.project) || "";
</script>

<div class="table-wrap">
  <table class="table" data-testid="audit">
    <thead><tr><th>When</th><th>Who</th><th>From</th><th>What</th>{#if hub}<th>Project</th>{/if}<th>Agent</th><th>Detail</th></tr></thead>
    <tbody>
      {#each entries as e}
        <tr class={e.allowed ? "" : "refused"}>
          <td>{stamp(e.at)}</td><td><Actor actor={e.actor} /></td><td>{e.client ?? ""}</td>
          <td>{e.action}{#if !e.allowed} <span class="pill" data-s="warn">refused</span>{/if}</td>
          {#if hub}<td>{projectOf(e)}</td>{/if}
          <td>{#if e.agent}<Actor actor={e.agent} project={projectIdOf(e)} />{/if}</td><td class="wrap">{#each e.detail as part}{#if typeof part === "string"}{part}{:else}<Actor actor={part} />{/if}{/each}</td>
        </tr>
      {:else}
        <tr><td colspan={hub ? 7 : 6} class="muted">Nothing recorded yet.</td></tr>
      {/each}
    </tbody>
  </table>
</div>
