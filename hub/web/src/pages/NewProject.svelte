<script lang="ts">
  import { api, ApiError } from "../lib/api";
  import { app, errorText, refreshProjects, refreshSession, seesLinks, toast } from "../lib/app.svelte";
  import { copyText } from "../lib/clipboard";
  import { authLabel, authsOf, blanks, defaultModel, envFile, harnesses, harnessNames, newSecretKey, pieces, projectFile, providerLabel, providerPrefix, validModel, validName, type FirstProject } from "../lib/firstproject";
  import { poll } from "../lib/live";
  import { href } from "../lib/router.svelte";
  import type { NewLinkCode } from "../lib/types";
  import When from "../components/When.svelte";

  let form = $state<FirstProject>({ harness: "opencode", provider: "free", auth: "", model: "", name: "my-project" });
  // it stays in this page: the hub never gets it
  const secretKey = newSecretKey();

  const auths = $derived(authsOf(form.harness, form.provider));
  const nameOk = $derived(validName(form.name.trim()));
  const model = $derived({ harness: form.harness, provider: form.provider, model: form.model.trim() });
  const modelOk = $derived(validModel(model));
  // the files stay valid while a field is not
  const shown = $derived({ ...form, model: modelOk ? model.model : "", name: nameOk ? form.name.trim() : "my-project" });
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
  let busy = $state(false);
  // the project that registered with this page's code: others may link to the hub meanwhile
  let registered = $state("");
  let expired = $state(false);
  const linked = $derived(app.projects.find((p) => p.id === registered));
  $effect(() => {
    if (!made) return;
    const { id } = made;
    return poll(async () => {
      try {
        const project = await api.linkCodeProject(id);
        if (!project || made?.id !== id) return;
        await refreshProjects();
        if (made?.id !== id || !app.projects.some((p) => p.id === project)) return; // asked again: the list may not have loaded
        registered = project;
        made = null; // it is used: nothing shows it again
      } catch (e) {
        if (!(e instanceof ApiError && e.status === 404) || made?.id !== id) return;
        made = null;
        expired = true;
      }
    });
  });

  async function makeCode() {
    busy = true;
    try {
      made = await api.createLinkCode();
      expired = false;
      registered = "";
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
            <input id="np-model" class="input" bind:value={form.model} placeholder={defaultModel(form.provider) || "default"} autocomplete="off" autocapitalize="off" spellcheck="false" aria-invalid={modelOk ? undefined : "true"} aria-describedby={modelOk ? undefined : "np-model-error"} />
            {#if !modelOk}<span class="field-error" id="np-model-error" role="alert">{providerPrefix(model) ? `Without ${providerPrefix(model)}` : "No spaces"}</span>{/if}</div>
        {/if}
        <div class="field"><label for="np-name">Project name</label>
          <input id="np-name" class="input" bind:value={form.name} maxlength="63" autocomplete="off" autocapitalize="off" spellcheck="false" aria-invalid={nameOk ? undefined : "true"} aria-describedby={nameOk ? undefined : "np-name-error"} />
          {#if !nameOk}<span class="field-error" id="np-name-error" role="alert">Lowercase letters, digits, - and _</span>{/if}</div>
      </form>

      <ol class="steps">
        <li><div class="step">{@render commands("Install egzo", install, "Linux, WSL2")}</div></li>
        <li><div class="step">{@render commands("Make a folder", folder)}</div></li>
        <li><div class="step">{@render file("egzo.yaml", yaml)}</div></li>
        <li><div class="step">{@render file(".env", env)}</div></li>
        <li><div class="step">
          {@render commands("Start and link", start)}
          {#if !made}<p class="ask"><code>egzo project register</code> will ask for a link code. Click below to generate it.</p>{/if}
          <div class="link" aria-live="polite">
            {#if linked}
              <span class="pill" data-s="running" data-testid="linked">linked</span><a href={href.project(linked.id)}>{linked.name}</a>
              {#if form.auth === "oauth"}<span class="muted">in the agent's terminal: {form.harness === "codex" ? "Sign in with Device Code" : "/login"}</span>{/if}
            {:else if made}
              <code data-testid="link-code">{made.code}</code><button class="btn" data-size="sm" aria-label="Copy the link code" onclick={() => copy(made!.code)}>Copy</button>
              <span class="muted">expires <When at={made.expiresAt} /></span><span class="pill" data-s="starting">waiting for project</span>
            {:else}
              <button class="btn" data-variant="primary" disabled={busy || !app.account.canLink} title={app.account.canLink ? undefined : "You have no project left in your quota"} onclick={makeCode}>Get link code</button>{#if expired}<span class="muted" data-testid="expired">code no longer valid</span>{/if}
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
  input[type="radio"] { accent-color: var(--accent); margin: 0; }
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
  .ask { margin: var(--space-1) 0 0; font-size: var(--text-sm); }
  .link { display: flex; flex-wrap: wrap; gap: var(--space-3); align-items: center; min-height: 32px; }
  @media (max-width: 1000px) {
    .cols { grid-template-columns: minmax(0, 1fr); }
    form { position: static; max-width: 560px; }
  }
</style>
