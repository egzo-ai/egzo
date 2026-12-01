import { describe, expect, it } from "vitest";
import { templateGroups, templatesKey } from "./templategroups";
import type { Agent, Template } from "./types";

const agent = (name: string, template: string) => ({ name, template }) as Agent;
const template = (name: string) => ({ name, harness: "claude" }) as Template;

describe("templateGroups", () => {
  it("has every published template in its order, an empty one too", () => {
    const groups = templateGroups(["coder", "reviewer"], [agent("r1", "reviewer")], null);
    expect(groups.map((g) => [g.name, g.published, g.agents.map((a) => a.name)])).toEqual([
      ["coder", true, []],
      ["reviewer", true, ["r1"]],
    ]);
  });

  it("puts the agents of a retired template in its own group after the published ones", () => {
    const groups = templateGroups(["coder"], [agent("old-1", "legacy"), agent("c1", "coder"), agent("old-2", "legacy")], null);
    expect(groups.map((g) => [g.name, g.published, g.agents.map((a) => a.name)])).toEqual([
      ["coder", true, ["c1"]],
      ["legacy", false, ["old-1", "old-2"]],
    ]);
  });

  it("ends with the agents made from no template, and has no such group when there are none", () => {
    expect(templateGroups(["coder"], [agent("x", "")], null).at(-1)).toMatchObject({ name: "", published: false, agents: [{ name: "x" }] });
    expect(templateGroups(["coder"], [], null).map((g) => g.name)).toEqual(["coder"]);
  });

  it("carries what a template gives an agent once it is read", () => {
    expect(templateGroups(["coder"], [], null)[0]!.detail).toBeUndefined();
    expect(templateGroups(["coder"], [], [template("coder")])[0]!.detail).toMatchObject({ harness: "claude" });
  });
});

describe("templatesKey", () => {
  it("changes when a template changes under the same name", () => {
    const before = templatesKey(["coder", "reviewer"], { coder: "h1", reviewer: "hr" });
    expect(templatesKey(["coder", "reviewer"], { coder: "h1", reviewer: "hr" })).toBe(before);
    expect(templatesKey(["coder", "reviewer"], { coder: "h2", reviewer: "hr" })).not.toBe(before);
    expect(templatesKey(["coder"], { coder: "h1", reviewer: "hr" })).not.toBe(before);
  });
  it("is the names alone when the hub says no hash", () => {
    expect(templatesKey(["coder"], undefined)).toBe(templatesKey(["coder"], {}));
  });
});
