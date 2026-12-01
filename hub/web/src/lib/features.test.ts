import { describe, expect, it } from "vitest";
import { featureOff } from "./features";

describe("featureOff", () => {
  it("says why a feature the link lacks is off, and nothing of one in use or of an offline project", () => {
    const p = { features: ["agents"], featuresOff: [{ feature: "files", side: "link" as const, reason: "the project's link does not have files: upgrade the project" }] };
    expect(featureOff(p, "files")).toBe("The project's link does not have files: upgrade the project.");
    expect(featureOff(p, "agents")).toBe("");
    expect(featureOff({ features: null }, "files")).toBe("");
    expect(featureOff(p, "terminal")).toContain("do not both have terminal");
    const turned = { features: ["core"], featuresOff: [{ feature: "files", side: "project" as const, reason: "files is turned off by this project (features.off in its egzo.yaml)" }] };
    expect(featureOff({ features: ["core", "terminal_v2"] }, "terminal")).toBe("");
    expect(featureOff({ features: ["core"], featuresOff: [{ feature: "terminal_v2", side: "link" as const, reason: "the project's link does not have terminal_v2" }] }, "terminal")).toContain("terminal_v2");
    expect(featureOff(turned, "files")).toBe("Files is turned off by this project (features.off in its egzo.yaml).");
  });
});
