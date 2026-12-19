<script lang="ts">
  // Services as a table: the credential each uses, by name and never by value, its state, when its sign-in expires, when it was last used,
  // and the templates that share it. The project's Services page lists them all, with their egress profiles; a template's page lists its
  // own, with the one its harness uses for the model marked, and the other templates that share each.
  import { href } from "../lib/router.svelte";
  import { secretRef, stateNote, statePill } from "../lib/services";
  import type { CredentialService } from "../lib/types";
  import Icon from "./Icon.svelte";
  import Pill from "./Pill.svelte";
  import When from "./When.svelte";

  let { project, services, template, model = [], signInError = "", testid = "services" }: {
    project: string;
    services: CredentialService[];
    /** The template whose page this is: it is left out of each row's templates, and the profiles column goes. */
    template?: string;
    /** The services a template's harness uses for the model. */
    model?: string[];
    /** What the project's proxy said when it could not say how its sign-ins stand. */
    signInError?: string;
    testid?: string;
  } = $props();

  const others = (s: CredentialService) => s.templates.filter((t) => t !== template);
</script>

<div class="table-wrap">
  <table class="table" data-testid={testid}>
    <thead><tr><th>Service</th><th>Credential</th><th>State</th><th>Expires</th><th>Last used</th>{#if template === undefined}<th>Profiles</th>{/if}<th>{template === undefined ? "Templates" : "Shared with templates"}</th></tr></thead>
    <tbody>
      {#each services as s, i (s.name + " " + i)}
        {@const [kind, label] = statePill(s.state)}
        {@const note = stateNote(s, signInError)}
        <tr data-service={s.name} data-state={s.state} data-model={model.includes(s.name) ? "" : undefined}>
          <td class="wrap">
            <b>{s.name}</b>{#if model.includes(s.name)}<span class="chip tag" title="the credential its harness uses for the model">model</span>{/if}
            <div class="muted small" title={s.paths.length ? `only under ${s.paths.join(" ")}` : undefined}>{s.hosts.join(", ")}</div>
          </td>
          <td data-testid="credential" style="white-space:nowrap">
            {#if s.kind === "placeholder" && s.secret}
              {@const ref = secretRef(s.secret)}
              <span title={s.placeholder ? `the agents see the placeholder ${s.placeholder}` : undefined}>{ref.name}</span>{#if ref.vault}<span class="chip tag" title="vault" data-testid="vault"><Icon name="lock" size="sm" />{ref.vault}</span>{/if}
            {:else if s.kind === "oauth"}sign-in
            {:else}<span class="muted">none</span>{/if}
          </td>
          <td class="wrap">
            <Pill {kind} {label} testid="state" />
            {#if note}<div class="muted small" data-testid="state-text">{note}</div>{/if}
          </td>
          <td data-testid="expires">
            {#if s.signIn?.expires}<When at={s.signIn.expires} /><span class="chip tag" title="the project's proxy renews the token before it expires">auto-renews</span>
            {:else}<span class="muted">-</span>{/if}
          </td>
          <td data-testid="last-used"><When at={s.use?.lastUsed} /></td>
          {#if template === undefined}<td>{s.profiles.join(", ")}</td>{/if}
          <td>{#each others(s) as t}<a class="chip" href={href.template(project, t)}>{t}</a> {:else}<span class="muted">none</span>{/each}</td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>

<style>
  .tag { margin-left: var(--space-2); }
  .small { font-size: var(--text-xs); }
  td.wrap { white-space: normal; }
</style>
