// Confirmation dialogs for what cannot be undone. Focus starts on Cancel.
import type { ActorRef } from "./types";

/** A line of a dialog: text, or its parts, where a person is their link and not a name in the text. */
export type ConfirmLine = string | (string | ActorRef)[];

export interface ConfirmRequest {
  title: string;
  lines: ConfirmLine[];
  confirm: string;
  tone?: "danger" | "normal";
  /** The person must type this to enable the confirm button. */
  typed?: string;
  /** A box to tick, off at first: `set` hears of each change, and `lines` replace the request's while it is ticked. Disabled, with why
   * in its tooltip, when `off` says so. */
  option?: { label: string; lines: ConfirmLine[]; set: (on: boolean) => void; off?: string };
}

export const confirmation = $state<{ request: ConfirmRequest | null }>({ request: null });
let resolver: ((ok: boolean) => void) | null = null;

export function ask(request: ConfirmRequest): Promise<boolean> {
  resolver?.(false);
  confirmation.request = request;
  return new Promise((resolve) => {
    resolver = resolve;
  });
}

export function answer(ok: boolean): void {
  confirmation.request = null;
  resolver?.(ok);
  resolver = null;
}
