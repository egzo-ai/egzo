<script lang="ts">
  import { actorOf } from "../lib/actors";
  import Actor from "../components/Actor.svelte";
  import { api } from "../lib/api";
  import { errorText, refreshSession, toast } from "../lib/app.svelte";
  import { ago, stamp } from "../lib/format";
  import { agentStatus } from "../lib/agentstatus";
  import { highlight, languageOf } from "../lib/highlight";
  import { imageRef, jobResourcesText, jobStateKind, jobStateLabel, mainFileOf } from "../lib/jobs";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import type { JobDetail } from "../lib/types";
  import Icon from "../components/Icon.svelte";
  import Pill from "../components/Pill.svelte";

  // The approval view of one job request (#367): the bundle's files with syntax highlighting, the main command (command[0] the
  // main file), the secret references and services with their descriptions, the image at its digest, the runtime, timeout, resource
  // limits and egress hosts, the requesting agent and its recent requests. Admins and owners approve, deny (with an optional reason) or kill
  // a running job; the decision is bound to the request hash shown here.
  let { project, job }: { project: string; job: string } = $props();

  let detail = $state<JobDetail | null>(null);
  let failure = $state("");
  let busy = $state("");
  let reason = $state("");
  let selected = $state("");

  async function load() {
    try {
      detail = await api.job(project, job);
      failure = "";
    } catch (e) {
      if (!detail) failure = errorText(e);
      else throw e;
    }
  }
  $effect(() => poll(load));

  const mainFile = $derived(mainFileOf(detail?.command ?? []));
  const resourceLimits = $derived(jobResourcesText(detail?.resources));
  const files = $derived(Object.keys(detail?.bundle ?? {}).sort((a, b) => (a === mainFile ? -1 : b === mainFile ? 1 : a.localeCompare(b))));
  $effect(() => {
    if (!detail) return;
    if (!selected || !files.includes(selected)) {
      selected = files.includes(mainFile) ? mainFile : (files[0] ?? "");
    }
  });
  const source = $derived(detail?.bundle && selected ? (detail.bundle[selected] ?? "") : "");
  const language = $derived(languageOf(selected, source));
  const lines = $derived(highlight(source, language));
  const bidiCount = $derived(lines.reduce((n, line) => n + line.filter((t) => t.kind === "bidi").length, 0));
  const serviceLabels = (host: string) =>
    Object.entries(detail?.serviceHosts ?? {}).filter(([, hosts]) => hosts.includes(host)).map(([name]) => name);
  const killReason = $derived(
    detail?.reason && detail.reason !== `killed by ${detail.killedBy ?? ""}` ? detail.reason : "",
  );

  async function approve() {
    if (!detail?.request) return;
    busy = "approve";
    try {
      await api.approveJob(project, job, detail.request);
      toast(`Approved ${detail.template}`);
      await load();
      void refreshSession();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = "";
    }
  }

  async function deny() {
    if (!detail?.request) return;
    busy = "deny";
    try {
      await api.denyJob(project, job, detail.request, reason.trim());
      toast(`Denied ${detail.template}`);
      await load();
      void refreshSession();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = "";
    }
  }

  async function kill() {
    if (!detail?.request) return;
    busy = "kill";
    try {
      await api.killJob(project, job, detail.request);
      toast(`Asked to kill ${detail.template}`);
      await load();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = "";
    }
  }
</script>

<div class="page">
  {#if failure && !detail}
    <div class="banner" data-tone="error" role="alert"><span class="tag">! Job</span><div class="body">{failure}</div></div>
  {:else if !detail}
    <p class="muted">Loading…</p>
  {:else}
    <div class="crumbs muted">
      <a href={href.project(project, "approvals")}>Approvals</a><span aria-hidden="true">›</span><span>{detail.template}</span>
      {#if detail.projectName}<span aria-hidden="true">·</span><span>{detail.projectName}</span>{/if}
    </div>
    <div class="phead">
      <h1 class="h-page">{detail.template}</h1>
      <Pill kind={jobStateKind(detail.state)} label={jobStateLabel(detail.state)} testid="job-state" />
      <span class="grow"></span>
      <time class="muted" title={stamp(detail.created)}>requested {ago(detail.created)}</time>
    </div>

    <div class="layout">
      <div class="col">
        {#if detail.state === "pending"}
          <div class="banner" data-tone="info" role="status">
            <span class="tag">! Waiting</span>
            <div class="body">This request waits until an admin or owner of the project approves or denies it. It does not expire.</div>
          </div>
        {/if}

        {#if detail.canDecide || detail.canKill}
          <section class="card decision">
            <div class="row">
              {#if detail.canDecide}
                <button type="button" class="btn" data-variant="primary" disabled={!!busy} onclick={approve} data-testid="approve-job">Approve</button>
                <div class="deny">
                  <label class="sr-only" for="deny-reason">Reason for denying (optional)</label>
                  <input id="deny-reason" class="input" placeholder="Reason for denying (optional)" bind:value={reason} />
                  <button type="button" class="btn" data-variant="danger" disabled={!!busy} onclick={deny} data-testid="deny-job">Deny</button>
                </div>
              {/if}
              {#if detail.canKill}
                <button type="button" class="btn" data-variant="danger" disabled={!!busy} onclick={kill} data-testid="kill-job"><Icon name="stop" size="sm" /> Kill job</button>
              {/if}
            </div>
            <p class="muted hint">The decision covers exactly the request with hash <code>{detail.request}</code>.</p>
          </section>
        {/if}

        {#if detail.actor || detail.decidedAt}
          <section class="card">
            <h2 class="h-section">Decision</h2>
            <p class="decision-line">
              {detail.state === "denied" ? "Denied" : detail.state === "cancelled" ? "Cancelled" : "Approved"}
              {#if detail.actor} by <b><Actor actor={actorOf(detail.actor, detail.actorName)} /></b>{/if}
              {#if detail.decidedAt} <span class="muted" title={stamp(detail.decidedAt ?? "")}>{ago(detail.decidedAt ?? "")}</span>{/if}
              {#if detail.exit !== undefined} · exit code <b>{detail.exit}</b>{/if}
            </p>
            {#if detail.state === "denied" && detail.deniedReason}<p class="reason" data-testid="job-denied-reason">{detail.deniedReason}</p>{/if}
            {#if detail.outputHash}<p class="muted">Output sha256: <code>{detail.outputHash}</code></p>{/if}
          </section>
        {/if}

        {#if detail.killedBy || detail.killedAt}
          <section class="card">
            <h2 class="h-section">End</h2>
            <p class="decision-line">
              Killed{#if detail.killedBy}{" by "}<b><Actor actor={actorOf(detail.killedBy, detail.killedByName)} /></b>{/if}
              {#if detail.killedAt} <span class="muted" title={stamp(detail.killedAt ?? "")}>{ago(detail.killedAt ?? "")}</span>{/if}
              {#if detail.exit !== undefined && !detail.actor && !detail.decidedAt} · exit code <b>{detail.exit}</b>{/if}
            </p>
            {#if killReason}<p class="reason">{killReason}</p>{/if}
            {#if detail.outputHash}<p class="muted">Output sha256: <code>{detail.outputHash}</code></p>{/if}
          </section>
        {/if}

        <section class="card">
          <h2 class="h-section">Request</h2>
          <dl class="meta">
            <dt>Image</dt>
            <dd><code data-testid="job-image">{imageRef(detail)}</code>{#if detail.image && detail.image !== imageRef(detail)}<span class="muted"> ({detail.image})</span>{/if}</dd>
            <dt>Runtime</dt>
            <dd data-testid="job-runtime">{detail.runtime || "engine default"}</dd>
            <dt>Timeout</dt>
            <dd data-testid="job-timeout">{detail.timeout || "10m"}</dd>
            <dt>Resources</dt>
            <dd data-testid="job-resources">{resourceLimits}</dd>
            <dt>Egress</dt>
            <dd data-testid="job-egress">{detail.egress || "default"}</dd>
            <dt>Description</dt>
            <dd class="request-reason" data-testid="job-description">{detail.description || "—"}</dd>
            <dt>Request hash</dt>
            <dd><code data-testid="job-hash">{detail.request || "—"}</code></dd>
            <dt>Requesting agent</dt>
            <dd>
              <b><Actor actor={{ kind: "agent", id: detail.agent, name: detail.agentName }} {project} /></b>
              {#if detail.activity}{@const st = agentStatus({ running: true, activity: detail.activity, waiting: false })}<Pill kind={st.kind} label={st.label} title={st.title} />{/if}
              {#if detail.status}<span class="status muted">{detail.status}</span>{/if}
            </dd>
          </dl>
        </section>

        <section class="card">
          <h2 class="h-section">Main command</h2>
          <div class="command" data-testid="job-command">
            {#each detail.command as arg, i (i)}
              {#if i === 0}
                <button type="button" class="arg main" title="The main file of the bundle: {mainFile}" onclick={() => detail?.bundle && detail.bundle[mainFile] !== undefined && (selected = mainFile)}>{arg}</button>
              {:else}
                <span class="arg">{arg}</span>
              {/if}
            {/each}
          </div>
          {#if mainFile}<p class="muted hint">Main file: <code>{mainFile}</code> (command[0])</p>{/if}
        </section>

        <section class="card two">
          <div>
            <h2 class="h-section">Secrets</h2>
            {#if detail.secrets?.length}
              <ul class="allow" data-testid="job-secrets">
                {#each detail.secrets as ref (ref)}
                  <li><code>{ref}</code><span class="muted">{detail.secretDescriptions[ref] || "no description"}</span></li>
                {/each}
              </ul>
            {:else}
              <p class="muted">None requested.</p>
            {/if}
          </div>
          <div>
            <h2 class="h-section">Services</h2>
            {#if detail.services?.length}
              <ul class="allow" data-testid="job-services">
                {#each detail.services as name (name)}
                  <li><code>{name}</code><span class="muted">{detail.serviceDescriptions[name] || "no description"}</span></li>
                {/each}
              </ul>
            {:else}
              <p class="muted">None requested.</p>
            {/if}
          </div>
        </section>

        <section class="card">
          <h2 class="h-section">Egress profile {detail.egress || "default"}</h2>
          {#if detail.allowedHosts.length}
            <ul class="hosts" data-testid="job-hosts">
              {#each detail.allowedHosts as host (host)}
                <li>
                  <code>{host}</code>
                  {#if serviceLabels(host).length}<span class="muted">via {serviceLabels(host).join(", ")}</span>{/if}
                </li>
              {/each}
            </ul>
          {:else if detail.specError}
            <p class="field-error" role="alert">The egress hosts could not be read: {detail.specError}</p>
          {:else}
            <p class="muted">The profile allows no host.</p>
          {/if}
          {#if detail.sshServers.length}
            <h3 class="h-section">ssh servers</h3>
            <ul class="allow" data-testid="job-ssh-servers">
              {#each detail.sshServers as server (server.name)}
                <li>
                  <code>{server.name}</code>
                  <span class="muted">ssh {server.user}@{server.host}{#if server.port && server.port !== 22}:{server.port}{/if}</span>
                </li>
              {/each}
            </ul>
          {/if}
        </section>
      </div>

      <div class="col">
        <section class="card">
          <h2 class="h-section">Bundle files</h2>
          {#if !files.length}
            <p class="muted">No bundle files were recorded.</p>
          {:else}
            <div class="bundle" data-testid="bundle">
              <div class="filelist" role="tablist" aria-label="Bundle files">
                {#each files as path (path)}
                  <button type="button" role="tab" class="filebtn" aria-selected={selected === path} onclick={() => (selected = path)} data-file={path}>
                    <span>{path}</span>{#if path === mainFile}<span class="badge" data-tone="accent">main</span>{/if}
                  </button>
                {/each}
              </div>
              <div class="code-head"><b>{selected}</b><span class="muted">{language}</span></div>
              {#if bidiCount}
                <p class="field-error" role="alert" data-testid="bidi">
                  This file holds {bidiCount} {bidiCount === 1 ? "character" : "characters"} that change the direction of text, so it may read otherwise
                  than it is. {bidiCount === 1 ? "It is" : "Each is"} marked where it stands.
                </p>
              {/if}
              <pre class="code" data-testid="job-bundle-code" aria-label="Contents of {selected}">{#each lines as line, i (i)}<span class="line"><span class="ln">{i + 1}</span><span class="src">{#each line as tok, k (k)}{#if "bidi" in tok}<mark class="bidi" title="A character that changes the direction of text">⟨{tok.bidi}⟩</mark>{:else}<span class="tok {tok.kind}">{tok.text}</span>{/if}{/each}</span></span>{/each}</pre>
            </div>
          {/if}
        </section>

        {#if detail.state === "done" || detail.state === "killed" || detail.stdout || detail.stderr || detail.output || detail.outputClipped}
          <section class="card">
            <h2 class="h-section">Output</h2>
            {#if detail.outputClipped}
              <p class="muted" data-testid="job-output-clipped">Each stream was cut at 8 KB; the output sha256 covers all of it.</p>
            {/if}
            {#if detail.stdout}<h3 class="h-section">stdout</h3><pre class="code output" data-testid="job-stdout">{detail.stdout}</pre>{/if}
            {#if detail.stderr}<h3 class="h-section">stderr</h3><pre class="code output" data-testid="job-stderr">{detail.stderr}</pre>{/if}
            {#if !detail.stdout && !detail.stderr && detail.output}<pre class="code output" data-testid="job-output">{detail.output}</pre>{/if}
            {#if !detail.stdout && !detail.stderr && !detail.output}<p class="muted">The job wrote no output.</p>{/if}
            <p class="muted hint">Output is kept as the job wrote it: it can hold a secret the job printed, and only project admins and owners see it.</p>
          </section>
        {/if}

        <section class="card">
          <h2 class="h-section">Recent job requests of {detail.agentName}</h2>
          {#if detail.recentJobs.length}
            <div class="table-wrap">
              <table class="table" data-testid="recent-jobs">
                <thead><tr><th>Job</th><th>State</th><th>Requested</th></tr></thead>
                <tbody>
                  {#each detail.recentJobs as r (r.id)}
                    <tr data-job={r.id} data-current={r.id === detail.id ? "" : undefined}>
                      <td><a class="name" href={href.job(project, r.id)}>{r.template}</a></td>
                      <td><Pill kind={jobStateKind(r.state)} label={jobStateLabel(r.state)} /></td>
                      <td><time class="muted" title={stamp(r.created)}>{ago(r.created)}</time></td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            </div>
          {:else}
            <p class="muted">No earlier requests.</p>
          {/if}
        </section>
      </div>
    </div>
  {/if}
</div>

<style>
  .crumbs { display: flex; flex-wrap: wrap; gap: var(--space-2); font-size: var(--text-xs); margin-bottom: var(--space-2); }
  .phead { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-3); margin-bottom: var(--space-4); }
  .grow { flex: 1; }
  .layout { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.15fr); gap: var(--space-4); align-items: start; }
  @media (max-width: 900px) { .layout { grid-template-columns: minmax(0, 1fr); } }
  .col { display: grid; gap: var(--space-4); min-width: 0; }
  .card { display: grid; gap: var(--space-3); padding: var(--space-3) var(--space-4); background: var(--surface-1); border: 1px solid var(--border); border-radius: var(--radius-2); min-width: 0; }
  .card > * { min-width: 0; }
  .card.two { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: var(--space-4); }
  @media (max-width: 620px) { .card.two { grid-template-columns: minmax(0, 1fr); } }
  .row { display: flex; flex-wrap: wrap; gap: var(--space-2); align-items: center; width: 100%; min-width: 0; }
  .deny { display: flex; gap: var(--space-2); flex: 1 1 280px; min-width: 0; max-width: 100%; }
  .deny .input { flex: 1 1 8rem; width: 0; min-width: 0; }
  .decision .row { align-items: center; }
  .decision-line { margin: 0; font-size: var(--text-sm); display: flex; flex-wrap: wrap; gap: var(--space-2); align-items: center; }
  .reason { margin: 0; font-size: var(--text-sm); white-space: pre-wrap; overflow-wrap: anywhere; padding: var(--space-2) var(--space-3); background: var(--surface-2); border-radius: var(--radius-1); }
  .request-reason { white-space: pre-wrap; overflow-wrap: anywhere; }
  .output { max-height: 360px; padding: var(--space-2) var(--space-3); border: 1px solid var(--border); border-radius: var(--radius-1); background: var(--surface-2); }
  .meta { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: var(--space-2) var(--space-4); margin: 0; font-size: var(--text-sm); }
  .meta dt { color: var(--text-3); }
  .meta dd { margin: 0; overflow-wrap: anywhere; display: flex; flex-wrap: wrap; gap: var(--space-2); align-items: center; }
  .meta code { overflow-wrap: anywhere; white-space: normal; }
  .status { max-width: 60ch; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .command { display: flex; flex-wrap: wrap; gap: var(--space-1); padding: var(--space-2); background: var(--surface-2); border: 1px solid var(--border); border-radius: var(--radius-1); font-family: var(--font-mono); font-size: var(--text-sm); }
  .arg { padding: 1px var(--space-1); border-radius: var(--radius-1); white-space: pre-wrap; overflow-wrap: anywhere; }
  button.arg { font: inherit; color: var(--accent-text); background: var(--accent-soft); border: 1px solid var(--accent-line); cursor: pointer; }
  .hint { margin: 0; font-size: var(--text-xs); }
  .allow, .hosts { list-style: none; margin: 0; padding: 0; display: grid; gap: var(--space-2); font-size: var(--text-sm); }
  .allow li { display: grid; gap: 2px; }
  .allow code { justify-self: start; }
  .hosts { display: flex; flex-wrap: wrap; gap: var(--space-2); }
  .bundle { display: grid; grid-template-columns: minmax(120px, 180px) minmax(0, 1fr); border: 1px solid var(--border); border-radius: var(--radius-2); overflow: hidden; min-width: 0; }
  @media (max-width: 620px) { .bundle { grid-template-columns: minmax(0, 1fr); } .filelist { border-right: 0 !important; border-bottom: 1px solid var(--border); max-height: 160px; } }
  .filelist { display: flex; flex-direction: column; background: var(--surface-2); border-right: 1px solid var(--border); overflow: auto; max-height: 560px; }
  .filebtn { display: flex; align-items: center; justify-content: space-between; gap: var(--space-2); width: 100%; text-align: left; font: inherit; font-size: var(--text-xs); color: var(--text-2); background: transparent; border: 0; padding: var(--space-2); cursor: pointer; overflow-wrap: anywhere; }
  .filebtn:hover { color: var(--text); background: var(--surface-3); }
  .filebtn[aria-selected="true"] { color: var(--text); background: var(--surface-1); box-shadow: inset 2px 0 0 var(--accent); }
  .code-head { display: flex; align-items: center; justify-content: space-between; gap: var(--space-2); padding: var(--space-2) var(--space-3); border-bottom: 1px solid var(--border); background: var(--surface-1); font-size: var(--text-xs); }
  .code { grid-column: 1 / -1; }
  @media (min-width: 621px) { .code { grid-column: 2; } .code-head { grid-column: 2; } .bundle { grid-template-rows: auto 1fr; } .filelist { grid-row: 1 / span 2; } }
  .code { margin: 0; padding: var(--space-2) 0; background: var(--surface-1); font-family: var(--font-mono); font-size: var(--text-xs); line-height: 1.55; overflow: auto; max-height: 520px; tab-size: 4; }
  .line { display: flex; min-width: max-content; }
  .ln { flex: none; width: 3.5em; padding-right: var(--space-3); text-align: right; color: var(--text-3); user-select: none; }
  .src { white-space: pre; padding-right: var(--space-3); }
  .code mark.bidi { background: var(--status-error-soft); color: var(--status-error); border-radius: 2px; padding: 0 2px; }
  .tok.kw { color: var(--term-blue); font-weight: var(--weight-bold); }
  .tok.str { color: var(--term-green); }
  .tok.com { color: var(--text-3); font-style: italic; }
  .tok.num { color: var(--term-yellow); }
  .tok.key { color: var(--term-cyan); }
  .tok.var { color: var(--term-magenta); }
  .tok.fn { color: var(--term-bright-blue, var(--term-blue)); }
</style>
