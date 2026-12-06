import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { poll } from "./live";

describe("poll", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("loads at once and every interval, and soon() loads once for a burst, after the load in flight", async () => {
    let calls = 0;
    let finish: () => void = () => {};
    const p = poll(() => { calls++; return new Promise<void>((resolve) => (finish = resolve)); }, 60_000);
    expect(calls).toBe(1);
    p.soon(2000);
    p.soon(2000);
    await vi.advanceTimersByTimeAsync(2000);
    expect(calls).toBe(1); // the first is still in flight: the next one waits for it
    finish();
    await vi.advanceTimersByTimeAsync(0);
    expect(calls).toBe(2);
    finish();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(calls).toBe(3);
    finish();
    p();
    p.soon(10);
    await vi.advanceTimersByTimeAsync(120_000);
    expect(calls).toBe(3);
  });
});
