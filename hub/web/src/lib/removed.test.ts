import { describe, expect, it } from "vitest";
import { deletionLines, itemName, itemText, itemTitle, otherOwner, unpushed } from "./removed";
import type { RemovedAgent } from "./types";

const old: RemovedAgent = {
  name: "old", template: "coder", creator: { kind: "user", id: "2", name: "bob" },
  items: [
    { kind: "home", name: "web_old-home" },
    { kind: "disk", name: "web_old-home.img", bytes: 1.5 * 2 ** 30 },
    { kind: "worktree", workspace: "repo", name: "web_ws.repo.wt.old" },
    { kind: "branch", workspace: "repo", name: "egzo/old", unpushed: 2, committed: "2026-10-14T12:00:00Z" },
    { kind: "branch", workspace: "docs", name: "egzo/old", unpushed: 0 },
  ],
};

describe("what a removed agent left", () => {
  it("is said in few words, with the names in the tooltip", () => {
    expect(old.items.map(itemText)).toEqual(["home", "disk 1.5GiB", "worktree repo", "branch repo, 2 unpushed", "branch docs"]);
    expect(itemTitle(old.items[0]!)).toBe("web_old-home");
    expect(itemTitle(old.items[3]!)).toMatch(/^egzo\/old, last commit /);
    expect(itemName(old.items[3]!)).toBe("branch repo");
    expect(unpushed(old)).toBe("2");
  });

  it("does not pass for pushed what git could not read", () => {
    const damaged = { kind: "branch" as const, workspace: "web", name: "egzo/old" };
    expect(itemText(damaged)).toBe("branch web, unpushed unknown");
    expect(unpushed({ name: "old", items: [damaged] })).toBe("unknown");
    expect(unpushed({ ...old, items: [...old.items, damaged] })).toBe("2 + unknown");
    expect(unpushed({ name: "old", items: [{ ...damaged, unpushed: 0 }] })).toBe("");
  });

  it("names the person who made it when that is somebody else", () => {
    expect(otherOwner(old, "1")).toEqual({ kind: "user", id: "2", name: "bob" });
    expect(otherOwner(old, "2")).toBeUndefined();
    expect(otherOwner({ ...old, creator: undefined }, "1")).toBeUndefined();
    expect(otherOwner({ ...old, creator: { kind: "cli" } }, "1")).toBeUndefined();
  });

  it("says before a deletion what goes and whose it was", () => {
    expect(deletionLines([old, { name: "bare", items: [{ kind: "branch", workspace: "repo", name: "egzo/bare" }] }], "1")).toEqual([
      ["old (made by ", { kind: "user", id: "2", name: "bob" }, "): home, disk 1.5GiB, worktree repo, branch repo, 2 unpushed, branch docs"],
      "bare: branch repo, unpushed unknown",
      "This cannot be undone.",
    ]);
  });
});
