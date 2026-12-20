import { describe, expect, it } from "vitest";
import { contextText, contextTip, cpuText, memoryAmount, memoryText, resourcesText, resourcesTip, runtimeLabel, share, templateRuntimeLabel, tokenAmount, usagePercent, usageTone } from "./resources";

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
    expect(resourcesText(running)).toBe("312MiB · 0.4 CPU");
    expect(resourcesTip(running)).toBe("memory 312MiB / 4GiB (8% of its limit)\nCPU 0.4 / 2 CPUs (20% of its limit)");
    const stopped = { agent: "b", runtime: "docker/kata", memory: 0, cpus: 1, usage: null };
    expect(memoryText(stopped)).toBe("no limit");
    expect(cpuText(stopped)).toBe("1 CPU");
    expect(resourcesText(stopped)).toBe("limit 1 CPU");
    expect(resourcesText({ ...stopped, memory: 4096 * MiB, cpus: 2 })).toBe("limit 4GiB · 2 CPUs");
    expect(resourcesText({ ...stopped, cpus: 0 })).toBe("no limit");
    const unlimited = { agent: "c", runtime: "docker/runc", memory: 0, cpus: 0, usage: { memory: 20 * MiB, cpus: 0.034 } };
    expect(memoryText(unlimited)).toBe("20MiB / no limit");
    expect(cpuText(unlimited)).toBe("0.03 / no limit");
  });

  it("says only the CPU limit when the engine does not say what is used (Podman)", () => {
    expect(cpuText({ agent: "a", runtime: "podman", memory: 0, cpus: 2, usage: { memory: MiB, cpus: null } })).toBe("2 CPUs");
    expect(resourcesText({ agent: "a", runtime: "podman", memory: 0, cpus: 2, usage: { memory: MiB, cpus: null } })).toBe("1MiB");
  });

  it("gives the share of a limit, and nothing without one", () => {
    expect(share(0.5, 2)).toBe("25% of its limit");
    expect(share(0.5, 0)).toBe("");
    expect(share(null, 2)).toBe("");
  });

  it("names a template's runtime: the engine's default, what isolates it, or its own name", () => {
    expect(templateRuntimeLabel("")).toBe("default");
    expect(templateRuntimeLabel("kata")).toBe("microvm");
    expect(templateRuntimeLabel("runsc")).toBe("gvisor");
    expect(templateRuntimeLabel("youki")).toBe("youki");
  });
});

describe("resource gauges", () => {
  it("says how full a limit is, and nothing without a usage or a limit", () => {
    expect(usagePercent(312 * MiB, 4096 * MiB)).toBe(8);
    expect(usagePercent(0.4, 2)).toBe(20);
    expect(usagePercent(5, 2)).toBe(100);
    expect(usagePercent(null, 2)).toBe(null);
    expect(usagePercent(1, 0)).toBe(null);
    expect(usagePercent(undefined, 0)).toBe(null);
  });

  it("turns warning at 70% and red at 90%", () => {
    expect(usageTone(0)).toBe("ok");
    expect(usageTone(69)).toBe("ok");
    expect(usageTone(70)).toBe("warn");
    expect(usageTone(89)).toBe("warn");
    expect(usageTone(90)).toBe("high");
    expect(usageTone(100)).toBe("high");
  });

  it("says context usage against the model's window, and only what it used when the window is unknown", () => {
    expect(tokenAmount(950)).toBe("950");
    expect(tokenAmount(5400)).toBe("5.4k");
    expect(tokenAmount(12400)).toBe("12k");
    expect(tokenAmount(200000)).toBe("200k");
    expect(tokenAmount(1500000)).toBe("1.5M");
    expect(contextText({ used: 12400, max: 200000 })).toBe("12k / 200k");
    expect(contextText({ used: 12400, max: null })).toBe("12k");
    expect(contextTip({ used: 12400, max: 200000 })).toBe("context 12400 / 200000 tokens (6%)");
    expect(contextTip({ used: 12400, max: null })).toBe("context 12400 tokens");
  });

  it("names a runtime by what isolates the agent", () => {
    expect(runtimeLabel("docker/runc")).toBe("docker");
    expect(runtimeLabel("docker/crun")).toBe("docker");
    expect(runtimeLabel("docker")).toBe("docker");
    expect(runtimeLabel("docker/runsc")).toBe("gvisor");
    expect(runtimeLabel("docker/sysbox-runc")).toBe("sysbox");
    expect(runtimeLabel("docker/kata")).toBe("microvm");
    expect(runtimeLabel("docker/io.containerd.kata.v2")).toBe("microvm");
    expect(runtimeLabel("podman/crun")).toBe("podman");
    expect(runtimeLabel("podman")).toBe("podman");
    // one it does not know keeps its own name rather than a guess
    expect(runtimeLabel("docker/youki")).toBe("youki");
  });
});
