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

  it("says whether any unsent, non-blank draft is open", () => {
    expect(hasDraft()).toBe(false);
    setDraft("p1", "coder-1", "   \n");
    expect(hasDraft()).toBe(false);
    setDraft("p1", "coder-1", "hello");
    expect(hasDraft()).toBe(true);
    clearDrafts();
    expect(hasDraft()).toBe(false);
  });
});
