import { describe, expect, it } from "vitest";
import { highlight, languageOf } from "./highlight";

const joined = (lines: ReturnType<typeof highlight>) => lines.map((line) => line.map((t) => t.text).join("")).join("\n");

describe("highlight", () => {
  it("keeps every character of every file", () => {
    const text = "#!/bin/sh\n# comment\nif [ \"$X\" = 'one' ]; then\n  echo $HOME\nfi\n";
    const lines = highlight(text, "shell");
    expect(joined(lines)).toBe(text);
    expect(lines[1]!.some((t) => t.kind === "com" && t.text === "# comment")).toBe(true);
    expect(lines[2]!.some((t) => t.kind === "kw" && t.text === "if")).toBe(true);
    expect(lines[2]!.some((t) => t.kind === "str")).toBe(true);
    expect(lines[3]!.some((t) => t.kind === "var" && t.text === "$HOME")).toBe(true);
  });

  it("knows a language by its extension or shebang", () => {
    expect(languageOf("deploy.sh")).toBe("shell");
    expect(languageOf("notes/plan.md", "#!/usr/bin/env python3\nprint(1)\n")).toBe("python");
    expect(languageOf("run", "#!/bin/sh\necho hi\n")).toBe("shell");
    expect(languageOf("config.yaml")).toBe("yaml");
    expect(languageOf("main.go")).toBe("go");
    expect(languageOf("README.md")).toBe("text");
  });

  it("marks keys in JSON and YAML, and keeps them as text", () => {
    const json = '{"token": "abc", "count": 2, "ok": true}';
    const lines = highlight(json, "json");
    expect(joined(lines)).toBe(json);
    expect(lines[0]!.find((t) => t.text === '"token"')?.kind).toBe("key");
    expect(lines[0]!.find((t) => t.text === '"abc"')?.kind).toBe("str");
    const yaml = highlight("token: abc\n# note\nvalue: 3\n", "yaml");
    expect(joined(yaml)).toBe("token: abc\n# note\nvalue: 3\n");
    expect(yaml[0]!.find((t) => t.text === "token")?.kind).toBe("key");
    expect(yaml[1]!.some((t) => t.kind === "com")).toBe(true);
  });

  it("marks direction controls with the file viewer's labels", () => {
    const text = "echo \u202e} admin {\n";
    const lines = highlight(text, "shell");
    expect(joined(lines)).toBe(text);
    const bidi = lines[0]!.filter((t) => t.kind === "bidi");
    expect(bidi).toEqual([{ text: "\u202e", kind: "bidi", bidi: "U+202E" }]);
  });

  it("handles a block comment across lines", () => {
    const go = "package main\n/* one\n two */\nfunc main() {}\n";
    const lines = highlight(go, "go");
    expect(joined(lines)).toBe(go);
    expect(lines[1]!.every((t) => t.kind === "com")).toBe(true);
    expect(lines[2]!.every((t) => t.kind === "com")).toBe(true);
    expect(lines[3]!.some((t) => t.kind === "kw" && t.text === "func")).toBe(true);
  });
});
