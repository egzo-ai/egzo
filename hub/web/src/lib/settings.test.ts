import { describe, expect, it } from "vitest";
import { settingLines } from "./settings";

describe("a template's settings", () => {
  it("are one line for each value, by its dotted key, sorted", () => {
    expect(settingLines({ skipDangerousModePermissionPrompt: true, permissions: { defaultMode: "bypassPermissions", allow: ["Bash", "Read"] } })).toEqual([
      'permissions.allow: ["Bash","Read"]',
      "permissions.defaultMode: bypassPermissions",
      "skipDangerousModePermissionPrompt: true",
    ]);
  });
  it("keep an empty object and a null as values", () => {
    expect(settingLines({ a: {}, b: null, c: 3 })).toEqual(["a: {}", "b: null", "c: 3"]);
  });
  it("are none for the harness's defaults", () => {
    expect(settingLines({})).toEqual([]);
  });
});
