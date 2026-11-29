<script lang="ts">
  import { api } from "../lib/api";
  import { errorText } from "../lib/app.svelte";
  import { ago, stamp } from "../lib/format";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import { credentialOf, statePill } from "../lib/services";
  import type { Services } from "../lib/types";
  import Pill from "./Pill.svelte";

  // The project's services: the credential each uses, by name and never by value, and whether it works: the state of a sign-in as the
  // project's proxy keeps it, and for any credential, how the requests it went with were answered (docs/hub.md, "Services").
  let { project }: { project: string } = $props();

  let data = $state<Services | null>(null);
  let failure = $state("");
  $effect(() =>
    poll(async () => {
      try {
        data = await api.services(project);
        failure = "";
      } catch (e) {
        failure = errorText(e);
        throw e;
      }
    }, 15000),
  );
</script>

{#if failure && !data}
  <div class="banner" data-tone="warn" role="alert"><span class="tag">! Services</span><div class="body">{failure}</div></div>
{/if}
{#if data?.signInError}
  <div class="banner" data-tone="info" role="status" data-testid="signin-error"><span class="tag">? Sign-ins</span>
    <div class="body">The project's proxy could not say how its sign-ins stand: {data.signInError}</div></div>
{/if}

{#if data}
  {#if data.services.length}
    <p class="muted" style="margin:0">What the project's agents reach services with. The proxy holds every credential: the hub only knows each one's name and how it was last answered, never a value.</p>
    <div class="table-wrap">
      <table class="table" data-testid="services">
        <thead><tr><th>Service</th><th>Credential</th><th>State</th><th>Last answer</th><th>Templates</th></tr></thead>
        <tbody>
          {#each data.services as s, i (s.name + " " + i)}
            {@const [kind, label] = statePill(s.state)}
            <tr data-service={s.name} data-state={s.state}>
              <td class="wrap" style="white-space:normal">
                <b>{s.name}</b>
                <div class="muted" style="font-size:var(--text-xs)">{s.hosts.join(", ")}{#if s.paths.length} <span title="the credential goes only under these paths">{s.paths.join(" ")}</span>{/if}</div>
              </td>
              <td class="wrap" style="white-space:normal" data-testid="credential">{credentialOf(s)}{#if s.profiles.length} <span class="muted" title="egress profiles">· {s.profiles.join(", ")}</span>{/if}</td>
              <td class="wrap" style="white-space:normal;min-width:20ch">
                <Pill {kind} {label} testid="state" />
                <div class="muted" style="font-size:var(--text-xs)" data-testid="state-text">{s.text}</div>
              </td>
              <td>
                {#if s.use?.lastRejected && s.state === "rejected"}<span title={stamp(s.use.lastRejected)}>{s.use.rejectedStatus} {ago(s.use.lastRejected)}</span>
                {:else if s.use?.lastOk}<span title={stamp(s.use.lastOk)}>{ago(s.use.lastOk)}</span>
                {:else if s.use?.lastUsed}<span title={stamp(s.use.lastUsed)}>{ago(s.use.lastUsed)}</span>
                {:else}<span class="muted">never</span>{/if}
              </td>
              <td>{#each s.templates as t}<a class="chip" href={href.project(project)}>{t}</a> {:else}<span class="muted">none</span>{/each}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {:else}
    <div class="empty"><h2>No service</h2><p>The project's egress profiles have no service: its agents reach hosts with no credential set on their requests.</p></div>
  {/if}
{:else if !failure}
  <p class="muted">Loading…</p>
{/if}
