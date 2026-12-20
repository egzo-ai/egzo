import { describe, expect, it } from "vitest";
import { gitIdentityError, initialGitIdentity, startsGitIdentityEditing, templateHasGit } from "./gitident";
import type { Template, User } from "./types";

const template = (workspaces: Template["workspaces"]): Template => ({
  name: "coder",
  harness: "claude-code",
  image: "",
  built: false,
  model: "",
  permissions: "bypass",
  runtime: "",
  workspaces,
  egress: { profile: "default", allow: [], services: [], ssh: [] },
  ports: [],
});

describe("the spawn dialog's git identity", () => {
  it("is offered only for a template with a git workspace", () => {
    expect(templateHasGit(template([{ name: "docs", mount: "/workspace/docs", mode: "ro" }]))).toBe(false);
    expect(templateHasGit(template([{ name: "repo", mount: "/workspace/repo", mode: "rw", git: { url: "https://example.com/r.git", layout: "worktree" } }]))).toBe(true);
    expect(templateHasGit(null)).toBe(false);
  });

  it("starts from the person's profile name and email, with Accept agent's Co-Authored-By checked", () => {
    const user = { name: "Alice Example", email: "alice@example.com" } as User;
    expect(initialGitIdentity(user)).toEqual({ name: "Alice Example", email: "alice@example.com", coAuthor: true });
    expect(initialGitIdentity(null)).toEqual({ name: "", email: "", coAuthor: true });
  });

  it("accepts both empty or a well-formed name and address, and refuses the rest", () => {
    expect(gitIdentityError("", "")).toBe("");
    expect(gitIdentityError("Alice Example", "alice@example.com")).toBe("");
    expect(gitIdentityError("Alice+Code", "a.b+tag@sub.example.co.uk")).toBe("");
    expect(gitIdentityError("Alice", "")).toMatch(/both/);
    expect(gitIdentityError("", "alice@example.com")).toMatch(/both/);
    expect(gitIdentityError("Alice\nExample", "alice@example.com")).toMatch(/name/);
    expect(gitIdentityError("A".repeat(101), "alice@example.com")).toMatch(/name/);
    expect(gitIdentityError("Alice", "not-an-email")).toMatch(/email/);
    expect(gitIdentityError("Alice", "alice@localhost")).toMatch(/email/);
    expect(gitIdentityError("Alice", "alice@@example.com")).toMatch(/email/);
  });

  it("starts editing when the profile defaults cannot be a git identity", () => {
    expect(startsGitIdentityEditing({ name: "Alice Example", email: "alice@example.com", coAuthor: true })).toBe(false);
    expect(startsGitIdentityEditing({ name: "", email: "", coAuthor: true })).toBe(false);
    expect(startsGitIdentityEditing({ name: "", email: "alice@example.com", coAuthor: true })).toBe(true);
    expect(startsGitIdentityEditing({ name: "Alice Example", email: "", coAuthor: true })).toBe(true);
    expect(startsGitIdentityEditing({ name: "Alice Example", email: "not-an-email", coAuthor: true })).toBe(true);
  });
});
