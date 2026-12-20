import { describe, expect, it } from "vitest";
import { autoOpensTerminal, richUIPrechecked } from "./agententry";

describe("entering an agent from a spawn (issue #518)", () => {
  it("pre-checks Rich UI exactly when the template offers it", () => {
    expect(richUIPrechecked(true)).toBe(true);
    expect(richUIPrechecked(false)).toBe(false);
  });

  it("opens a terminal after spawn only on a computer for an agent with neither Rich UI nor unattended", () => {
    expect(autoOpensTerminal(false, false, false)).toBe(true);
    expect(autoOpensTerminal(true, false, false)).toBe(false);
    expect(autoOpensTerminal(false, true, false)).toBe(false);
    expect(autoOpensTerminal(false, false, true)).toBe(false);
    expect(autoOpensTerminal(false, true, true)).toBe(false);
  });
});
