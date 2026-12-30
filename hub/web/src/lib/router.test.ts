import { describe, expect, it } from "vitest";
import { canonical, href, parse } from "./router.svelte";

describe("the router", () => {
  it("knows the app's addresses", () => {
    expect(parse("/")).toEqual({ name: "home" });
    expect(parse("/login")).toEqual({ name: "login" });
    expect(parse(href.newProject())).toEqual({ name: "new" });
    expect(parse("/new/x")).toEqual({ name: "notfound" });
    expect(parse("/settings/links")).toEqual({ name: "settings", tab: "links" });
    expect(parse("/settings/invites")).toEqual({ name: "settings", tab: "invites" });
    expect(parse("/settings/users")).toEqual({ name: "settings", tab: "users" });
    expect(parse("/settings/audit")).toEqual({ name: "settings", tab: "audit" });
    expect(parse("/invite")).toEqual({ name: "invite" });
    expect(parse("/inbox")).toEqual({ name: "inbox", archived: false });
    expect(parse("/inbox/archive")).toEqual({ name: "inbox", archived: true });
    expect(href.inbox(true)).toBe("/inbox/archive");
    expect(href.inbox(false, { project: "p 1", agent: "coder-1" })).toBe("/inbox?project=p+1&agent=coder-1");
    expect(href.inbox(true, { project: "p1", agent: "" })).toBe("/inbox/archive?project=p1");
    expect(parse("/settings/account")).toEqual({ name: "account" });
    expect(parse("/u/u1abc")).toEqual({ name: "user", user: "u1abc" });
    expect(href.user("u1abc")).toBe("/u/u1abc");
    expect(parse("/u")).toEqual({ name: "notfound" });
    expect(parse("/u/u1/more")).toEqual({ name: "notfound" });
    expect(parse("/p/p1")).toEqual({ name: "project", project: "p1", tab: "agents" });
    expect(parse("/p/p1/members")).toEqual({ name: "project", project: "p1", tab: "members" });
    expect(parse("/p/p1/a/coder-1")).toEqual({ name: "agent", project: "p1", agent: "coder-1", tab: "overview" });
    expect(parse("/p/p1/a/coder-1/logs")).toEqual({ name: "agent", project: "p1", agent: "coder-1", tab: "logs" });
    expect(parse("/p/p1/network")).toEqual({ name: "project", project: "p1", tab: "network" });
    expect(parse("/p/p1/services")).toEqual({ name: "project", project: "p1", tab: "services" });
    expect(parse("/p/p1/a/coder-1/network")).toEqual({ name: "agent", project: "p1", agent: "coder-1", tab: "network" });
    expect(href.agent("p1", "coder-1", "network")).toBe("/p/p1/a/coder-1/network");
    // a link to an agent opens its chat, whatever its harness
    expect(href.agent("p1", "coder-1")).toBe("/p/p1/a/coder-1/chat");
    expect(parse("/p/p1/audit")).toEqual({ name: "project", project: "p1", tab: "audit" });
    expect(parse("/p/p1/jobs")).toEqual({ name: "project", project: "p1", tab: "jobs" });
    expect(parse("/p/p1/jobs/j1")).toEqual({ name: "job", project: "p1", job: "j1" });
    expect(href.job("p1", "j1")).toBe("/p/p1/jobs/j1");
    // the tab was Approvals: its old addresses open the Jobs tab and its jobs, under their new address
    expect(canonical(parse("/p/p1/approvals"), "/p/p1/approvals")).toBe("/p/p1/jobs");
    expect(canonical(parse("/p/p1/approvals/j1"), "/p/p1/approvals/j1")).toBe("/p/p1/jobs/j1");
    expect(parse("/p/p1/t/coder")).toEqual({ name: "project", project: "p1", tab: "agents", template: "coder" });
    expect(href.template("p1", "my coder")).toBe("/p/p1/t/my%20coder");
    expect(parse("/p/p1/t")).toEqual({ name: "notfound" });
    expect(parse("/p/p1/spawn")).toEqual({ name: "spawn", project: "p1" });
    expect(parse("/p/p1/t/coder/spawn")).toEqual({ name: "spawn", project: "p1", template: "coder" });
    expect(href.spawn("p1")).toBe("/p/p1/spawn");
    expect(parse(href.spawn("p 1", "my coder"))).toEqual({ name: "spawn", project: "p 1", template: "my coder" });
    expect(parse(href.job("p 1", "a/b"))).toEqual({ name: "job", project: "p 1", job: "a/b" });
    expect(parse("/p/p1/a/coder-1/activity")).toEqual({ name: "agent", project: "p1", agent: "coder-1", tab: "activity" });
  });

  it("answers not found for anything else", () => {
    for (const path of ["/nope", "/p", "/p/p1/bogus", "/p/p1/a", "/p/p1/a/x/terminal", "/link", "/link/QXRB-7KPM", "/link/a/b", "/engines", "/settings/nope", "/settings/users/x", "/inbox/x"]) {
      expect(parse(path).name).toBe("notfound");
    }
  });

  it("sends settings alone to the first tab", () => {
    const route = parse("/settings");
    expect(route).toEqual({ name: "settings", tab: "links" });
    expect(canonical(route)).toBe("/settings/links");
    expect(canonical(parse("/settings/users"))).toBe("/settings/users");
    expect(canonical(parse("/"))).toBeNull();
    expect(href.links()).toBe("/settings/links");
    expect(href.users()).toBe("/settings/users");
  });

  it("sends the old Templates page to the Agents page, which has the templates", () => {
    const route = parse("/p/p1/templates");
    expect(route).toEqual({ name: "project", project: "p1", tab: "agents" });
    expect(canonical(route, "/p/p1/templates")).toBe("/p/p1");
    expect(canonical(parse("/p/p1/network"), "/p/p1/network")).toBeNull();
  });

  it("sends the project's old Activity page to its agents", () => {
    for (const path of ["/p/p1/activity", "/p/p1/activity/"]) {
      const route = parse(path);
      expect(route).toEqual({ name: "project", project: "p1", tab: "agents" });
      expect(canonical(route, path)).toBe("/p/p1");
    }
    expect(canonical(parse("/p/fix%2Fbug/activity"), "/p/fix%2Fbug/activity")).toBe("/p/fix%2Fbug");
    expect(canonical(parse("/p/p1"), "/p/p1")).toBeNull();
    expect(canonical(parse("/p/p1/audit"), "/p/p1/audit")).toBeNull();
    // the agent's Activity tab stays
    expect(canonical(parse("/p/p1/a/coder-1/activity"), "/p/p1/a/coder-1/activity")).toBeNull();
  });

  it("decodes names and builds addresses that parse back", () => {
    const path = href.agent("p1", "fix/bug", "logs");
    expect(path).toBe("/p/p1/a/fix%2Fbug/logs");
    expect(parse(path)).toEqual({ name: "agent", project: "p1", agent: "fix/bug", tab: "logs" });
    expect(parse(href.project("p1", "spec"))).toMatchObject({ tab: "spec" });
    expect(href.project("p1")).toBe("/p/p1");
  });
});
