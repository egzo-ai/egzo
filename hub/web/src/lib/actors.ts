// Who did something, in words, where a component does not fit (a tooltip, a line of text). components/Actor.svelte shows it on a page.
import type { ActorRef } from "./types";

/** An actor from an agent's `actor` label as the hub keeps it (user:<id>, agent:<name>, operator), with the name the hub gave a user. */
export function actorOf(raw: string | undefined, userName?: string): ActorRef {
  if (!raw || raw === "operator") return { kind: "cli" };
  if (raw === "hub") return { kind: "hub" };
  if (raw.startsWith("user:")) return userName ? { kind: "user", id: raw.slice(5), name: userName } : { kind: "unknown", id: raw.slice(5) };
  if (raw.startsWith("agent:")) return { kind: "agent", name: raw.slice(6) };
  return { kind: "unknown", name: raw };
}

/** A message's sender or recipient: the hub says an agent, a person by id, or the operator or egzo as they are. */
export function addressOf(words: string, agent?: boolean, userId?: string): ActorRef {
  if (agent) return { kind: "agent", name: words };
  if (userId) return { kind: "user", id: userId, name: words };
  if (words === "operator") return { kind: "cli" };
  if (words === "egzo") return { kind: "hub" };
  return { kind: "unknown", name: words };
}

/** A user known by name only (a terminal's holder, a link code's creator). */
export const userNamed = (name: string): ActorRef => ({ kind: "user", id: "", name });

/** The actor in words: "alice", "agent coder-1", "the CLI", "the hub", "a removed user". */
export function actorText(a: ActorRef): string {
  switch (a.kind) {
    case "user": return a.name;
    case "agent": return `agent ${a.name}`;
    case "cli": return "the CLI";
    case "hub": return "the hub";
    default: return a.name ? a.name : "a removed user";
  }
}
