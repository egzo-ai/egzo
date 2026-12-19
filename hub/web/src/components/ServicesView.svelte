<script lang="ts">
  import { api } from "../lib/api";
  import { errorText } from "../lib/app.svelte";
  import { poll } from "../lib/live";
  import type { Services } from "../lib/types";
  import ServicesTable from "./ServicesTable.svelte";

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
    <ServicesTable {project} services={data.services} signInError={data.signInError ?? ""} />
  {:else}
    <div class="empty"><h2>No service</h2><p>The project's egress profiles have no service: its agents reach hosts with no credential set on their requests.</p></div>
  {/if}
{:else if !failure}
  <p class="muted">Loading…</p>
{/if}
