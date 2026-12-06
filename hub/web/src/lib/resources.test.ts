import { describe, expect, it } from "vitest";
import { cpuText, memoryAmount, memoryText, share } from "./resources";

const MiB = 1024 * 1024;

describe("resources", () => {
  it("says memory as docker stats does", () => {
    expect(memoryAmount(312 * MiB)).toBe("312MiB");
    expect(memoryAmount(4096 * MiB)).toBe("4GiB");
    expect(memoryAmount(1536 * MiB)).toBe("1.5GiB");
    expect(memoryAmount(368 * 1024)).toBe("368KiB");
  });

  it("says what a running agent uses of its limits, and only the limits of one that does not run", () => {
    const running = { agent: "a", runtime: "docker/runc", memory: 4096 * MiB, cpus: 2, usage: { memory: 312 * MiB, cpus: 0.4 } };
    expect(memoryText(running)).toBe("312MiB / 4GiB");
    expect(cpuText(running)).toBe("0.4 / 2 CPUs");
    expect(cpuText(running, false)).toBe("0.4 / 2");
    const stopped = { agent: "b", runtime: "docker/kata", memory: 0, cpus: 1, usage: null };
    expect(memoryText(stopped)).toBe("no limit");
    expect(cpuText(stopped)).toBe("1 CPU");
    const unlimited = { agent: "c", runtime: "docker/runc", memory: 0, cpus: 0, usage: { memory: 20 * MiB, cpus: 0.034 } };
    expect(memoryText(unlimited)).toBe("20MiB / no limit");
    expect(cpuText(unlimited)).toBe("0.03 / no limit");
  });

  it("says only the CPU limit when the engine does not say what is used (Podman)", () => {
    expect(cpuText({ agent: "a", runtime: "podman", memory: 0, cpus: 2, usage: { memory: MiB, cpus: null } })).toBe("2 CPUs");
  });

  it("gives the share of a limit, and nothing without one", () => {
    expect(share(0.5, 2)).toBe("25% of its limit");
    expect(share(0.5, 0)).toBe("");
    expect(share(null, 2)).toBe("");
  });
});
