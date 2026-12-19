// How the page shows a project's services (docs/hub.md, "Services"): the hub says each one's state; these are its words and colours.
import type { CredentialService } from "./types";
import type { StatusKind } from "./agentstatus";

/** The status dot of a state: green when the credential works, red when it was rejected or the sign-in ended, amber when nobody signed in. */
export function stateDot(state: CredentialService["state"]): StatusKind {
  switch (state) {
    case "ok":
    case "live":
      return "running";
    case "used":
      return "idle";
    case "rejected":
    case "ended":
      return "error";
    case "signed-out":
    case "unknown":
      return "warn";
  }
  return "stopped";
}

/** The pill of a state, for the services table. */
export function statePill(state: CredentialService["state"]): [kind: string, label: string] {
  switch (state) {
    case "ok": return ["done", "works"];
    case "live": return ["running", "signed in"];
    case "used": return ["neutral", "used"];
    case "rejected": return ["error", "rejected recently"];
    case "ended": return ["error", "sign-in ended"];
    case "signed-out": return ["warn", "not signed in"];
    case "unknown": return ["warn", "unknown"];
    case "unused": return ["neutral", "unused"];
  }
  return ["neutral", "no credential"];
}

/** A vault secret's reference, <vault>/<name>, split: the page shows the name, and the vault in a pill. */
export function secretRef(ref: string): { vault: string; name: string } {
  const i = ref.indexOf("/");
  return i > 0 ? { vault: ref.slice(0, i), name: ref.slice(i + 1) } : { vault: "", name: ref };
}

/** The few words under a state's pill, from the facts the hub sends: what the pill and the other columns do not already say. */
export function stateNote(s: CredentialService, signInError = ""): string {
  switch (s.state) {
    case "rejected": return s.use?.rejectedStatus ? `answered ${s.use.rejectedStatus}` : "";
    case "ended": return s.signIn?.ended || "new agents will ask to sign in";
    case "signed-out": return "new agents will ask to sign in";
    case "unknown": return signInError || "the proxy did not say";
  }
  return "";
}
