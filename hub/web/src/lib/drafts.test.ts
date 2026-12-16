import { beforeEach, describe, expect, it } from "vitest";
import { clearDraft, clearDrafts, getDraft, hasDraft, setDraft } from "./drafts";

describe("unsent chat drafts in memory", () => {
  beforeEach(() => clearDrafts());

  it("keeps one draft per chat and clears it when emptied", () => {
    setDraft("p1", "coder-1", "first line\nsecond line");
    setDraft("p1", "coder-2", "other chat");
    expect(getDraft("p1", "coder-1")).toBe("first line\nsecond line");
    expect(getDraft("p1", "coder-2")).toBe("other chat");
    setDraft("p1", "coder-1", "");
    expect(getDraft("p1", "coder-1")).toBe("");
    expect(getDraft("p1", "coder-2")).toBe("other chat");
    clearDraft("p1", "coder-2");
    expect(getDraft("p1", "coder-2")).toBe("");
  });

  it("keeps the same agent name apart in two projects", () => {
    setDraft("p1", "coder", "one");
    setDraft("p2", "coder", "two");
    expect(getDraft("p1", "coder")).toBe("one");
    expect(getDraft("p2", "coder")).toBe("two");
    clearDraft("p1", "coder");
    expect(getDraft("p1", "coder")).toBe("");
    expect(getDraft("p2", "coder")).toBe("two");
  });

  it("says whether any unsent, non-blank draft is open", () => {
    expect(hasDraft()).toBe(false);
    setDraft("p1", "coder-1", "   \n");
    expect(hasDraft()).toBe(false);
    setDraft("p1", "coder-1", "hello");
    expect(hasDraft()).toBe(true);
    clearDrafts();
    expect(hasDraft()).toBe(false);
  });

  it("registers the page-leave guard only while a non-blank draft exists", () => {
    const leave = () => {
      const e = new Event("beforeunload", { cancelable: true });
      window.dispatchEvent(e);
      return e.defaultPrevented;
    };
    expect(leave()).toBe(false);
    setDraft("p1", "coder-1", "hello");
    expect(leave()).toBe(true);
    setDraft("p1", "coder-1", "  \n ");
    expect(leave()).toBe(false);
    setDraft("p1", "coder-1", "hello again");
    setDraft("p1", "coder-1", "");
    expect(leave()).toBe(false);
  });
});
