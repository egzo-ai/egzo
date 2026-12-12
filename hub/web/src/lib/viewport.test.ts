import { describe, expect, it } from "vitest";
import { keyboardOverlap } from "./viewport";

describe("the phone keyboard", () => {
  it("is what the visual viewport loses of the layout viewport", () => {
    expect(keyboardOverlap(844, null)).toBe(0);
    expect(keyboardOverlap(844, { height: 844, offsetTop: 0, scale: 1 })).toBe(0);
    expect(keyboardOverlap(844, { height: 500, offsetTop: 0, scale: 1 })).toBe(344);
    // Safari pans the visual viewport while it shows the field; the overlap is measured from where it now ends
    expect(keyboardOverlap(844, { height: 500, offsetTop: 100, scale: 1 })).toBe(244);
  });

  it("is not a pinch zoom, and never negative", () => {
    expect(keyboardOverlap(844, { height: 400, offsetTop: 0, scale: 1.5 })).toBe(0);
    expect(keyboardOverlap(844, { height: 900, offsetTop: 0, scale: 1 })).toBe(0);
  });
});
