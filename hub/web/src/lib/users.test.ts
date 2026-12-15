import { describe, expect, it } from "vitest";
import { matchesUser, pushSummary } from "./users";

const alice = { username: "alice", name: "Alice Martin" };

describe("matchesUser", () => {
  it("matches everyone when nothing is typed", () => {
    expect(matchesUser(alice, "")).toBe(true);
    expect(matchesUser(alice, "   ")).toBe(true);
  });

  it("finds a part of the username or of the display name, in any case", () => {
    expect(matchesUser(alice, "lic")).toBe(true);
    expect(matchesUser(alice, "MART")).toBe(true);
    expect(matchesUser(alice, "bob")).toBe(false);
  });

  it("needs every word, wherever each one is", () => {
    expect(matchesUser(alice, "alice martin")).toBe(true);
    expect(matchesUser(alice, " martin  ali ")).toBe(true);
    expect(matchesUser(alice, "alice smith")).toBe(false);
  });

  it("does not look at anything else, such as the email", () => {
    expect(matchesUser({ ...alice, email: "zed@example.com" } as typeof alice, "zed")).toBe(false);
  });
});

describe("pushSummary", () => {
  it("says off for none, and counts devices", () => {
    expect(pushSummary(0)).toBe("off");
    expect(pushSummary(1)).toBe("notifications: 1 device");
    expect(pushSummary(3)).toBe("notifications: 3 devices");
  });
});
