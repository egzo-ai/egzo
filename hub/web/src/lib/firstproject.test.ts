import { describe, expect, it } from "vitest";
import { authsOf, blanks, envFile, harnesses, harnessNames, pieces, projectFile, providerPrefix, validModel, validName, type FirstProject } from "./firstproject";

const base: FirstProject = { harness: "opencode", provider: "free", auth: "", model: "", name: "my-project" };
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
          const f: FirstProject = { ...base, harness, provider, auth };
          const wanted = [...projectFile(f, hub).matchAll(/env\/([A-Z_]+)/g)].map((m) => m[1]).sort();
          const given = [...envFile(f, "k").matchAll(/^([A-Z_]+)=/gm)].map((m) => m[1]).sort();
          expect(given, `${harness} ${provider} ${auth}`).toEqual(wanted);
        }
      }
    }
  });

  // hub/internal/web/firstproject_test.go puts these through egzo's own parser
  it("are the ones egzo is tested with", async () => {
    const all = harnessNames.flatMap((harness) =>
      harnesses[harness].providers.flatMap((provider) =>
        (provider === "free" ? ([""] as const) : authsOf(harness, provider)).map((auth) => {
          const f: FirstProject = { ...base, harness, provider, auth };
          return { choice: [harness, provider, auth].filter(Boolean).join(" "), project: projectFile(f, hub), env: envFile(f, "0123456789abcdef".repeat(4)) };
        }),
      ),
    );
    await expect(JSON.stringify(all, null, 1) + "\n").toMatchFileSnapshot("testdata/firstproject.json");
  });

  it("have a model where the provider has no default", () => {
    expect(projectFile({ ...base, provider: "opencode-go", auth: "key" }, hub)).toContain("    model: glm-5.4\n");
    expect(projectFile({ ...base, provider: "opencode", auth: "key" }, hub)).toContain("    model: glm-5.3\n");
    expect(projectFile({ ...base, provider: "openai", auth: "key" }, hub)).not.toContain("model:");
  });

  it("quote what YAML would read as something else", () => {
    expect(projectFile({ ...base, name: "123" }, hub)).toContain('name: "123"\n');
    expect(projectFile({ ...base, name: "true" }, hub)).toContain('name: "true"\n');
    expect(projectFile({ ...base, provider: "openai", auth: "key", model: "a: b" }, hub)).toContain('model: "a: b"\n');
  });
});

it("checks the name", () => {
  expect(["my-project", "a", "1_a"].map(validName)).toEqual([true, true, true]);
  expect(["", "My", "-a", "a b", "a".repeat(64)].map(validName)).toEqual([false, false, false, false, false]);
});

it("checks the model as egzo does", () => {
  const ok = (harness: FirstProject["harness"], provider: FirstProject["provider"], model: string) => validModel({ harness, provider, model });
  expect(ok("opencode", "openai", "")).toBe(true);
  expect(ok("opencode", "openai", "gpt-5")).toBe(true);
  expect(ok("opencode", "openai", "openai/gpt-5")).toBe(false);
  expect(providerPrefix({ harness: "opencode", provider: "openai", model: "openai/gpt-5" })).toBe("openai/");
  expect(ok("opencode", "openrouter", "openrouter/auto")).toBe(true);
  expect(ok("opencode", "fireworks-ai", "accounts/fireworks/models/ember-1")).toBe(true);
  // pi has its own name for some
  expect(ok("pi", "togetherai", "together/a-model")).toBe(false);
  expect(ok("opencode", "togetherai", "together/a-model")).toBe(true);
  expect(ok("opencode", "openai", "a # b")).toBe(false);
});

it("marks the comments and the values to fill in, and changes no text", () => {
  const env = envFile({ ...base, provider: "openai", auth: "key" }, "k");
  const shown = pieces(env);
  expect(shown.filter((p) => p.kind === "blank")).toHaveLength(1);
  expect(shown.filter((p) => p.kind !== "blank").map((p) => p.text).join("")).toBe(env.trimEnd());
});
