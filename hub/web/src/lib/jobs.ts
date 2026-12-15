// How the hub describes a job request (#367).
import type { JobResources, JobView } from "./types";

/** The Pill kind of a job's state. */
export function jobStateKind(state: string): string {
  switch (state) {
    case "pending":
      return "waiting";
    case "approving":
      return "starting";
    case "approved":
      return "neutral";
    case "running":
      return "running";
    case "done":
      return "done";
    case "denied":
    case "killed":
      return "error";
    case "cancelled":
      return "stopped";
  }
  return "neutral";
}

/** A job's state in words. */
export function jobStateLabel(state: string): string {
  switch (state) {
    case "pending":
      return "waiting for approval";
    case "approving":
      return "approving";
    case "approved":
      return "approved";
    case "running":
      return "running";
    case "done":
      return "done";
    case "denied":
      return "denied";
    case "cancelled":
      return "cancelled";
    case "killed":
      return "killed";
  }
  return state;
}

/** The image an approver reviews: the repository at the digest the check resolved (repo@sha256:...). */
export function imageRef(j: Pick<JobView, "image" | "digest" | "imageDigest" | "reference">): string {
  if (j.imageDigest) return j.imageDigest;
  if (j.reference) return j.reference;
  if (!j.digest) return j.image;
  let repo = j.image.split("@")[0] ?? j.image;
  const slash = repo.lastIndexOf("/");
  const colon = repo.lastIndexOf(":");
  if (colon > slash) repo = repo.slice(0, colon);
  return repo ? `${repo}@${j.digest}` : j.digest;
}

/** The main file a command runs: its first argument without the leading "./". */
export function mainFileOf(command: string[] = []): string {
  return (command[0] ?? "").replace(/^\.\//, "");
}

/** The effective resource limits of a job request, as the API carries them: the approved values, including the default pids
 * control resolves when the template sets none. */
export function jobResourcesText(r: JobResources | undefined): string {
  const limits: string[] = [];
  if (r?.cpus) limits.push(`${r.cpus} ${r.cpus === 1 ? "CPU" : "CPUs"}`);
  if (r?.memory) limits.push(`memory ${r.memory}`);
  if (r?.pids) limits.push(`pids ${r.pids}`);
  return limits.length ? limits.join(" · ") : "no limits";
}
