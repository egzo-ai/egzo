// How the page shows a project's services (docs/hub.md, "Services"): the hub says each one's state; these are its words and colours.
import type { CredentialService } from "./types";

/** The status dot of a state: green when the credential works, red when it was rejected or the sign-in ended, amber when nobody signed in. */
export function stateDot(state: CredentialService["state"]): string {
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

/** What the credential is, in a few words: never a value, only names. */
export function credentialOf(s: CredentialService): string {
  switch (s.kind) {
    case "oauth": return "OAuth sign-in";
    case "header": return `vault secret ${s.secret} in the ${s.header} header`;
    case "placeholder": return `vault secret ${s.secret} for the placeholder ${s.placeholder}`;
  }
  return "no credential";
}
