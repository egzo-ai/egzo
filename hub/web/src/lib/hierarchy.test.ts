import { describe, expect, it } from "vitest";
import { above, delegations, lines, pickParents } from "./hierarchy";
import type { GraphTraffic } from "./types";

const msg = (from: string, to: string, kind: string, weight: number, count = 1): GraphTraffic => ({ from, to, kind, count, weight, last: "" });
const nodes = new Set(["user:c", "user:a", "agent:po", "agent:coder", "agent:rev"]);
const agents = ["agent:po", "agent:coder", "agent:rev"];
const spawned = new Map(agents.map((a) => [a, "user:c"]));
const pick = (messages: GraphTraffic[], previous = new Map<string, string>(), fallback = spawned) =>
  Object.fromEntries(pickParents(agents, nodes, fallback, delegations(messages), previous, "user:c"));

describe("delegations", () => {
  it("counts requests and questions, not answers or updates", () => {
    const d = delegations([msg("a", "b", "request", 2), msg("a", "b", "question", 1), msg("b", "a", "resolution", 9), msg("c", "b", "update", 9)]);
    expect(d.get("b")).toEqual(new Map([["a", 3]]));
    expect(d.has("a")).toBe(false);
  });
});

describe("pickParents", () => {
  it("puts each agent under who asks it the most", () => {
    expect(pick([msg("user:c", "agent:po", "request", 5), msg("user:a", "agent:po", "request", 2), msg("agent:po", "agent:coder", "request", 3),
      msg("agent:po", "agent:rev", "request", 1), msg("agent:coder", "agent:rev", "request", 0.5)]))
      .toEqual({ "agent:po": "user:c", "agent:coder": "agent:po", "agent:rev": "agent:po" });
  });

  it("falls back to the spawner, then the root", () => {
    const fallback = new Map([["agent:coder", "agent:po"], ["agent:rev", "agent:gone"]]);
    expect(pick([], new Map(), fallback)).toEqual({ "agent:po": "user:c", "agent:coder": "agent:po", "agent:rev": "user:c" });
  });

  it("moves an agent only when a new sender asks 1.5 times more than its parent", () => {
    const previous = new Map([["agent:po", "user:c"], ["agent:coder", "agent:po"], ["agent:rev", "agent:po"]]);
    const base = [msg("user:c", "agent:po", "request", 5), msg("agent:po", "agent:coder", "request", 2), msg("agent:po", "agent:rev", "request", 2)];
    expect(pick([...base, msg("agent:rev", "agent:coder", "request", 3)], previous)["agent:coder"]).toBe("agent:po");
    expect(pick([...base, msg("agent:rev", "agent:coder", "request", 3.1)], previous)["agent:coder"]).toBe("agent:rev");
    // a parent that never asked (the spawner) gives way to the first sender that does
    expect(pick([msg("agent:po", "agent:coder", "request", 0.1)], new Map([["agent:coder", "user:c"]]))["agent:coder"]).toBe("agent:po");
  });

  it("never makes a loop", () => {
    // po and coder ask each other: one of them must stay under a person
    const parents = pick([msg("agent:coder", "agent:po", "request", 9), msg("agent:po", "agent:coder", "request", 9)]);
    expect(parents["agent:po"]).toBe("agent:coder");
    expect(parents["agent:coder"]).toBe("user:c");
    const map = new Map(Object.entries(parents));
    for (const a of agents) expect(above(map, a, map.get(a)!)).toBe(false);
  });
});

describe("lines", () => {
  it("draws one line per agent to its parent and an arc for every other pair, with their messages both ways", () => {
    const parents = new Map([["agent:po", "user:c"], ["agent:coder", "agent:po"]]);
    const got = lines([msg("user:c", "agent:po", "request", 1, 3), msg("agent:po", "user:c", "resolution", 0, 2), msg("agent:coder", "user:c", "update", 0, 1)], parents);
    expect(got).toEqual([
      { a: "user:c", b: "agent:po", count: 5, tree: true },
      { a: "agent:po", b: "agent:coder", count: 0, tree: true },
      { a: "agent:coder", b: "user:c", count: 1, tree: false },
    ]);
  });
});
