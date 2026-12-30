<script lang="ts">
  import { api } from "../lib/api";
  import { app, errorText, refreshSession, seesLinks, toast } from "../lib/app.svelte";
  import { copyText } from "../lib/clipboard";
  import { authLabel, authsOf, blanks, defaultModel, envFile, harnesses, harnessNames, newSecretKey, pieces, projectFile, providerLabel, validName, validRepo, writeCommand, type FirstProject } from "../lib/firstproject";
  import { href } from "../lib/router.svelte";
  import type { NewLinkCode } from "../lib/types";
  import When from "../components/When.svelte";

  let form = $state<FirstProject>({ harness: "opencode", provider: "free", auth: "", model: "", name: "my-project", repo: "", token: false });
  // it stays in this page: the hub never gets it
  const secretKey = newSecretKey();

  const auths = $derived(authsOf(form.harness, form.provider));
  const nameOk = $derived(validName(form.name.trim()));
  const repoOk = $derived(validRepo(form.repo.trim()));
  // the files stay valid while a field is not
  const shown = $derived({ ...form, model: form.model.trim(), name: nameOk ? form.name.trim() : "my-project", repo: repoOk ? form.repo.trim() : "" });
  const yaml = $derived(projectFile(shown, app.account.hub));
  const env = $derived(envFile(shown, secretKey));
  const toFill = $derived(blanks(env));

  function pickHarness() {
    form.provider = harnesses[form.harness].providers[0]!;
    pickProvider();
  }
  function pickProvider() {
    form.auth = authsOf(form.harness, form.provider)[0] ?? "";
    form.model = "";
  }

  let made = $state<NewLinkCode | null>(null);
  let before: string[] = [];
  let busy = $state(false);
  // the project that linked since the code was made
  const linked = $derived(made ? app.projects.find((p) => !before.includes(p.id)) : undefined);

  async function makeCode() {
    busy = true;
    try {
      before = app.projects.map((p) => p.id);
      made = await api.createLinkCode();
      await refreshSession();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      busy = false;
    }
  }

  async function copy(text: string) {
    if (await copyText(text)) toast("Copied");
    else toast("Could not copy: select the text instead", "error");
  }

  const install = "curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | sh\negzo system check";
  const folder = $derived(`mkdir ${shown.name} && cd ${shown.name}`);
  const start = "egzo project up\negzo project register";
</script>

{#snippet commands(title: string, text: string, note = "")}
  <div class="sh"><h2>{title}</h2>{#if note}<span class="muted">{note}</span>{/if}<span class="grow"></span>
    <button class="btn" data-size="sm" aria-label="Copy: {title}" onclick={() => copy(text + "\n")}>Copy</button></div>
  <pre>{text}</pre>
{/snippet}

{#snippet file(name: string, text: string)}
  <div class="sh"><h2>{name}</h2>{#if name === ".env" && toFill}<span class="badge" data-tone="accent" data-testid="to-fill">{toFill} to fill in</span>{/if}<span class="grow"></span>
    <button class="btn" data-size="sm" title="Copy a shell command that writes the file" aria-label="Copy the command that writes {name}" onclick={() => copy(writeCommand(name, text))}>Command</button>
    <button class="btn" data-size="sm" aria-label="Copy {name}" onclick={() => copy(text)}>Copy</button></div>
  <pre data-testid="file-{name}">{#each pieces(text) as p}{#if p.kind === "blank"}<span class="fill">{p.text}</span>{:else if p.kind === "comment"}<span class="comment">{p.text}</span>{:else}{p.text}{/if}{/each}</pre>
{/snippet}

<div class="page">
  <nav class="crumbs" aria-label="Breadcrumb"><a href={href.home()}>Projects</a> / New</nav>
  <div class="phead"><h1 class="h-page">New project</h1></div>

  {#if !seesLinks()}
    <p class="muted">You cannot link projects to this hub.</p>
  {:else}
    <div class="cols">
      <form onsubmit={(e) => e.preventDefault()} data-testid="new-project">
        <fieldset class="harness"><legend>Harness</legend>
          {#each harnessNames as h (h)}<label><input type="radio" name="harness" value={h} bind:group={form.harness} onchange={pickHarness} />{harnesses[h].label}</label>{/each}
        </fieldset>
        <div class="field"><label for="np-provider">Model provider</label>
          <select id="np-provider" class="select" bind:value={form.provider} onchange={pickProvider}>{#each harnesses[form.harness].providers as p (p)}<option value={p}>{providerLabel(p)}</option>{/each}</select></div>
        {#if auths.length > 1}
          <div class="field"><label for="np-auth">Credential</label>
            <select id="np-auth" class="select" bind:value={form.auth}>{#each auths as a (a)}<option value={a}>{authLabel[a]}</option>{/each}</select></div>
        {/if}
        {#if form.provider !== "free"}
          <div class="field"><label for="np-model">Model&nbsp;<span class="muted">(optional)</span></label>
            <input id="np-model" class="input" bind:value={form.model} placeholder={defaultModel(form.provider) || "default"} autocomplete="off" autocapitalize="off" spellcheck="false" /></div>
        {/if}
        <div class="field"><label for="np-name">Project name</label>
          <input id="np-name" class="input" bind:value={form.name} maxlength="63" autocomplete="off" autocapitalize="off" spellcheck="false" aria-invalid={nameOk ? undefined : "true"} aria-describedby={nameOk ? undefined : "np-name-error"} />
          {#if !nameOk}<span class="field-error" id="np-name-error" role="alert">Lowercase letters, digits, - and _</span>{/if}</div>
        <details><summary>More</summary><div>
          <div class="field"><label for="np-repo">Git repository&nbsp;<span class="muted">(optional)</span></label>
            <input id="np-repo" class="input" bind:value={form.repo} placeholder="https://github.com/you/repo.git" autocomplete="off" autocapitalize="off" spellcheck="false" aria-invalid={repoOk ? undefined : "true"} aria-describedby={repoOk ? undefined : "np-repo-error"} />
            {#if !repoOk}<span class="field-error" id="np-repo-error" role="alert">An https:// address, without credentials</span>{/if}</div>
          <label class="check" title="Adds a GitHub token to .env"><input type="checkbox" bind:checked={form.token} disabled={!form.repo.trim()} /> Private, or agents push</label>
        </div></details>
      </form>

      <ol class="steps">
        <li><div class="step">{@render commands("Install egzo", install, "Linux, WSL2")}</div></li>
        <li><div class="step">{@render commands("Make a folder", folder)}</div></li>
        <li><div class="step">{@render file("egzo.yaml", yaml)}</div></li>
        <li><div class="step">{@render file(".env", env)}</div></li>
        <li><div class="step">
          {@render commands("Start and link", start)}
          <div class="link" aria-live="polite">
            {#if linked}
              <span class="pill" data-s="running" data-testid="linked">linked</span><a href={href.project(linked.id)}>{linked.name}</a>
              <a class="btn" data-variant="primary" href={href.spawn(linked.id)}>Spawn agent</a>
              {#if form.auth === "oauth"}<span class="muted">then, in its terminal: {form.harness === "codex" ? "Sign in with Device Code" : "/login"}</span>{/if}
            {:else if made}
              <code data-testid="link-code">{made.code}</code><button class="btn" data-size="sm" aria-label="Copy the link code" onclick={() => copy(made!.code)}>Copy</button>
              <span class="muted">expires <When at={made.expiresAt} /></span><span class="pill" data-s="starting">waiting for project</span>
            {:else}
              <button class="btn" data-variant="primary" disabled={busy || !app.account.canLink} title={app.account.canLink ? undefined : "You have no project left in your quota"} onclick={makeCode}>Get link code</button><span class="muted">asked by <code>register</code></span>
            {/if}
          </div>
        </div></li>
      </ol>
    </div>
  {/if}
</div>

<style>
  .cols { display: grid; grid-template-columns: 300px minmax(0, 1fr); gap: var(--space-6); align-items: start; }
  form { display: grid; gap: var(--space-4); position: sticky; top: var(--space-4); }
  .harness { display: grid; grid-template-columns: 1fr 1fr; gap: var(--space-2); border: 0; padding: 0; margin: 0; }
  .harness legend { font-size: var(--text-xs); color: var(--text-2); font-weight: var(--weight-medium); padding: 0 0 var(--space-1); }
  .harness label { display: flex; gap: var(--space-2); align-items: center; height: 40px; padding: 0 var(--space-3); border: 1px solid var(--border-strong); border-radius: var(--radius-2); cursor: pointer; white-space: nowrap; }
  .harness label:has(:checked) { border-color: var(--accent); box-shadow: inset 0 0 0 1px var(--accent); background: var(--accent-soft); }
  .harness label:focus-within { outline: 2px solid var(--focus); outline-offset: 2px; }
  input[type="radio"], input[type="checkbox"] { accent-color: var(--accent); margin: 0; }
  summary { cursor: pointer; font-size: var(--text-xs); color: var(--text-2); }
  details > div { display: grid; gap: var(--space-3); }
  .check { display: flex; gap: var(--space-2); align-items: center; font-size: var(--text-sm); }
  .steps { list-style: none; margin: 0; padding: 0; display: grid; gap: var(--space-5); counter-reset: step; }
  .steps > li { counter-increment: step; display: grid; grid-template-columns: 28px minmax(0, 1fr); gap: 0 var(--space-3); }
  .steps > li::before { content: counter(step); width: 24px; height: 24px; display: grid; place-items: center; border: 1px solid var(--border-strong); border-radius: var(--radius-1); font-size: var(--text-xs); color: var(--text-2); }
  .step { display: grid; gap: var(--space-2); min-width: 0; }
  .sh { display: flex; align-items: center; gap: var(--space-2); min-height: 24px; flex-wrap: wrap; }
  .sh .grow { flex: 1; }
  .sh h2 { font-size: var(--text-md); margin: 0; font-weight: var(--weight-bold); }
  .step pre { margin: 0; padding: var(--space-3); background: var(--term-bg); color: var(--term-fg); border: 1px solid var(--border); border-radius: var(--radius-2); font-family: var(--font-mono); font-size: 12.5px; line-height: 1.55; overflow-x: auto; }
  .comment { opacity: .6; }
  .fill { background: var(--accent); color: var(--on-accent); padding: 0 6px; border-radius: 2px; font-weight: var(--weight-bold); user-select: none; }
  .link { display: flex; flex-wrap: wrap; gap: var(--space-3); align-items: center; min-height: 32px; }
  @media (max-width: 1000px) {
    .cols { grid-template-columns: minmax(0, 1fr); }
    form { position: static; max-width: 560px; }
  }
</style>
