import { describe, expect, it } from "vitest";
import { actorOf, actorText, addressOf } from "./actors";

describe("actors", () => {
  it("reads an actor label", () => {
    expect(actorOf("user:u1", "alice")).toEqual({ kind: "user", id: "u1", name: "alice" });
    expect(actorOf("user:u1")).toEqual({ kind: "unknown", id: "u1" });
    expect(actorOf("agent:01J9Z", "planner-1")).toEqual({ kind: "agent", id: "01J9Z", name: "planner-1" });
    expect(actorOf("operator")).toEqual({ kind: "cli" });
    expect(actorOf(undefined)).toEqual({ kind: "cli" });
    expect(actorOf("hub")).toEqual({ kind: "hub" });
  });

  it("never takes a message from an agent for one from a person of the same name", () => {
    expect(addressOf("planner", "01J9Z")).toEqual({ kind: "agent", id: "01J9Z", name: "planner" });
    expect(addressOf("planner", undefined, "u1")).toEqual({ kind: "user", id: "u1", name: "planner" });
    expect(addressOf("operator")).toEqual({ kind: "cli" });
    expect(addressOf("egzo")).toEqual({ kind: "hub" });
  });

  it("says an actor in words", () => {
    expect(actorText({ kind: "user", id: "u1", name: "alice" })).toBe("alice");
    expect(actorText({ kind: "agent", name: "planner-1" })).toBe("agent planner-1");
    expect(actorText({ kind: "cli" })).toBe("the CLI");
    expect(actorText({ kind: "unknown", id: "u1" })).toBe("a removed user");
  });
});
