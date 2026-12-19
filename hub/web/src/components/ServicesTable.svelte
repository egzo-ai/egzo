<script lang="ts">
  // Services as a table: the credential each uses, by name and never by value, whether it works, and which templates share it. The
  // project's Services page lists them all; a template's page lists its own, the one its harness uses for the model marked.
  import { ago, stamp } from "../lib/format";
  import { href } from "../lib/router.svelte";
  import { credentialOf, statePill } from "../lib/services";
  import type { CredentialService } from "../lib/types";
  import Pill from "./Pill.svelte";
  import When from "./When.svelte";

  let { project, services, model = [], testid = "services" }: {
    project: string;
    services: CredentialService[];
    /** The services a template's harness uses for the model. */
    model?: string[];
    testid?: string;
  } = $props();
</script>

<div class="table-wrap">
  <table class="table" data-testid={testid}>
    <thead><tr><th>Service</th><th>Credential</th><th>State</th><th>Last answer</th><th>Shared with templates</th></tr></thead>
    <tbody>
      {#each services as s, i (s.name + " " + i)}
        {@const [kind, label] = statePill(s.state)}
        <tr data-service={s.name} data-state={s.state} data-model={model.includes(s.name) ? "" : undefined}>
          <td class="wrap" style="white-space:normal">
            <b>{s.name}</b>{#if model.includes(s.name)}<span class="chip tag" title="the credential its harness uses for the model">model</span>{/if}
            <div class="muted" style="font-size:var(--text-xs)">{s.hosts.join(", ")}{#if s.paths.length} <span title="the credential goes only under these paths">{s.paths.join(" ")}</span>{/if}</div>
          </td>
          <td class="wrap" style="white-space:normal" data-testid="credential">{credentialOf(s)}{#if s.profiles.length}<span class="muted tag" title="egress profiles">· {s.profiles.join(", ")}</span>{/if}</td>
          <td class="wrap" style="white-space:normal;min-width:20ch">
            <Pill {kind} {label} testid="state" />
            <div class="muted" style="font-size:var(--text-xs)" data-testid="state-text">
              {#if s.state === "live"}{#if s.signIn?.expires}expires: <When at={s.signIn.expires} />{/if}<span class="chip tag" title="the project's proxy renews the token before it expires">auto-renews</span>{:else}{s.text}{/if}
            </div>
          </td>
          <td>
            {#if s.use?.lastRejected && s.state === "rejected"}<span title={stamp(s.use.lastRejected)}>{s.use.rejectedStatus} {ago(s.use.lastRejected)}</span>
            {:else if s.use?.lastOk}<span title={stamp(s.use.lastOk)}>{ago(s.use.lastOk)}</span>
            {:else if s.use?.lastUsed}<span title={stamp(s.use.lastUsed)}>{ago(s.use.lastUsed)}</span>
            {:else}<span class="muted">never</span>{/if}
          </td>
          <td>{#each s.templates as t}<a class="chip" href={href.template(project, t)}>{t}</a> {:else}<span class="muted">none</span>{/each}</td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>

<style>
  .tag { margin-left: var(--space-2); }
</style>
