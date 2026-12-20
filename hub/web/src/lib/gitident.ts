// The commit identity a hub user gives an agent at spawn: prefilled from their profile, shown as a read-only summary, editable for
// this agent on demand, and fixed from then on. It applies only to templates whose workspaces include a git workspace, and reaches
// git through user.name/user.email.

import type { Template, User } from "./types";

export interface SpawnGitIdentity {
  name: string;
  email: string;
  coAuthor: boolean;
}

/** Whether an agent of the template gets a commit identity: its workspaces include a git workspace. */
export function templateHasGit(template: Template | null | undefined): boolean {
  return !!template?.workspaces?.some((w) => !!w.git);
}

/** The identity a spawn dialog starts with: the signed-in person's profile name and email, and the Accept agent's Co-Authored-By box checked. */
export function initialGitIdentity(user: User | null | undefined): SpawnGitIdentity {
  return { name: user?.name ?? "", email: user?.email ?? "", coAuthor: true };
}

/** Whether the spawn dialog opens in edit mode instead of its read-only summary: the profile defaults are not a valid identity. */
export function startsGitIdentityEditing(identity: SpawnGitIdentity): boolean {
  return gitIdentityError(identity.name.trim(), identity.email.trim()) !== "";
}

const emailLocal = /^[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+$/;
const emailLabel = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/;

/** Why the name and email cannot be a git identity, or "" when they can (both empty: no identity is set). Matches core's rules. */
export function gitIdentityError(name: string, email: string): string {
  if (!name && !email) return "";
  if (!name || !email) return "Enter both a git author name and a git email.";
  if (name.length > 100 || /[\x00-\x1f\x7f-\x9f]/.test(name) || name !== name.trim()) {
    return "A git author name is one line of 1 to 100 characters.";
  }
  if (email.length > 254 || /\s/.test(email) || /[\x00-\x1f\x7f-\x9f]/.test(email)) {
    return "A git author email must look like name@example.com.";
  }
  const parts = email.split("@");
  if (parts.length !== 2) return "A git author email must look like name@example.com.";
  const [local, domain] = parts as [string, string];
  if (!local || local.length > 64 || local.startsWith(".") || local.endsWith(".") || local.includes("..") || !emailLocal.test(local)) {
    return "A git author email must look like name@example.com.";
  }
  const labels = domain.split(".");
  if (labels.length < 2 || !labels.every((label) => emailLabel.test(label))) {
    return "A git author email must look like name@example.com.";
  }
  return "";
}
