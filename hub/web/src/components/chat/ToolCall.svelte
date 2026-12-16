<script lang="ts">
  // One tool call of a turn: a row saying what it does and how it went, which opens on what it was called with and what it gave back.
  import type { ToolView } from "../../lib/richchat";
  import Markdown from "./Markdown.svelte";

  // onConfirm, when given, answers a tool that waits for the person's approval: it runs (true) or is denied (false)
  let { tool, onConfirm }: { tool: ToolView; onConfirm?: (approved: boolean) => void } = $props();
  let answered = $state(false);
  $effect(() => {
    if (!tool.confirm) answered = false;
  });
  function confirm(approved: boolean) {
    if (answered || !onConfirm) return;
    answered = true;
    onConfirm(approved);
  }
  // a long output shows its end: the part that says how it went
  const maxLines = 40;
  let full = $state(false);
  const lines = $derived(tool.output.split("\n"));
  const output = $derived(full || lines.length <= maxLines ? tool.output : lines.slice(-maxLines).join("\n"));
  const said = $derived(tool.said && tool.said !== tool.display ? tool.said : "");
  const label: Record<ToolView["status"], string> = { preparing: "preparing", waiting: "waiting", running: "running", done: "done", failed: "failed", cancelled: "cancelled" };
  const hasDetails = $derived(!!(tool.command || tool.input || tool.output || tool.error || tool.note));
</script>

<details class="tool" data-status={tool.status} data-testid="tool">
  <summary aria-label="{tool.display}{said ? ': ' + said : ''} ({label[tool.status]})">
    <span class="glyph" aria-hidden="true"></span>
    <span class="name" title={tool.display}>{tool.display}</span>
    {#if said}<span class="said" title={said}><Markdown source={said} inline /></span>{/if}
    {#if tool.status === "failed" || tool.status === "waiting" || tool.status === "cancelled"}<span class="tag">{label[tool.status]}</span>{/if}
  </summary>
  <div class="body">
    {#if tool.note}<p class="note">{tool.note}</p>{/if}
    {#if tool.command}
      <div class="block"><div class="label">Command</div><pre class="io" data-testid="tool-command">$ {tool.command}</pre></div>
    {:else if tool.input}
      <div class="block"><div class="label">Input</div><pre class="io wrap" data-testid="tool-input">{tool.input}</pre></div>
    {/if}
    {#if tool.error}
      <div class="block"><div class="label">Error</div><pre class="io err wrap" data-testid="tool-error">{tool.error}</pre></div>
    {/if}
    {#if tool.output}
      <div class="block">
        <div class="label">Output{#if lines.length > maxLines && !full}<span class="dim"> · last {maxLines} of {lines.length} lines</span>{/if}{#if lines.length > maxLines}<button type="button" class="more" onclick={() => (full = !full)}>{full ? "Show the end only" : "Show all"}</button>{/if}</div>
        <pre class="io" data-testid="tool-output">{output}</pre>
      </div>
    {/if}
    {#if !hasDetails}<p class="note">{tool.status === "running" || tool.status === "preparing" ? "Nothing yet." : "No details."}</p>{/if}
  </div>
</details>
{#if tool.confirm}
  <div class="approve" data-testid="tool-approval">
    <span class="ask">{tool.note || "It waits for your approval."}</span>
    {#if onConfirm}
      <button type="button" class="yes" onclick={() => confirm(true)} disabled={answered}>Approve</button>
      <button type="button" class="no" onclick={() => confirm(false)} disabled={answered}>Deny</button>
    {:else}
      <span class="dim">The person operating the agent approves it.</span>
    {/if}
  </div>
{/if}

<style>
  .approve { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 4px 0 6px 36px; padding: 8px 12px; border-radius: 10px; background: var(--status-waiting-soft); border: 1px solid color-mix(in srgb, var(--status-waiting) 45%, transparent); font-size: 14px; }
  .approve .ask { flex: 1 1 12em; color: var(--text); }
  .approve button { font: inherit; font-size: 14px; padding: 6px 14px; border-radius: 10px; cursor: pointer; border: 1px solid var(--border-strong); background: var(--card); color: var(--text); }
  .approve .yes { background: var(--accent); border-color: var(--accent); color: var(--accent-contrast, #fff); }
  .approve button:disabled { opacity: 0.55; cursor: default; }
  .tool { border: 0; padding: 0; display: block; font-size: 14px; min-width: 0; max-width: 100%; }
  .tool > summary { list-style: none; display: flex; align-items: center; gap: 10px; padding: 6px 8px; border-radius: 8px; color: var(--text-2); font-size: 14px; min-width: 0; cursor: pointer; }
  .tool > summary::-webkit-details-marker { display: none; }
  .tool > summary:hover { background: var(--surface-2); color: var(--text); }
  .tool[open] > summary { margin-bottom: 0; background: var(--surface-2); }
  .glyph { position: relative; flex: none; width: 18px; height: 18px; box-sizing: border-box; border-radius: 50%; display: grid; place-items: center; font-size: 11px; font-weight: 700; line-height: 1; color: var(--status-running); background: var(--status-running-soft); transition: background-color 180ms ease, color 180ms ease; }
  .glyph::before { content: "✓"; display: block; transition: opacity 150ms ease 35ms, transform 200ms cubic-bezier(0.2, 0.8, 0.2, 1) 35ms; }
  .glyph::after { content: ""; position: absolute; inset: 1px; border-radius: 50%; border: 2px solid var(--border-strong); border-top-color: var(--accent); opacity: 0; pointer-events: none; animation: rot 0.9s linear infinite paused; transition: opacity 160ms ease; }
  .tool[data-status="running"] .glyph, .tool[data-status="preparing"] .glyph { background: transparent; color: transparent; }
  .tool[data-status="running"] .glyph::before, .tool[data-status="preparing"] .glyph::before { content: ""; opacity: 0; transform: scale(0.45) rotate(-35deg); transition: opacity 80ms ease, transform 80ms ease; }
  .tool[data-status="running"] .glyph::after, .tool[data-status="preparing"] .glyph::after { opacity: 1; animation-play-state: running; }
  .tool[data-status="failed"] .glyph { color: var(--status-error); background: var(--status-error-soft); }
  .tool[data-status="failed"] .glyph::before { content: "✕"; }
  .tool[data-status="cancelled"] .glyph { color: var(--text-3); background: var(--surface-3); }
  .tool[data-status="cancelled"] .glyph::before { content: "–"; }
  .tool[data-status="waiting"] .glyph { color: var(--status-waiting); background: var(--status-waiting-soft); }
  .tool[data-status="waiting"] .glyph::before { content: "?"; }
  /* one fixed name column for every tool (longest known name: "Search content"), so the arguments all start at the same x */
  .name { flex: 0 0 15ch; width: 15ch; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text); font-family: var(--font-mono); font-size: 13px; font-weight: 500; line-height: 1.4; }
  .said { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text-2); }
  .said :global(code) { font-size: 12.5px; }
  .tag { flex: none; margin-left: auto; font-size: 12px; color: var(--text-3); }
  .tool[data-status="failed"] .tag { color: var(--status-error); }
  .tool[data-status="waiting"] .tag { color: var(--status-waiting); }
  .body { display: grid; grid-template-columns: minmax(0, 1fr); gap: 10px; margin: 8px 8px 12px 36px; min-width: 0; max-width: 100%; }
  .block { display: grid; grid-template-columns: minmax(0, 1fr); gap: 4px; min-width: 0; }
  .label { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px; font-size: 12px; font-weight: 600; color: var(--text-3); text-transform: uppercase; letter-spacing: 0.04em; }
  .dim { font-weight: 400; text-transform: none; letter-spacing: 0; }
  .io { margin: 0; min-width: 0; max-width: 100%; max-height: 26em; overflow-x: auto; overflow-y: auto; background: var(--bg); border: 1px solid var(--border); border-radius: 10px; padding: 10px 12px; white-space: pre; overflow-wrap: normal; word-break: normal; font-family: var(--font-mono); font-size: 12.5px; line-height: 1.55; color: var(--text); }
  .io.wrap { white-space: pre-wrap; overflow-wrap: anywhere; overflow-x: hidden; }
  .io.err { color: var(--status-error); }
  .note { margin: 0; color: var(--text-3); font-size: 13.5px; }
  .more { margin-left: auto; font: inherit; font-size: 12px; font-weight: 500; text-transform: none; letter-spacing: 0; color: var(--text-2); background: none; border: 0; padding: 0; cursor: pointer; text-decoration: underline; }
  @keyframes rot { to { transform: rotate(360deg); } }
  @media (prefers-reduced-motion: reduce) { .glyph, .glyph::before, .glyph::after { transition: none !important; } .glyph::after { animation: none !important; } }
  @media (max-width: 720px) { .body { margin-left: 8px; } }
</style>
