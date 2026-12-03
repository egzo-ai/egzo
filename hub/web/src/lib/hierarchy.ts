// Who reports to whom, worked out from the messages for the Graph tab (docs/hub.md, "Graph"). An agent's parent is the sender who asks it
// the most, recent requests counting more (the hub weighs them); with no request yet, whoever spawned it; else the root. People are roots.

import type { GraphTraffic } from "./types";

/** How much more a new sender must weigh than the current parent before an agent moves. */
export const HYSTERESIS = 1.5;

/** The weight of what each sender asked each recipient: requests and questions only. */
export function delegations(messages: GraphTraffic[]): Map<string, Map<string, number>> {
  const out = new Map<string, Map<string, number>>();
  for (const m of messages) {
    if (m.kind !== "request" && m.kind !== "question") continue;
    const from = out.get(m.to) ?? new Map<string, number>();
    from.set(m.from, (from.get(m.from) ?? 0) + m.weight);
    out.set(m.to, from);
  }
  return out;
}

/** Whether node is up the chain from candidate (or is it): making node candidate's parent's child would close a loop. */
export function above(parents: Map<string, string>, node: string, candidate: string): boolean {
  for (let p: string | undefined = candidate, i = 0; p !== undefined && i <= parents.size; p = parents.get(p), i++) if (p === node) return true;
  return false;
}

/**
 * The parent of each agent. nodes are every id the chart has (people and agents); fallback is each agent's spawner (or principal) when
 * it is one of them; previous is what the chart showed, so that an agent moves only when a new sender clearly asks more.
 */
export function pickParents(
  agents: string[],
  nodes: Set<string>,
  fallback: Map<string, string>,
  asked: Map<string, Map<string, number>>,
  previous: Map<string, string>,
  root: string,
): Map<string, string> {
  const parents = new Map([...previous].filter(([a, p]) => nodes.has(a) && nodes.has(p) && agents.includes(a)));
  for (const a of agents) {
    const weights = asked.get(a) ?? new Map<string, number>();
    const w = (s: string) => weights.get(s) ?? 0;
    parents.delete(a); // what a may move under is judged without its own line
    const pick = [...weights.keys()].filter((s) => s !== a && nodes.has(s) && !above(parents, a, s)).sort((x, y) => w(y) - w(x))[0];
    const cur = previous.get(a);
    const kept = cur !== undefined && nodes.has(cur) && !above(parents, a, cur) ? cur : undefined;
    const f = fallback.get(a);
    let next: string;
    if (pick === undefined) next = f !== undefined && nodes.has(f) && !above(parents, a, f) ? f : root;
    else next = kept !== undefined && w(kept) > 0 && w(kept) * HYSTERESIS >= w(pick) ? kept : pick;
    parents.set(a, next);
  }
  return parents;
}

/** A line of the chart: a parent and its child, or an arc between two others; count is their messages both ways. */
export interface Line {
  a: string;
  b: string;
  count: number;
  tree: boolean;
}

/** The lines: one per agent to its parent, and an arc for every other pair that exchanged messages. */
export function lines(messages: GraphTraffic[], parents: Map<string, string>): Line[] {
  const key = (x: string, y: string) => (x < y ? `${x}\n${y}` : `${y}\n${x}`);
  const out = new Map<string, Line>();
  for (const [child, parent] of parents) out.set(key(parent, child), { a: parent, b: child, count: 0, tree: true });
  for (const m of messages) {
    if (m.from === m.to) continue;
    const k = key(m.from, m.to);
    const line = out.get(k) ?? { a: m.from, b: m.to, count: 0, tree: false };
    line.count += m.count;
    out.set(k, line);
  }
  return [...out.values()];
}
