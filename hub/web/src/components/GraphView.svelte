<script lang="ts">
  import Actor from "./Actor.svelte";
  import { actorOf } from "../lib/actors";
  import { stratify, tree } from "d3-hierarchy";
  import { untrack } from "svelte";
  import { api } from "../lib/api";
  import { errorText } from "../lib/app.svelte";
  import { agentStatus } from "../lib/agentstatus";
  import StatusDot from "./StatusDot.svelte";
  import { delegations, lines, pickParents, type Line } from "../lib/hierarchy";
  import { poll } from "../lib/live";
  import { href, navigate } from "../lib/router.svelte";
  import type { Graph, Template } from "../lib/types";
  import Icon from "./Icon.svelte";
  import Pill from "./Pill.svelte";
  import When from "./When.svelte";

  // The project as an org chart (docs/hub.md, "Graph"): people on top, each agent under who asks it the most (lib/hierarchy.ts), the
  // other messages as arcs, and the hosts each agent reaches on its card. An envelope on an agent's card says it waits on your answer; its
  // hover card says its status line. The list shows the same.
  let { project, templates }: { project: string; templates: Template[] | null } = $props();

  const CW = 180, CH = 46, CHIP = 15, GAP = 20, ROOT = "\u0000";
  let graph = $state<Graph | null>(null);
  let failure = $state("");
  let parents = $state(new Map<string, string>());
  let showArcs = $state(true);
  let showNet = $state(false);
  let asList = $state(false);
  let focused = $state<string | null>(null);
  let pulses = $state<{ id: number; d: string; back: boolean; tree: boolean }[]>([]);
  let sent = new Map<string, number>(); // messages from\nto, at the last poll: what grew since is pulsed
  let pulseId = 0;

  $effect(() =>
    poll(async () => {
      try {
        const g = await api.graph(project);
        const nodes = new Set([...g.people.map((p) => p.id), ...g.agents.map((a) => "agent:" + a.id)]);
        const fallback = new Map(g.agents.map((a) => ["agent:" + a.id, nodes.has(a.spawnedBy) ? a.spawnedBy : (a.principal ?? "")]));
        const root = (g.people.find((p) => p.role === "owner") ?? g.people[0])?.id ?? ROOT;
        parents = pickParents([...fallback.keys()], nodes, fallback, delegations(g.messages), parents, root);
        graph = g;
        failure = "";
        pulse(g);
      } catch (e) {
        failure = errorText(e);
        throw e;
      }
    }),
  );

  const isAgent = (id: string) => id.startsWith("agent:");
  const nameOf = (id: string) => (isAgent(id) ? (graph?.agents.find((a) => a.id === id.slice(6))?.name ?? id.slice(6)) : (graph?.people.find((p) => p.id === id)?.name ?? id));
  const harness = (template: string) => templates?.find((t) => t.name === template)?.harness;
  const hostsOf = (agent: string) =>
    (graph?.hosts ?? []).filter((h) => h.agent === agent).sort((a, b) => b.conns + b.denied - a.conns - a.denied).slice(0, 3);

  type Card = { id: string; label: string; sub: string; person: boolean; kind: string; chips: Graph["hosts"]; agent?: Graph["agents"][number] };
  const cards = $derived.by((): Card[] => {
    if (!graph) return [];
    const people = graph.people.map((p) => ({ id: p.id, label: p.name, sub: p.role || (p.id === "operator" ? "the CLI" : "person"), person: true, kind: "", chips: [] }));
    const agents = graph.agents.map((a) => ({ id: "agent:" + a.id, label: a.name, sub: [a.template, harness(a.template)].filter(Boolean).join(" · "), person: false,
      kind: agentStatus(a).kind, chips: showNet ? hostsOf(a.id) : [], agent: a }));
    return [...people, ...agents];
  });
  // the app's face is monospace: a text longer than the card is cut
  const fit = (s: string, chars: number) => (s.length > chars ? s.slice(0, chars - 1) + "…" : s);
  const height = (c: Card) => CH + (c.chips.length ? c.chips.length * CHIP + 4 : 0);

  // the tidy tree under a root nobody sees: its children are the people, and agents whose parent is not in the chart
  const layout = $derived.by(() => {
    const ids = new Set(cards.map((c) => c.id));
    const level = Math.max(CH, ...cards.map(height)) + 48;
    const root = stratify<{ id: string; parent?: string }>().id((d) => d.id).parentId((d) => d.parent)([
      { id: ROOT }, ...cards.map((c) => ({ id: c.id, parent: !c.person && ids.has(parents.get(c.id) ?? "") ? parents.get(c.id) : ROOT })),
    ]);
    tree<{ id: string }>().nodeSize([CW + GAP, level]).separation((a, b) => (a.parent === b.parent ? 1 : 1.15))(root);
    const at = new Map(root.descendants().filter((d) => d.id !== ROOT).map((d) => [d.id!, { x: d.x!, y: d.y! - level }]));
    const xs = [...at.values()].map((p) => p.x), ys = [...at.values()].map((p) => p.y);
    const box = [Math.min(0, ...xs) - CW / 2 - 8, -8, Math.max(0, ...xs) - Math.min(0, ...xs) + CW + 16, Math.max(0, ...ys) + Math.max(CH, ...cards.map(height)) + 16];
    return { at, box };
  });

  // cards glide to where the layout puts them; a new one comes out of its parent
  let pos = $state(new Map<string, { x: number; y: number }>());
  const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
  $effect(() => {
    const target = layout.at;
    const from = untrack(() => new Map([...target].map(([id, p]) => [id, pos.get(id) ?? pos.get(parents.get(id) ?? "") ?? p])));
    const t0 = performance.now();
    let frame = 0;
    const step = (now: number) => {
      const t = still ? 1 : Math.min(1, (now - t0) / 600), e = t < 0.5 ? 4 * t * t * t : 1 - (-2 * t + 2) ** 3 / 2;
      pos = new Map([...target].map(([id, p]) => [id, { x: from.get(id)!.x + (p.x - from.get(id)!.x) * e, y: from.get(id)!.y + (p.y - from.get(id)!.y) * e }]));
      if (t < 1) frame = requestAnimationFrame(step);
    };
    frame = requestAnimationFrame(step);
    return () => cancelAnimationFrame(frame);
  });

  const drawn = $derived((graph ? lines(graph.messages, parents) : []).filter((l) => pos.has(l.a) && pos.has(l.b)));
  const cardOf = (id: string) => cards.find((c) => c.id === id);
  function path(l: Line): string {
    const s = pos.get(l.a)!, t = pos.get(l.b)!, hs = height(cardOf(l.a)!), ht = height(cardOf(l.b)!);
    if (l.tree) {
      const y1 = s.y + hs, m = (y1 + t.y) / 2;
      return `M${s.x},${y1}V${m}H${t.x}V${t.y}`;
    }
    const ay = s.y + hs / 2, by = t.y + ht / 2, dx = t.x - s.x, dy = by - ay, len = Math.hypot(dx, dy) || 1, bend = Math.min(80, len * 0.35);
    return `M${s.x},${ay}Q${(s.x + t.x) / 2 - (dy / len) * bend},${(ay + by) / 2 + (dx / len) * bend} ${t.x},${by}`;
  }
  const width = (l: Line) => (l.tree ? 1.2 + Math.sqrt(l.count || 1) * 0.45 : 0.8 + Math.sqrt(l.count) * 0.25);

  // a dot runs along each line that carried a new message since the last poll, from its sender
  function pulse(g: Graph) {
    const now = new Map<string, number>();
    for (const m of g.messages) now.set(m.from + "\n" + m.to, (now.get(m.from + "\n" + m.to) ?? 0) + m.count);
    const first = sent.size === 0;
    const grew = [...now].filter(([k, n]) => n > (sent.get(k) ?? 0)).map(([k]) => k.split("\n"));
    sent = now;
    if (first || still || document.hidden) return;
    queueMicrotask(() => {
      for (const [from, to] of grew) {
        const l = drawn.find((l) => (l.a === from && l.b === to) || (l.a === to && l.b === from));
        if (!l || (!l.tree && !showArcs)) continue;
        const p = { id: ++pulseId, d: path(l), back: l.a !== from, tree: l.tree };
        pulses = [...pulses, p];
        setTimeout(() => (pulses = pulses.filter((x) => x.id !== p.id)), 1000);
      }
    });
  }

  const touches = (l: Line, id: string) => l.a === id || l.b === id;
  const lit = $derived(focused ? new Set(drawn.filter((l) => touches(l, focused!)).flatMap((l) => [l.a, l.b]).concat(focused)) : null);

  // a person's name is the link to their profile; the rest of their card has no page: a tap isolates their messages, as hovering does
  function openCard(id: string) {
    if (isAgent(id)) navigate(href.agent(project, id.slice(6)));
    else focused = id;
  }
  const onName = (e: Event) => !!(e.target as Element).closest("a[href]");
  function openLine(l: Line) {
    const agent = isAgent(l.b) ? l.b : l.a;
    if (isAgent(agent)) navigate(href.agent(project, agent.slice(6), "activity"));
  }
  const onKey = (f: () => void) => (e: KeyboardEvent) => {
    if (e.key === "Enter" || e.key === " ") { e.preventDefault(); f(); }
  };
  // the envelope opens the agent's chat when it waits on you there, else your inbox on its messages
  const inboxOf = (a: Graph["agents"][number]) => (a.waitsInChat ? href.agent(project, a.id) : href.inbox(false, { project, agent: a.id }));
  const waits = (a: Graph["agents"][number]) => {
    const n = a.waitingOnYou ?? 0;
    const jobs = a.waitingOnJob ?? 0;
    if (a.waitsInChat) return "It needs you in its chat: open it";
    if (jobs > 0 && n > jobs) return `${jobs} job approval${jobs === 1 ? "" : "s"} and ${n - jobs} message${n - jobs === 1 ? "" : "s"} wait for your answer: open them in the inbox`;
    if (jobs > 0) return `${jobs} job approval${jobs === 1 ? "" : "s"} wait${jobs === 1 ? "s" : ""} for your answer: open it in the inbox`;
    return `${n} message${n === 1 ? "" : "s"} wait${n === 1 ? "s" : ""} for your answer: open them in the inbox`;
  };

  // the hover card of the agent card hovered or focused, kept inside the chart's box
  let fig = $state<HTMLElement>();
  let tip = $state<{ id: string; at: Element } | null>(null);
  const tipCard = $derived(tip ? cardOf(tip.id) : undefined);
  let tipEl = $state<HTMLElement>();
  let tipPos = $state({ left: 0, top: 0 });
  $effect(() => {
    if (!tip || !tipEl || !fig || !tipCard) return;
    const f = fig.getBoundingClientRect(), c = tip.at.getBoundingClientRect(), w = tipEl.offsetWidth, h = tipEl.offsetHeight;
    const below = c.bottom - f.top + 6, above = c.top - f.top - h - 6;
    tipPos = {
      left: Math.max(4, Math.min(c.left - f.left + c.width / 2 - w / 2, f.width - w - 4)),
      top: below + h <= f.height - 4 || above < 4 ? Math.max(4, Math.min(below, f.height - h - 4)) : above,
    };
  });
  function enter(c: Card, e: Event) {
    focused = c.id;
    tip = c.agent ? { id: c.id, at: e.currentTarget as Element } : null;
  }
  function leave() {
    focused = null;
    tip = null;
  }
  const totals = (id: string) => (graph?.messages ?? []).reduce((n, m) => n + (m.from === id || m.to === id ? m.count : 0), 0);
</script>

{#if failure && !graph}
  <div class="banner" data-tone="warn" role="alert"><span class="tag">! Graph</span><div class="body">{failure}</div></div>
{/if}

{#if graph}
  <div class="bar">
    <div class="seg" role="group" aria-label="View">
      <button type="button" aria-pressed={!asList} onclick={() => (asList = false)}>Chart</button>
      <button type="button" aria-pressed={asList} onclick={() => (asList = true)}>List</button>
    </div>
    <label class="check"><input type="checkbox" bind:checked={showArcs} data-testid="arcs" /> Other messages</label>
    <label class="check"><input type="checkbox" bind:checked={showNet} data-testid="net" /> Network calls</label>
  </div>

  {#if !cards.length}
    <div class="empty"><h2>Nobody yet</h2><p>The chart fills in as agents are spawned and send each other messages.</p></div>
  {:else if !asList}
    <div class="fig" bind:this={fig}>
      <svg viewBox={layout.box.join(" ")} width={layout.box[2]} height={layout.box[3]} class:focus={!!focused} class:noarcs={!showArcs} role="img" aria-label="The project as an org chart: people, then each agent under who asks it the most" data-testid="graph">
        <g>
          {#each drawn as l (l.a + "\n" + l.b)}
            {@const d = path(l)}
            <g class="e" class:tree={l.tree} class:peer={!l.tree} class:hi={focused && touches(l, focused)} role="link" tabindex="-1" data-line="{nameOf(l.a)}→{nameOf(l.b)}"
              onclick={() => openLine(l)} onkeydown={onKey(() => openLine(l))}>
              <title>{nameOf(l.a)} and {nameOf(l.b)}: {l.count} message{l.count === 1 ? "" : "s"}{l.tree ? `; ${nameOf(l.b)} reports to ${nameOf(l.a)}` : ""}</title>
              <path class="hit" {d} />
              <path class="v" {d} stroke-width={width(l)} />
            </g>
          {/each}
        </g>
        <g>
          {#each pulses as p (p.id)}
            <circle r={p.tree ? 4.5 : 3.5} class="pulse" class:peer={!p.tree}>
              <animateMotion dur="0.9s" fill="freeze" begin="indefinite" path={p.d} keyPoints={p.back ? "1;0" : "0;1"} keyTimes="0;1" calcMode="linear"
                {@attach (el: SVGAnimationElement) => el.beginElement()} />
            </circle>
          {/each}
        </g>
        {#each cards as c (c.id)}
          {@const p = pos.get(c.id)}
          {#if p}
            <g class="card" class:person={c.person} class:hi={lit?.has(c.id)} transform="translate({p.x - CW / 2},{p.y})" role="button" tabindex="0"
              aria-label={c.person ? `${c.label}, ${c.sub}: show their messages` : `Open ${c.label}`} data-card={c.label}
              onmouseenter={(e) => enter(c, e)} onmouseleave={leave} onfocus={(e) => enter(c, e)} onblur={leave}
              onclick={(e) => { if (!onName(e)) openCard(c.id); }} onkeydown={(e) => { if (!onName(e)) onKey(() => openCard(c.id))(e); }}>
              <rect class="b" width={CW} height={height(c)} rx="4" />
              {#if !c.person}<rect class="dot" data-s={c.kind} x="10" y="11" width="8" height="8" rx="1" />{/if}
              {#if c.agent?.waitingOnYou}
                <g class="env" role="link" tabindex="0" aria-label={waits(c.agent)} data-testid="waiting-on-you" data-kind={c.agent.waitingOnJob ? "job" : "mail"} transform="translate({CW - 38},6)"
                  onclick={(e) => { e.stopPropagation(); navigate(inboxOf(c.agent!)); }} onkeydown={(e) => { e.stopPropagation(); onKey(() => navigate(inboxOf(c.agent!)))(e); }}>
                  <rect width="18" height="16" fill="transparent" /><Icon name={c.agent.waitingOnJob ? "job" : "mail"} x="1" width="16" height="16" />
                </g>
              {/if}
              {#snippet name()}<text x={c.person ? 10 : 24} y="19">{fit(c.label, c.agent?.waitingOnYou ? 16 : 19)}{#if c.person}<title>{c.label}</title>{/if}</text>{/snippet}
              {#if c.id.startsWith("user:")}<a href={href.user(c.id.slice(5))} aria-label="Profile of {c.label}">{@render name()}</a>{:else}{@render name()}{/if}
              <text class="sub" x="10" y="35">{fit(c.sub, 24)}</text>
              {#each c.chips as h, i}
                <text class="chip" class:denied={h.denied > 0} x="10" y={CH + 8 + i * CHIP}>{fit(h.denied ? `${h.host}: ${h.denied} refused` : `${h.host} ×${h.conns}`, 24)}</text>
              {/each}
            </g>
          {/if}
        {/each}
      </svg>
      {#if tipCard?.agent}
        {@const a = tipCard.agent}
        <div class="tip" role="tooltip" data-testid="graph-tip" bind:this={tipEl} style:left="{tipPos.left}px" style:top="{tipPos.top}px">
          <div class="head"><b>{a.name}</b><Pill kind={agentStatus(a).kind} label={agentStatus(a).label} /></div>
          {#if a.status}<p>{a.status}</p>{/if}
          <div class="muted">{tipCard.sub}</div>
        </div>
      {/if}
    </div>
    <p class="legend muted"><span><i></i>reports to (line width: messages both ways)</span><span><i class="p"></i>other messages</span><span>Hover a card to isolate its messages. Click a card or a line to open it.</span></p>
  {:else}
    <div class="table-wrap">
      <table class="table" data-testid="graph-agents">
        <thead><tr><th>Agent</th><th>Reports to</th><th>Spawned by</th><th>Activity</th><th>Status</th><th>Messages</th>{#if showNet}<th>Hosts</th>{/if}</tr></thead>
        <tbody>
          {#each graph.agents as a (a.id)}
            {@const id = "agent:" + a.id}
            <tr>
              <td><span class="agent-name"><StatusDot kind={agentStatus(a).kind} /><a href={href.agent(project, a.id)}>{a.name}</a></span> <span class="muted">{a.template}</span></td>
              <td>{#if parents.has(id)}<Actor actor={actorOf(parents.get(id), nameOf(parents.get(id)!))} {project} operator />{:else}—{/if}</td>
              <td><Actor actor={actorOf(a.spawnedBy, nameOf(a.spawnedBy))} {project} operator /></td>
              <td><Pill kind={agentStatus(a).kind} label={agentStatus(a).label} />
                {#if a.waitingOnYou}<a class="env" href={inboxOf(a)} aria-label={waits(a)} data-testid="waiting-on-you" data-kind={a.waitingOnJob ? "job" : "mail"}><Icon name={a.waitingOnJob ? "job" : "mail"} size="sm" /></a>{/if}</td>
              <td class="wrap">{a.status ?? ""}</td>
              <td><a href={href.agent(project, a.id, "activity")}>{totals(id)}</a></td>
              {#if showNet}<td class="wrap">{#each hostsOf(a.id) as h, i}{i ? ", " : ""}<span class:refused={h.denied > 0}>{h.host} ({h.denied ? `${h.denied} refused` : h.conns})</span>{:else}<span class="muted">—</span>{/each}</td>{/if}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    <div class="table-wrap">
      <table class="table" data-testid="graph-messages">
        <thead><tr><th>From</th><th>To</th><th>Kind</th><th>Messages</th><th>Last</th></tr></thead>
        <tbody>
          {#each graph.messages as m (m.from + m.to + m.kind)}
            <tr><td><Actor actor={actorOf(m.from, nameOf(m.from))} {project} /></td><td><Actor actor={actorOf(m.to, nameOf(m.to))} {project} /></td><td>{m.kind}</td><td>{m.count}</td><td><When at={m.last} /></td></tr>
          {:else}
            <tr><td colspan="5" class="muted">No message yet.</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
{/if}

<style>
  .bar { display: flex; flex-wrap: wrap; gap: var(--space-4); align-items: center; }
  .fig { position: relative; border: 1px solid var(--border); border-radius: var(--radius-2); background: var(--surface-1); padding: var(--space-3); }
  svg { display: block; margin: 0 auto; max-width: 100%; height: auto; }
  text { font: var(--weight-medium) 13px var(--font-mono); fill: var(--text); pointer-events: none; }
  .sub { font-size: 11px; font-weight: var(--weight-regular); fill: var(--text-3); }
  .chip { font-size: 11px; font-weight: var(--weight-regular); fill: var(--text-2); }
  .chip.denied { fill: var(--status-error); }
  .card { cursor: pointer; outline: none; transition: opacity var(--dur-base); }
  .card.person { cursor: default; }
  .card rect.b { fill: var(--surface-2); stroke: var(--border-strong); }
  .card.person rect.b { fill: var(--text); stroke: none; }
  .card.person text { fill: var(--text-invert); }
  .card a text { pointer-events: auto; cursor: pointer; }
  .card a:hover text, .card a:focus-visible text { text-decoration: underline; }
  .card.hi rect.b, .card:focus-visible rect.b { stroke: var(--accent); stroke-width: 2; }
  .dot { fill: var(--status-stopped); }
  .dot[data-s="working"] { fill: var(--status-running); }
  .dot[data-s="idle"], .dot[data-s="done"] { fill: none; stroke: var(--status-running); }
  .dot[data-s="idle-tasks"] { fill: var(--status-running); fill-opacity: .4; stroke: var(--status-running); }
  .dot[data-s="running"] { fill: var(--status-running); }
  .dot[data-s="starting"] { fill: var(--status-starting); }
  .dot[data-s="waiting"] { fill: var(--status-waiting-fill); stroke: var(--status-waiting-edge); }
  .dot[data-s="error"] { fill: var(--status-error); }
  .dot[data-s="warn"] { fill: var(--status-warn); }
  .dot[data-s="stopped"] { fill: var(--status-stopped); }
  .dot[data-s="gone"], .dot[data-s="neutral"] { fill: none; stroke: var(--text-3); }
  .agent-name { display: inline-flex; align-items: center; gap: 6px; }
  .dot[data-s="unreachable"] { fill: none; stroke: var(--status-unreachable); stroke-dasharray: 2 2; }
  .dot[data-s="working"], .dot[data-s="starting"], .dot[data-s="idle-tasks"] { animation: dot-pulse 1.4s var(--ease-out) infinite; }
  @keyframes dot-pulse { 50% { opacity: 0.35; } }
  @media (prefers-reduced-motion: reduce) { .dot { animation: none !important; } }
  .e { cursor: pointer; transition: opacity var(--dur-base); }
  .e path { fill: none; }
  .e .hit { stroke: transparent; stroke-width: 10; }
  .e.tree .v { stroke: var(--accent-line); }
  .e.peer .v { stroke: var(--status-unreachable); stroke-dasharray: 4 4; opacity: 0.55; }
  .e:hover .v { stroke: var(--accent); opacity: 1; }
  svg.focus .e:not(.hi), svg.focus .card:not(.hi) { opacity: 0.15; }
  svg.noarcs .peer { display: none; }
  .pulse { fill: var(--accent); }
  .pulse.peer { fill: var(--status-unreachable); }
  .legend { display: flex; flex-wrap: wrap; gap: var(--space-1) var(--space-4); font-size: var(--text-xs); margin: 0; }
  .legend i { display: inline-block; width: 22px; border-top: 2px solid var(--accent-line); vertical-align: middle; margin-right: var(--space-1); }
  .legend i.p { border-top: 2px dashed var(--status-unreachable); }
  .env { color: var(--status-waiting); }
  g.env { cursor: pointer; outline: none; }
  .env:focus-visible rect { stroke: var(--focus); }
  .tip { position: absolute; z-index: var(--z-menu); width: max-content; max-width: min(360px, calc(100% - 8px)); display: grid; gap: var(--space-1);
    padding: var(--space-2) var(--space-3); background: var(--surface-3); border: 1px solid var(--border-strong); border-radius: var(--radius-2);
    box-shadow: var(--shadow-float); font-size: var(--text-xs); pointer-events: none; }
  .tip .head { display: flex; align-items: center; gap: var(--space-2); }
  .tip p { margin: 0; font-size: var(--text-sm); white-space: pre-wrap; overflow-wrap: anywhere; }
  .refused { color: var(--status-error); }
  @media (prefers-reduced-motion: reduce) { .card, .e { transition: none; } }
</style>
