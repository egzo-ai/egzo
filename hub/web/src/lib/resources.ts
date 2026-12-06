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

function cpuLimit(cpus: number, unit: boolean): string {
  if (!cpus) return "no limit";
  return unit ? `${cpuAmount(cpus)} CPU${cpus === 1 ? "" : "s"}` : cpuAmount(cpus);
}

/** Memory: what it uses of its limit, "312MiB / 4GiB"; only the limit when it does not run. */
export function memoryText(r: AgentResources): string {
  const limit = r.memory ? memoryAmount(r.memory) : "no limit";
  return r.usage ? `${memoryAmount(r.usage.memory)} / ${limit}` : limit;
}

/** CPU: what it uses of its limit, "0.4 / 2 CPUs" ("0.4 / 2" without the unit, under a CPUs heading); only the limit when it does not run,
 * or the engine does not say (Podman). */
export function cpuText(r: AgentResources, unit = true): string {
  if (r.usage?.cpus == null) return cpuLimit(r.cpus, unit);
  return `${cpuAmount(r.usage.cpus)} / ${cpuLimit(r.cpus, unit)}`;
}

/** The share of its limit an agent uses, for a tooltip: "8% of its limit", or "" without a limit or a usage. */
export function share(used: number | null | undefined, limit: number): string {
  return used != null && limit ? `${Math.round((used / limit) * 100)}% of its limit` : "";
}
