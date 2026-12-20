// What each agent may use and uses (docs/hub.md, "Resources"): the project's link reads it from the engine when asked, and the pages that
// show it ask again every minute while they are visible.
import type { AgentResources } from "./types";

/** How often the pages ask again, while they are visible. */
export const resourcesEvery = 60_000;

const KiB = 1024;
const MiB = 1024 * KiB;
const GiB = 1024 * MiB;

/** An amount of memory as `docker stats` says it: 312MiB, 4GiB, 1.5GiB. */
export function memoryAmount(bytes: number): string {
  if (bytes >= GiB) return `${+(bytes / GiB).toFixed(1)}GiB`;
  if (bytes >= MiB) return `${Math.round(bytes / MiB)}MiB`;
  return `${Math.round(bytes / KiB)}KiB`;
}

/** CPUs, with a decimal: 0.4, 2, 0.05. */
function cpuAmount(cpus: number): string {
  return `${+cpus.toFixed(cpus < 0.1 ? 2 : 1)}`;
}

function cpus(n: number): string {
  return `${cpuAmount(n)} CPU${n === 1 ? "" : "s"}`;
}

/** Memory: what it uses of its limit, "312MiB / 4GiB"; only the limit when it does not run. */
export function memoryText(r: AgentResources): string {
  const limit = r.memory ? memoryAmount(r.memory) : "no limit";
  return r.usage ? `${memoryAmount(r.usage.memory)} / ${limit}` : limit;
}

/** CPU: what it uses of its limit, "0.4 / 2 CPUs"; only the limit when it does not run, or the engine does not say (Podman). */
export function cpuText(r: AgentResources): string {
  const limit = r.cpus ? cpus(r.cpus) : "no limit";
  return r.usage?.cpus == null ? limit : `${cpuAmount(r.usage.cpus)} / ${limit}`;
}

/** The share of its limit an agent uses, for a tooltip: "8% of its limit", or "" without a limit or a usage. */
export function share(used: number | null | undefined, limit: number): string {
  return used != null && limit ? `${Math.round((used / limit) * 100)}% of its limit` : "";
}

/** How full its limit is, in whole percent, for a gauge: null without a usage or a limit. Clamped to 100. */
export function usagePercent(used: number | null | undefined, limit: number): number | null {
  if (used == null || !limit) return null;
  return Math.min(100, Math.max(0, Math.round((used / limit) * 100)));
}

/** A gauge's tone: warning from 70%, red from 90%. */
export function usageTone(percent: number): "ok" | "warn" | "high" {
  return percent >= 90 ? "high" : percent >= 70 ? "warn" : "ok";
}

/** The agents table's one cell: what a running agent uses, "312MiB · 0.4 CPU" (no CPU when the engine does not say); the limits of one that
 * does not run, "limit 4GiB · 2 CPUs", or "no limit". */
export function resourcesText(r: AgentResources): string {
  if (r.usage) return [memoryAmount(r.usage.memory), r.usage.cpus == null ? "" : `${cpuAmount(r.usage.cpus)} CPU`].filter(Boolean).join(" · ");
  const limits = [r.memory ? memoryAmount(r.memory) : "", r.cpus ? cpus(r.cpus) : ""].filter(Boolean);
  return limits.length ? `limit ${limits.join(" · ")}` : "no limit";
}

/** The cell's tooltip: each of memory and CPU, used of its limit, with the share. */
export function resourcesTip(r: AgentResources): string {
  const line = (name: string, text: string, shared: string) => `${name} ${text}${shared ? ` (${shared})` : ""}`;
  return [line("memory", memoryText(r), share(r.usage?.memory, r.memory)), line("CPU", cpuText(r), share(r.usage?.cpus, r.cpus))].join("\n");
}

/** A token count, short: "950", "5.4k", "12k", "1.2M". */
export function tokenAmount(n: number): string {
  if (!Number.isFinite(n) || n < 1) return "0";
  if (n < 1000) return String(Math.round(n));
  if (n < 1_000_000) return `${(n / 1000).toFixed(n < 10_000 ? 1 : 0)}k`;
  return `${(n / 1_000_000).toFixed(1)}M`;
}

/** Context usage against the model's window: "12k / 200k", or only what it used when the window is unknown. */
export function contextText(c: { used: number; max: number | null }): string {
  return c.max ? `${tokenAmount(c.used)} / ${tokenAmount(c.max)}` : tokenAmount(c.used);
}

/** Context usage in full for a tooltip: the exact counts, and the share of the window when known. */
export function contextTip(c: { used: number; max: number | null }): string {
  return c.max ? `context ${c.used} / ${c.max} tokens (${usagePercent(c.used, c.max)}%)` : `context ${c.used} tokens`;
}

/** The runtime as the agents table names it: what isolates the agent, not the engine's exact OCI runtime, which its tooltip keeps.
 * docker/runc → docker, docker/runsc → gvisor, docker/sysbox-runc → sysbox, docker/kata… → microvm, podman/… → podman. */
/** A template's runtime, as its project file names it (kata, runsc, ...): the same words as runtimeLabel, "default" for the engine's own. */
export function templateRuntimeLabel(runtime: string): string {
  if (!runtime) return "default";
  const label = runtimeLabel(`engine/${runtime}`);
  return label === "engine" ? runtime : label;
}

export function runtimeLabel(runtime: string): string {
  const slash = runtime.indexOf("/");
  const engine = slash < 0 ? runtime : runtime.slice(0, slash);
  const name = slash < 0 ? "" : runtime.slice(slash + 1).toLowerCase();
  if (engine === "podman") return "podman";
  if (name.includes("kata")) return "microvm";
  if (name.includes("runsc") || name.includes("gvisor")) return "gvisor";
  if (name.includes("sysbox")) return "sysbox";
  if (name === "" || name === "runc" || name === "crun") return engine;
  return name;
}
