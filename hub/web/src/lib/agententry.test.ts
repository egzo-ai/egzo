import { describe, expect, it } from "vitest";
import { attachIconOnly, autoOpensTerminal, chatFirst, richUIPrechecked } from "./agententry";

describe("reaching an agent (issue #518)", () => {
  it("puts Chat first on a row for a Rich UI agent that was made", () => {
    expect(chatFirst({ id: "a1", richUI: true })).toBe(true);
    expect(chatFirst({ id: "a1", richUI: false })).toBe(false);
    expect(chatFirst({ id: "", richUI: true })).toBe(false);
  });

  it("makes Attach icon-only beside Chat and on a phone card", () => {
    expect(attachIconOnly(true, false)).toBe(true);
    expect(attachIconOnly(false, true)).toBe(true);
    expect(attachIconOnly(false, false)).toBe(false);
  });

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
