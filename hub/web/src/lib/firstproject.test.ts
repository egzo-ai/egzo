import { describe, expect, it } from "vitest";
import { authsOf, blanks, envFile, harnesses, harnessNames, pieces, projectFile, validName, validRepo, writeCommand, type FirstProject } from "./firstproject";

const base: FirstProject = { harness: "opencode", provider: "free", auth: "", model: "", name: "my-project", repo: "", token: false };
const hub = "https://hub.example.com";

describe("the first project's files", () => {
  it("need no provider and no secret with the free models", () => {
    const file = projectFile(base, hub);
    expect(file).toContain("hub: https://hub.example.com\n");
    expect(file).not.toContain("provider");
    expect(file).not.toContain("model:");
    expect(blanks(envFile(base, "k"))).toBe(0);
  });

  it("name each secret in both files, for every choice", () => {
    for (const harness of harnessNames) {
      for (const provider of harnesses[harness].providers) {
        for (const auth of authsOf(harness, provider)) {
          const f: FirstProject = { ...base, harness, provider, auth, repo: "https://github.com/you/repo.git", token: true };
          const wanted = [...projectFile(f, hub).matchAll(/env\/([A-Z_]+)/g)].map((m) => m[1]).sort();
          const given = [...envFile(f, "k").matchAll(/^([A-Z_]+)=/gm)].map((m) => m[1]).sort();
          expect(given, `${harness} ${provider} ${auth}`).toEqual(wanted);
        }
      }
    }
  });

  it("have a model where the provider has no default", () => {
    expect(projectFile({ ...base, provider: "opencode-go", auth: "key" }, hub)).toContain("    model: glm-5.4\n");
    expect(projectFile({ ...base, provider: "openai", auth: "key" }, hub)).not.toContain("model:");
  });

  it("quote what YAML would read as something else", () => {
    expect(projectFile({ ...base, name: "123" }, hub)).toContain('name: "123"\n');
    expect(projectFile({ ...base, name: "true" }, hub)).toContain('name: "true"\n');
    expect(projectFile({ ...base, provider: "openai", auth: "key", model: "a: b" }, hub)).toContain('model: "a: b"\n');
  });
});

it("checks the name and the repository", () => {
  expect(["my-project", "a", "1_a"].map(validName)).toEqual([true, true, true]);
  expect(["", "My", "-a", "a b", "a".repeat(64)].map(validName)).toEqual([false, false, false, false, false]);
  expect(["", "https://github.com/you/repo.git"].map(validRepo)).toEqual([true, true]);
  expect(["git@github.com:you/repo.git", "https://", "https://x:token@github.com/you/repo"].map(validRepo)).toEqual([false, false, false]);
});

it("marks the comments and the values to fill in, and changes no text", () => {
  const env = envFile({ ...base, provider: "openai", auth: "key" }, "k");
  const shown = pieces(env);
  expect(shown.filter((p) => p.kind === "blank")).toHaveLength(1);
  expect(shown.filter((p) => p.kind !== "blank").map((p) => p.text).join("")).toBe(env.trimEnd());
  expect(writeCommand(".env", "A=1\n")).toBe("cat > .env <<'EOF'\nA=1\nEOF\n");
});
