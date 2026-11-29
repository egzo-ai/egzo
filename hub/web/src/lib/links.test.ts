import { describe, expect, it, vi } from "vitest";
import { terminalLinkHandler, webHref } from "./links";

describe("webHref", () => {
  it("keeps http and https", () => {
    expect(webHref("https://example.com/a?b=1")).toBe("https://example.com/a?b=1");
    expect(webHref("http://localhost:8080")).toBe("http://localhost:8080/");
  });
  it("refuses every other scheme", () => {
    for (const address of ["javascript:alert(1)", "JaVaScRiPt:alert(1)", " javascript:alert(1)", "java\tscript:alert(1)", "data:text/html,<script>alert(1)</script>", "file:///etc/passwd", "vbscript:x", "blob:https://example.com/x", "mailto:a@b.c"]) {
      expect(webHref(address), address).toBeNull();
    }
  });
  it("refuses a relative address", () => {
    for (const address of ["/api/x", "//evil.example", "evil.example", ""]) expect(webHref(address), address).toBeNull();
  });
});

describe("terminalLinkHandler", () => {
  const event = new Event("click") as MouseEvent;
  const range = { start: { x: 1, y: 1 }, end: { x: 2, y: 1 } };
  it("opens a web page once confirmed", () => {
    const open = vi.fn();
    terminalLinkHandler(open, () => true).activate(event, "https://example.com", range);
    expect(open).toHaveBeenCalledWith("https://example.com/");
  });
  it("does not open what was not confirmed", () => {
    const open = vi.fn();
    terminalLinkHandler(open, () => false).activate(event, "https://example.com", range);
    expect(open).not.toHaveBeenCalled();
  });
  it("never opens nor asks about another scheme", () => {
    const open = vi.fn();
    const confirm = vi.fn(() => true);
    const handler = terminalLinkHandler(open, confirm);
    for (const text of ["javascript:alert(1)", "data:text/html,x", "file:///etc/passwd"]) handler.activate(event, text, range);
    expect(open).not.toHaveBeenCalled();
    expect(confirm).not.toHaveBeenCalled();
    expect(handler.allowNonHttpProtocols).toBe(false);
  });
});
